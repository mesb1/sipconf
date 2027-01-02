package main

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"sipconf/g729"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	frame    = 320       // 20 мс при 16 кГц (внутренняя частота микшера)
	payload  = 160       // байт в RTP-пакете для всех кодеков
	maxQueue = frame * 8 // не копим больше 160 мс задержки
)

type Call struct {
	id, room, tag, cseq string
	ok                  []byte // последний 200 OK
	acked, latched      bool
	rtp                 *net.UDPConn
	remote              *net.UDPAddr
	pt                  byte // 0 = PCMU, 8 = PCMA, 9 = G.722, 18 = G.729
	queue               []int16
	enc, dec            *g722
	enc729              *g729.Encoder // used only by the mixer
	dec729              *g729.Decoder
	prev                int16        // для интерполяции G.711
	public              *net.UDPAddr // внешний адрес RTP-сокета (STUN)
	dlg                 dialog       // для отправки BYE
	peer                string       // Call-ID второй стороны
	user                string       // чей это вызов
	start               time.Time    // when the call was answered
	held                bool         // the peer announced it sends no audio
	dtmf                byte         // telephone-event payload type, 0 = not supported
	digits              chan byte    // SIP INFO digits
	infoSeq             string
	tone                []int16 // DTMF tone to mix into this stream
	evFrom              *Call   // source of the current event
	evSrc, evTS         uint32
	evUntil             time.Time // no audio while an event is being sent
	received, dropped   int       // статистика RTP
	ack                 []byte    // наш ACK на исходящий INVITE
	modem               *modem    // сеанс SMS вместо конференции
	seq                 uint16
	ts, ssrc            uint32
	last                time.Time // последний полученный RTP
}

type Server struct {
	users   map[string]binding
	pending map[string]chan *Message // ответы на наши запросы, по branch
	ringing map[string]chan struct{} // входящие вызовы в ожидании ответа
	dialing map[string][2]string     // private calls being set up: caller, callee
	seen    map[string][]byte        // ответы на MESSAGE для повторов
	outbox  map[string][]sms         // очередь SMS по получателям
	public  *net.UDPAddr             // внешний SIP-адрес (STUN)
	conn    *net.UDPConn
	mu      sync.Mutex
	calls   map[string]*Call
}

// remove закрывает вызов; вторая сторона получает BYE.
func (s *Server) remove(id string) bool {
	s.mu.Lock()
	c := s.calls[id]
	if c == nil {
		s.mu.Unlock()
		return false
	}
	delete(s.calls, id)
	if c.digits != nil {
		close(c.digits)
		c.digits = nil
	}
	c.rtp.Close()
	received, dropped := c.received, c.dropped
	calls, participants := s.activity()
	s.mu.Unlock()
	log.Printf("[%s] %s left; RTP received %d, dropped %d; active calls: %d, participants: %d", c.label(), c.user, received, dropped, calls, participants)
	if c.peer != "" {
		s.hangup(c.peer)
	}
	return true
}

// hangup завершает вызов по инициативе сервера.
func (s *Server) hangup(id string) {
	s.mu.Lock()
	c := s.calls[id]
	s.mu.Unlock()
	if c != nil {
		go s.bye(c.dlg)
		s.remove(id)
	}
}

func (c *Call) label() string {
	if strings.HasPrefix(c.room, "\x00") {
		return "call"
	}
	return "room " + c.room
}

func randomUint32() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

var (
	portMu   sync.Mutex
	nextPort int
)

// listenRTP берёт свободный чётный порт по кругу: только что освобождённый
// не выдаётся сразу, чтобы в новый вызов не попали чужие запоздалые пакеты.
func listenRTP() (*net.UDPConn, error) {
	portMu.Lock()
	defer portMu.Unlock()
	first := *rtpMin + *rtpMin%2
	count := (*rtpMax-first)/2 + 1
	for i := 0; i < count; i++ {
		p := first + 2*((nextPort+i)%count)
		if c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: p}); err == nil {
			nextPort = (nextPort + i + 1) % count
			return c, nil
		}
	}
	return nil, errors.New("no free RTP ports")
}

// decode729 handles 10-byte frames; a trailing 2-byte SID frame is ignored.
func (c *Call) decode729(data []byte) {
	if c.dec729 == nil {
		c.dec729 = g729.NewDecoder()
	}
	var pcm [80]int16
	for ; len(data) >= 10; data = data[10:] {
		if c.dec729.DecodeFrame(data[:10], pcm[:]) != nil {
			return
		}
		for _, v := range pcm { // 8 -> 16 kHz
			c.queue = append(c.queue, int16((int(c.prev)+int(v))/2), v)
			c.prev = v
		}
	}
}

