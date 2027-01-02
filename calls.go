package main

// Обработка запросов, регистрация, исходящие вызовы.

import (
	"fmt"
	"log"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const allow = "Allow: INVITE, ACK, BYE, CANCEL, OPTIONS, REGISTER, MESSAGE, INFO"

type binding struct {
	addr    *net.UDPAddr // откуда пришла регистрация (работает и за NAT)
	uri     string
	expires time.Time
	agent   string // User-Agent
}

type dialog struct {
	callID, local, remote, target string
	routes                        []string
	addr                          *net.UDPAddr
	cseq                          int
}

// uriOf достаёт URI из "Имя <sip:...>;параметры".
func uriOf(h string) string {
	if _, r, ok := strings.Cut(h, "<"); ok {
		u, _, _ := strings.Cut(r, ">")
		return u
	}
	u, _, _ := strings.Cut(h, ";")
	return strings.TrimSpace(u)
}

func (s *Server) lookup(user string) (binding, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.users[user]
	return b, ok && time.Now().Before(b.expires)
}

func (s *Server) reply(m *Message, src *net.UDPAddr, status string, extra ...string) {
	s.write(response(m, src, status, token(), extra, ""), src)
}

func (s *Server) handle(m *Message, src *net.UDPAddr) {
	id := m.Get("call-id")
	switch m.Method {
	case "": // ответ на наш запрос
		_, branch, _ := strings.Cut(m.Get("via"), "branch=")
		branch, _, _ = strings.Cut(branch, ";")
		s.mu.Lock()
		ch := s.pending[branch+" "+m.Get("cseq")]
		c := s.calls[id]
		s.mu.Unlock()
		if ch != nil {
			select {
			case ch <- m:
			default:
			}
		} else if c != nil && c.ack != nil && m.Status == 200 && strings.HasSuffix(m.Get("cseq"), "INVITE") {
			s.write(c.ack, c.dlg.addr) // наш ACK потерялся
		}
	case "REGISTER":
		s.register(m, src)
	case "OPTIONS":
		s.reply(m, src, "200 OK", allow)
	case "INVITE":
		s.invite(m, src)
	case "INFO":
		s.info(m, src)
	case "UPDATE":
		s.mu.Lock()
		known := s.calls[id] != nil
		s.mu.Unlock()
		switch {
		case !known:
			s.reply(m, src, "481 Call/Transaction Does Not Exist")
		case strings.TrimSpace(m.Body) != "":
			s.reply(m, src, "488 Not Acceptable Here")
		default:
			s.reply(m, src, "200 OK")
		}
	case "MESSAGE":
		s.message(m, src)
	case "ACK":
		s.mu.Lock()
		if c := s.calls[id]; c != nil {
			c.acked = true
		}
		s.mu.Unlock()
	case "BYE":
		if s.remove(id) {
			s.reply(m, src, "200 OK")
		} else {
			s.reply(m, src, "481 Call/Transaction Does Not Exist")
		}
	case "CANCEL":
		s.reply(m, src, "200 OK")
		s.mu.Lock()
		delete(s.dialing, id) // free the quota at once
		if ch := s.ringing[id]; ch != nil {
			close(ch)
			delete(s.ringing, id)
		}
		s.mu.Unlock()
	default:
		s.reply(m, src, "501 Not Implemented", allow)
	}
}

// reserved: номер принадлежит комнате (-rooms, -pins) или SMS-центру.
func reserved(user string) bool {
	if d, err := url.PathUnescape(user); err == nil {
		user = d
	}
	room, _, _ := strings.Cut(user, "*")
	if _, ok := roomPins[room]; ok || *useSMS && room == *smsc {
		return true
	}
	return listed(room)
}

// listed: the room is named in -rooms.
func listed(room string) bool {
	for _, r := range strings.Split(*roomList, ",") {
		if r = strings.TrimSpace(r); r != "" && r == room {
			return true
		}
	}
	return false
}

// roomExists: with -rooms only the listed rooms and the -pins rooms can be entered.
func roomExists(dialed string) bool {
	if strings.TrimSpace(*roomList) == "" {
		return true
	}
	dialed = unescape(dialed)
	if len(roomPins) > 0 || *defaultPin != "" {
		dialed, _, _ = strings.Cut(dialed, "*")
	}
	_, pinned := roomPins[dialed]
	return pinned || listed(dialed)
}

// register: пароль не запрашиваем, принимается любой логин.
func (s *Server) register(m *Message, src *net.UDPAddr) {
	user, contact := userPart(uriOf(m.Get("to"))), m.Get("contact")
	ttl := 3600
	if v, err := strconv.Atoi(m.Get("expires")); err == nil {
		ttl = v
	}
	if _, p, ok := strings.Cut(contact, "expires="); ok {
		p, _, _ = strings.Cut(p, ";")
		if v, err := strconv.Atoi(p); err == nil {
			ttl = v
		}
	}
	ttl = min(ttl, int(regTimeout.Seconds()))
	if reserved(user) {
		log.Printf("registration rejected: number %q is reserved by the server (%s)", user, addrName(src))
		s.reply(m, src, "403 Forbidden")
		return
	}
	if !s.authorize(m, src, user) {
		return
	}
	extra := []string{"Expires: " + strconv.Itoa(ttl)}
	if user != "" && contact != "" {
		s.mu.Lock()
		if ttl > 0 && contact != "*" && s.usersFull(user) {
			s.mu.Unlock()
			log.Printf("registration of %q (%s) rejected: user limit %d", user, addrName(src), *maxUsers)
			s.reply(m, src, "503 Service Unavailable", "Retry-After: 60")
			return
		}
		if ttl <= 0 || contact == "*" {
			s.dropUser(user, "unregistered")
		} else {
			s.addUser(user, binding{src, uriOf(contact), time.Now().Add(time.Duration(ttl) * time.Second), m.Get("user-agent")})
			extra = append(extra, "Contact: <"+uriOf(contact)+">;expires="+strconv.Itoa(ttl))
		}
		s.mu.Unlock()
	}
	s.reply(m, src, "200 OK", extra...)
}

// --- исходящие запросы ---

func request(method, uri, branch string, d dialog, cseq int, extra []string, body string, via string) []byte {
	proto := "UDP"
	if isTCP(d.addr) {
		proto = "TCP"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s SIP/2.0\r\nVia: SIP/2.0/%s %s;rport;branch=%s\r\nMax-Forwards: 70\r\n", method, uri, proto, via, branch)
	for _, r := range d.routes {
		b.WriteString("Route: " + r + "\r\n")
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %d %s\r\n", d.local, d.remote, d.callID, cseq, method)
	for _, h := range extra {
		b.WriteString(h + "\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", len(body), body)
	return []byte(b.String())
}

func (s *Server) hostport(peer *net.UDPAddr) string {
	ip, port := advertised(peer), s.conn.LocalAddr().(*net.UDPAddr).Port
	if s.public != nil && !isTCP(peer) && !isLocal(peer.IP) {
		port = s.public.Port
		if *pubIP == "" {
			ip = s.public.IP.String()
		}
	}
	return net.JoinHostPort(ip, strconv.Itoa(port))
}

// transact шлёт запрос с повторами и ждёт окончательный ответ.
// Возвращает nil при таймауте или отмене (отмена INVITE шлёт CANCEL).
func (s *Server) transact(method string, d dialog, extra []string, body string, cancel <-chan struct{}) (*Message, string) {
	branch := "z9hG4bK" + token()
	key := fmt.Sprintf("%s %d %s", branch, d.cseq, method)
	ch := make(chan *Message, 8)
	s.mu.Lock()
	s.pending[key] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, key)
		s.mu.Unlock()
	}()

	data := request(method, d.target, branch, d, d.cseq, extra, body, s.hostport(d.addr))
	if s.write(data, d.addr) != nil {
		return nil, branch
	}
	limit, delay := time.After(32*time.Second), 500*time.Millisecond
	retry := time.After(delay)
	if isTCP(d.addr) {
		retry = nil
	}
	for {
		select {
		case m := <-ch:
			if m.Status >= 200 {
				return m, branch
			}
			retry = nil
			if method == "INVITE" {
				limit = time.After(60 * time.Second) // звонит
			}
		case <-retry:
			s.write(data, d.addr)
			delay = min(delay*2, 4*time.Second)
			retry = time.After(delay)
		case <-limit:
			cancel = nil
			if method == "INVITE" {
				s.write(request("CANCEL", d.target, branch, d, d.cseq, nil, "", s.hostport(d.addr)), d.addr)
			}
			return nil, branch
		case <-cancel: // шлём CANCEL и ждём окончательный ответ, чтобы его подтвердить
			s.write(request("CANCEL", d.target, branch, d, d.cseq, nil, "", s.hostport(d.addr)), d.addr)
			cancel, retry, limit = nil, nil, time.After(5*time.Second)
		}
	}
}

func (s *Server) bye(d dialog) {
	d.cseq++
	s.transact("BYE", d, nil, "", nil)
}

// newCall открывает RTP-сокет; для внешних клиентов узнаёт адрес через STUN.
func (s *Server) newCall(id, room string, peer *net.UDPAddr) (*Call, error) {
	rtp, err := listenRTP()
	if err != nil {
		return nil, err
	}
	c := &Call{id: id, room: room, rtp: rtp, tag: token(), ssrc: randomUint32(), last: time.Now(), enc: newG722(), dec: newG722()}
	if *stunSrv != "" && !isLocal(peer.IP) {
		if c.public, err = stunQuery(rtp, *stunSrv); err != nil {
			log.Print(err)
		}
	}
	return c, nil
}

func (s *Server) sdp(c *Call, peer *net.UDPAddr, dtmf byte, pts ...byte) string {
	ip, port := advertised(peer), c.rtp.LocalAddr().(*net.UDPAddr).Port
	if c.public != nil && !isLocal(peer.IP) {
		port = c.public.Port
		if *pubIP == "" {
			ip = c.public.IP.String()
		}
	}
	return buildSDP(ip, port, dtmf, pts...)
}

// dial звонит зарегистрированному пользователю от имени from.
func (s *Server) dial(to, from, room string, m *modem, cancel <-chan struct{}) (*Call, string) {
	b, ok := s.lookup(to)
	if !ok {
		return nil, "480 Temporarily Unavailable"
	}
	c, err := s.newCall(token()+"@sipconf", room, b.addr)
	if err != nil {
		log.Print(err)
		return nil, "503 Service Unavailable"
	}
	c.modem, c.user = m, to
	host := s.hostport(b.addr)
	d := dialog{callID: c.id, local: fmt.Sprintf("<sip:%s@%s>;tag=%s", from, host, c.tag),
		remote: "<sip:" + to + "@" + host + ">", target: b.uri, addr: b.addr, cseq: 1}
	contact := "Contact: <sip:" + from + "@" + host + transportParam(b.addr) + ">"
	event := byte(101)
	if m != nil {
		event = 0
	}
	res, branch := s.transact("INVITE", d, []string{contact, allow, "Content-Type: application/sdp"},
		s.sdp(c, b.addr, event, codecs(m == nil)...), cancel)
	if res == nil || res.Status >= 300 {
		c.rtp.Close()
		if res == nil {
			return nil, "480 Temporarily Unavailable"
		}
		fail := d
		fail.remote = res.Get("to")
		s.write(request("ACK", d.target, branch, fail, d.cseq, nil, "", host), d.addr)
		if res.Status == 486 || res.Status == 600 {
			return nil, "486 Busy Here"
		}
		return nil, "480 Temporarily Unavailable"
	}
	d.remote, d.routes = res.Get("to"), nil
	for i := len(res.Headers["record-route"]) - 1; i >= 0; i-- {
		d.routes = append(d.routes, res.Headers["record-route"][i])
	}
	if u := uriOf(res.Get("contact")); u != "" {
		d.target = u
	}
	ack := request("ACK", d.target, "z9hG4bK"+token(), d, d.cseq, nil, "", host)
	s.write(ack, d.addr)
	remote, pt, ok := parseSDP(res.Body, m == nil)
	if !ok {
		c.rtp.Close()
		go s.bye(d)
		return nil, "488 Not Acceptable Here"
	}
	c.dlg, c.ack, c.pt, c.acked, c.cseq = d, ack, pt, true, ""
	if m == nil {
		c.dtmf = dtmfType(res.Body)
	}
	if remote.IP != nil {
		c.remote = remote
	}
	c.start, c.last = time.Now(), time.Now()
	s.mu.Lock()
	s.calls[c.id] = c
	s.mu.Unlock()
	go s.receive(c)
	return c, ""
}

// --- входящие вызовы ---

// answer отвечает 200 OK на INVITE (и на повторный INVITE того же вызова).
func (s *Server) answer(c *Call, m *Message, src, remote *net.UDPAddr, pt byte) {
	event := c.dtmf // kept for session refresh without SDP
	if strings.TrimSpace(m.Body) != "" && c.modem == nil {
		event = dtmfType(m.Body)
	}
	user := c.room
	if c.modem != nil || strings.HasPrefix(user, "\x00") {
		user = "sipconf"
	}
	contact := "Contact: <sip:" + user + "@" + s.hostport(src) + transportParam(src) + ">"
	ok200 := response(m, src, "200 OK", c.tag, []string{contact, allow, "Content-Type: application/sdp"}, s.sdp(c, src, event, pt))
	cseq := m.Get("cseq")

	s.mu.Lock()
	_, known := s.calls[c.id]
	if !known {
		c.start, c.last = time.Now(), time.Now()
	}
	if strings.TrimSpace(m.Body) != "" {
		c.held = strings.Contains(m.Body, "a=inactive") || strings.Contains(m.Body, "a=recvonly")
		c.last = time.Now()
	}
	if c.dlg.callID == "" { // первый INVITE: запоминаем диалог
		c.dlg = dialog{callID: c.id, local: m.Get("to") + ";tag=" + c.tag, remote: m.Get("from"),
			target: uriOf(m.Get("contact")), routes: m.Headers["record-route"], addr: src}
		if c.dlg.target == "" {
			c.dlg.target = uriOf(m.Get("from"))
		}
	}
	c.cseq, c.ok, c.pt, c.acked, c.dtmf = cseq, ok200, pt, false, event
	if remote.IP != nil && !remote.IP.IsUnspecified() {
		c.remote, c.latched = remote, false
	}
	s.calls[c.id] = c
	s.mu.Unlock()

	if !known {
		go s.receive(c)
	}
	s.write(ok200, src)
	go s.retransmit(c, cseq, ok200, src)
}

func (s *Server) invite(m *Message, src *net.UDPAddr) {
	id, cseq := m.Get("call-id"), m.Get("cseq")
	dialed, from := userPart(m.URI), userPart(uriOf(m.Get("from")))
	s.mu.Lock()
	c, ringing := s.calls[id], s.ringing[id] != nil
	s.mu.Unlock()
	if ringing {
		s.write(response(m, src, "180 Ringing", "", nil, ""), src)
		return
	}
	if c != nil && c.cseq == cseq { // повтор того же INVITE
		s.write(c.ok, src)
		return
	}
	if c != nil && strings.TrimSpace(m.Body) == "" { // обновление сессии без SDP
		if *authFile != "" && !src.IP.Equal(c.dlg.addr.IP) {
			s.reply(m, src, "403 Forbidden")
			return
		}
		s.answer(c, m, src, &net.UDPAddr{}, c.pt)
		return
	}
	isSMS := c == nil && *useSMS && dialed == *smsc || c != nil && c.modem != nil
	remote, pt, ok := parseSDP(m.Body, !isSMS)
	if !ok {
		s.reply(m, src, "488 Not Acceptable Here")
		return
	}
	if c != nil { // re-INVITE: удержание, смена адреса
		if *authFile != "" && !src.IP.Equal(c.dlg.addr.IP) {
			s.reply(m, src, "403 Forbidden")
			return
		}
		s.answer(c, m, src, remote, pt)
		return
	}
	if !s.authorize(m, src, from) {
		return
	}
	if _, found := s.lookup(dialed); found && *allowCalls && !isSMS && dialed != from {
		if !s.admit(m, src, from, dialed, "") {
			return
		}
		cancel := make(chan struct{})
		s.mu.Lock()
		s.dialing[id] = [2]string{from, dialed}
		s.ringing[id] = cancel
		s.mu.Unlock()
		go s.connect(m, src, dialed, from, remote, pt, cancel)
		return
	}
	if !isSMS && !roomExists(dialed) {
		log.Printf("call from %s (%s) rejected: no such room or user %q", from, addrName(src), dialed)
		s.reply(m, src, "404 Not Found")
		return
	}
	room, deny := dialed, ""
	if !isSMS {
		room, deny = checkPin(dialed, id+cseq+m.URI, src.IP)
	}
	if deny != "" {
		log.Printf("rejected: wrong PIN or blocked (%s)", addrName(src))
		s.reply(m, src, deny)
		return
	}
	if room == "" {
		s.reply(m, src, "404 Not Found")
		return
	}
	if isSMS {
		room = "\x00sms" + id
	}
	if !isSMS && !s.admit(m, src, from, "", room) {
		return
	}
	c, err := s.newCall(id, room, src)
	if err != nil {
		log.Print(err)
		s.reply(m, src, "503 Service Unavailable")
		return
	}
	if isSMS {
		c.modem = newModem()
	}
	c.user = from
	s.answer(c, m, src, remote, pt)
	if c.modem == nil {
		s.mu.Lock()
		calls, participants := s.activity()
		s.mu.Unlock()
		log.Printf("[%s] %s joined (%s); active calls: %d, participants: %d", c.label(), from, addrName(src), calls, participants)
	} else {
		log.Printf("[%s] %s joined (%s)", c.label(), from, addrName(src))
	}
	if isSMS {
		go s.smsReceive(c, from)
	}
}

// connect соединяет двух абонентов через личную «комнату», заодно перекодируя.
func (s *Server) connect(m *Message, src *net.UDPAddr, to, from string, remote *net.UDPAddr, pt byte, cancel chan struct{}) {
	id, tag := m.Get("call-id"), token()
	room := "\x00" + id
	s.write(response(m, src, "180 Ringing", tag, nil, ""), src)
	log.Printf("call %s -> %s", from, to)
	b, status := s.dial(to, from, room, nil, cancel)

	s.mu.Lock()
	_, waiting := s.ringing[id]
	delete(s.ringing, id)
	s.mu.Unlock()
	var a *Call
	var err error
	if waiting && b != nil {
		if a, err = s.newCall(id, room, src); err != nil {
			status = "503 Service Unavailable"
		}
	}
	if a == nil {
		s.mu.Lock()
		delete(s.dialing, id)
		s.mu.Unlock()
		if !waiting {
			status = "487 Request Terminated"
		}
		if b != nil {
			s.hangup(b.id)
		}
		// Повторяем отказ на случай потери пакета.
		data := response(m, src, status, tag, nil, "")
		for i := 0; i < 3; i++ {
			s.write(data, src)
			time.Sleep(time.Second)
		}
		return
	}
	a.tag, a.peer, a.user = tag, b.id, from
	s.mu.Lock()
	b.peer = a.id
	alive := s.calls[b.id] == b
	s.mu.Unlock()
	s.answer(a, m, src, remote, pt)
	s.mu.Lock()
	delete(s.dialing, id)
	calls, participants := s.activity()
	s.mu.Unlock()
	log.Printf("call started: %s (%s) -> %s; active calls: %d, participants: %d", from, addrName(src), to, calls, participants)
	if !alive { // вызываемый уже положил трубку
		s.hangup(a.id)
	}
}

// retransmit повторяет 200 OK, пока не придёт ACK (обязательно для UDP).
func (s *Server) retransmit(c *Call, cseq string, data []byte, dst *net.UDPAddr) {
	delay, total := 500*time.Millisecond, time.Duration(0)
	for total < 32*time.Second {
		time.Sleep(delay)
		total += delay
		s.mu.Lock()
		done := c.acked || c.cseq != cseq || s.calls[c.id] != c
		s.mu.Unlock()
		if done {
			return
		}
		s.write(data, dst)
		delay = min(delay*2, 4*time.Second)
	}
	s.hangup(c.id)
}
