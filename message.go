package main

// SIP MESSAGE и выбор способа доставки.

import (
	"log"
	"net"
	"slices"
	"strings"
)

func isSMSUser(user string) bool {
	return *useSMS && user != "" && slices.Contains(strings.Split(strings.ReplaceAll(*smsUsers, " ", ""), ","), user)
}

// send доставляет текст получателю как SMS или SIP MESSAGE, возвращает SIP-статус.
func (s *Server) send(from, to, contentType, text string) string {
	if isSMSUser(to) {
		return s.queueSMS(from, to, text)
	}
	b, ok := s.lookup(to)
	if !ok {
		return "404 Not Found"
	}
	host := s.hostport(b.addr)
	d := dialog{callID: token() + "@sipconf", local: "<sip:" + from + "@" + host + ">;tag=" + token(),
		remote: "<sip:" + to + "@" + host + ">", target: b.uri, addr: b.addr, cseq: 1}
	res, _ := s.transact("MESSAGE", d, []string{"Content-Type: " + contentType}, text, nil)
	switch {
	case res == nil:
		return "408 Request Timeout"
	case res.Status < 300:
		return "200 OK"
	}
	return "480 Temporarily Unavailable"
}

func (s *Server) message(m *Message, src *net.UDPAddr) {
	from, to := userPart(uriOf(m.Get("from"))), userPart(m.URI)
	ct := m.Get("content-type")
	if ct == "" {
		ct = "text/plain"
	}
	isText := strings.HasPrefix(strings.ToLower(ct), "text/plain")
	switch {
	case !*allowMsg && !isSMSUser(to):
		s.reply(m, src, "403 Forbidden")
		return
	case isSMSUser(to) && !isText:
		// служебные «печатает...» в SMS не превращаем
		s.reply(m, src, "415 Unsupported Media Type", "Accept: text/plain")
		return
	}
	if !s.authorize(m, src, from) {
		return
	}
	key := m.Get("call-id") + m.Get("cseq")
	s.mu.Lock()
	old, dup := s.seen[key]
	if !dup {
		if len(s.seen) > 1000 {
			clear(s.seen)
		}
		s.seen[key] = nil // в обработке
	}
	s.mu.Unlock()
	if dup {
		if old != nil {
			s.conn.WriteToUDP(old, src)
		}
		return
	}
	go func() {
		body := m.Body
		status := s.send(from, to, ct, body)
		log.Printf("сообщение %s -> %s: %s", from, to, status)
		data := response(m, src, status, token(), nil, "")
		s.mu.Lock()
		s.seen[key] = data
		s.mu.Unlock()
		s.conn.WriteToUDP(data, src)
	}()
}