// send729 encodes 20 ms (two frames) and sends the packet; runs outside the server lock.
func send729(enc *g729.Encoder, rtp *net.UDPConn, dst *net.UDPAddr, header []byte, pcm [frame]int16) {
	var narrow [160]int16
	for i := range narrow {
		narrow[i] = int16((int(pcm[2*i]) + int(pcm[2*i+1])) / 2)
	}
	pkt := append(header, make([]byte, 20)...)
	for i := 0; i < 2; i++ {
		if enc.EncodeFrame(narrow[80*i:80*(i+1)], pkt[12+10*i:22+10*i]) != nil {
			return
		}
	}
	rtp.WriteToUDP(pkt, dst)
}

// decodeByte добавляет в очередь два отсчёта 16 кГц.
func (c *Call) decodeByte(b byte) {
	if c.pt == 9 {
		x, y := c.dec.decode(b)
		c.queue = append(c.queue, x, y)
		return
	}
	v := decode(c.pt, b) // G.711: 8 -> 16 кГц
	c.queue = append(c.queue, int16((int(c.prev)+int(v))/2), v)
	c.prev = v
}

// codecs: разрешённые payload types в порядке предпочтения.
func codecs(wide bool) (list []byte) {
	if wide && *useG722 {
		list = append(list, 9)
	}
	if *usePCMU {
		list = append(list, 0)
	}
	if *usePCMA {
		list = append(list, 8)
	}
	if wide && *useG729 {
		list = append(list, 18)
	}
	if !wide && *smsG722 { // SMS: G.711 preferred, G.722 last
		list = append(list, 9)
	}
	return
}

func parseSDP(sdp string, wide bool) (*net.UDPAddr, byte, bool) {
	addr := &net.UDPAddr{}
	pt, found, inAudio, seenMedia := byte(0), false, false, false
	fallback := false // SMS over G.722
	for _, l := range strings.Split(sdp, "\n") {
		f := strings.Fields(strings.TrimSpace(l))
		if len(f) == 0 {
			continue
		}
		switch {
		case strings.HasPrefix(f[0], "m="):
			seenMedia = true
			inAudio = f[0] == "m=audio" && !found && len(f) > 3 && f[2] == "RTP/AVP"
			if !inAudio {
				continue
			}
			addr.Port, _ = strconv.Atoi(f[1])
			for _, x := range f[3:] {
				if x == "9" && *useG722 && wide { // предпочитаем широкую полосу
					pt, found = 9, true
					break
				}
				if x == "9" && !wide && *smsG722 {
					fallback = true
				}
				if (x == "0" && *usePCMU || x == "8" && *usePCMA || x == "18" && *useG729 && wide) && !found {
					n, _ := strconv.Atoi(x)
					pt, found = byte(n), true
				}
			}
		case f[0] == "c=IN" && len(f) == 3 && (!seenMedia || inAudio):
			addr.IP = net.ParseIP(f[2])
		}
	}
	if !found && fallback {
		pt, found = 9, true
	}
	return addr, pt, found && addr.Port > 0
}

func buildSDP(ip string, port int, dtmf byte, pts ...byte) string {
	names := map[byte]string{0: "PCMU", 8: "PCMA", 9: "G722", 18: "G729"}
	list, maps := "", ""
	for _, pt := range pts {
		list += fmt.Sprintf(" %d", pt)
		maps += fmt.Sprintf("a=rtpmap:%d %s/8000\r\n", pt, names[pt])
	}
	if slices.Contains(pts, 18) {
		maps += "a=fmtp:18 annexb=no\r\n"
	}
	if dtmf != 0 {
		list += fmt.Sprintf(" %d", dtmf)
		maps += fmt.Sprintf("a=rtpmap:%d telephone-event/8000\r\na=fmtp:%d 0-16\r\n", dtmf, dtmf)
	}
	return fmt.Sprintf("v=0\r\no=sipconf 1 1 IN IP4 %s\r\ns=sipconf\r\nc=IN IP4 %s\r\nt=0 0\r\n"+
		"m=audio %d RTP/AVP%s\r\n%sa=ptime:20\r\na=sendrecv\r\n", ip, ip, port, list, maps)
}

func (s *Server) receive(c *Call) {
	buf := make([]byte, 2048)
	for {
		n, src, err := c.rtp.ReadFromUDP(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil || n < 12 || buf[0]>>6 != 2 {
			continue
		}
		start := 12 + int(buf[0]&0x0f)*4
		if buf[0]&0x10 != 0 { // расширение заголовка
			if n < start+4 {
				continue
			}
			start += 4 + int(binary.BigEndian.Uint16(buf[start+2:]))*4
		}
		end := n
		if buf[0]&0x20 != 0 { // padding
			end -= int(buf[n-1])
		}
		if start >= end {
			continue
		}
		s.mu.Lock()
		// Симметричный RTP: шлём туда, откуда реально пришёл поток (помогает при NAT).
		if !c.latched {
			c.remote, c.latched = src, true
		}
		// Порт мог смениться (NAT, удержание): если прежний источник молчит, переходим на новый.
		if src.Port != c.remote.Port && src.IP.Equal(c.remote.IP) && time.Since(c.last) > time.Second {
			log.Printf("[%s] %s: RTP source moved from %s to %s", c.label(), c.user, c.remote, src)
			c.remote = src
		}
		c.received++
		if !src.IP.Equal(c.remote.IP) || src.Port != c.remote.Port {
			c.dropped++
		} else {
			c.last = time.Now()
			pt := buf[1] & 0x7f
			if c.dtmf != 0 && pt == c.dtmf && c.modem == nil {
				s.relay(c, buf[start:end], binary.BigEndian.Uint32(buf[4:]), buf[1]&0x80 != 0)
			}
			if pt == c.pt { // DTMF и прочее пропускаем
				if pt == 18 && c.modem == nil {
					c.decode729(buf[start:end])
					start = end
				}
				for _, b := range buf[start:end] {
					if c.modem != nil && pt == 9 {
						x, y := c.dec.decode(b)
						c.modem.receive(int16((int(x) + int(y)) / 2)) // 16 -> 8 kHz
					} else if c.modem != nil {
						c.modem.receive(decode(pt, b))
					} else {
						c.decodeByte(b)
					}
				}
				if over := len(c.queue) - maxQueue; over > 0 {
					c.queue = c.queue[over:]
				}
			}
		}
		s.mu.Unlock()
	}
}

// mix каждые 20 мс отдаёт участнику сумму голосов комнаты без его собственного.
func (s *Server) mix() {
	next := time.Now()
	for {
		next = next.Add(20 * time.Millisecond)
		time.Sleep(time.Until(next))

		var stale []string
		var jobs []func()
		s.mu.Lock()
		sums := map[string]*[frame]int32{}
		own := map[*Call][]int16{}
		for id, c := range s.calls {
			if reason := c.expired(); reason != "" {
				log.Printf("[%s] ending call of %s: %s", c.label(), c.user, reason)
				stale = append(stale, id)
			}
			if sums[c.room] == nil {
				sums[c.room] = new([frame]int32)
			}
			n := min(frame, len(c.queue))
			own[c] = c.queue[:n]
			c.queue = c.queue[n:]
			for i, v := range own[c] {
				sums[c.room][i] += int32(v)
			}
		}
		for c, mine := range own {
			if c.remote == nil {
				continue
			}
			pkt := make([]byte, 12+payload)
			pkt[0], pkt[1] = 0x80, c.pt
			binary.BigEndian.PutUint16(pkt[2:], c.seq)
			binary.BigEndian.PutUint32(pkt[4:], c.ts)
			binary.BigEndian.PutUint32(pkt[8:], c.ssrc)
			var pcm [frame]int16
			for i := range pcm {
				v := sums[c.room][i]
				if i < len(mine) {
					v -= int32(mine[i])
				}
				if i < len(c.tone) {
					v += int32(c.tone[i])
				}
				pcm[i] = int16(max(-32768, min(32767, v)))
			}
			c.tone = c.tone[min(frame, len(c.tone)):]
			if c.pt == 18 && c.modem == nil {
				if c.enc729 == nil {
					c.enc729 = g729.NewEncoder()
				}
				enc, rtp, dst, header, audio := c.enc729, c.rtp, c.remote, append([]byte(nil), pkt[:12]...), pcm
				if !time.Now().Before(c.evUntil) { // no audio during a DTMF event
					jobs = append(jobs, func() { send729(enc, rtp, dst, header, audio) })
					c.seq++
				}
				c.ts += payload
				continue
			}
			for i := 0; c.modem != nil && i < payload; i++ {
				v := c.modem.next()
				if c.pt == 9 { // 8 -> 16 kHz
					pkt[12+i] = c.enc.encode(int16((int(c.prev)+int(v))/2), v)
					c.prev = v
				} else {
					pkt[12+i] = encode(c.pt, v)
				}
			}
			for i := 0; c.modem == nil && i < payload; i++ {
				a, b := pcm[2*i], pcm[2*i+1]
				if c.pt == 9 {
					pkt[12+i] = c.enc.encode(a, b)
				} else { // G.711: 16 -> 8 кГц
					pkt[12+i] = encode(c.pt, int16((int(a)+int(b))/2))
				}
			}
			if time.Now().Before(c.evUntil) {
				c.ts += payload
				continue
			}
			c.seq++
			c.ts += payload // у G.722 RTP-часы тоже 8000 Гц
			c.rtp.WriteToUDP(pkt, c.remote)
		}
		s.mu.Unlock()
		var wg sync.WaitGroup // G.729 is costly: encode in parallel on all cores
		for _, job := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				job()
			}()
		}
		wg.Wait()
		for _, id := range stale {
			s.hangup(id)
		}
	}
}
