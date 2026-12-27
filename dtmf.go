package main

// DTMF: RFC 4733 (telephone-event) and SIP INFO.

import (
	"encoding/binary"
	"math"
	"net"
	"strconv"
	"strings"
	"time"
)

const digits = "0123456789*#ABCD" // index = event code

// dtmfType returns the payload type of telephone-event/8000, or 0 if absent.
func dtmfType(sdp string) byte {
	for _, l := range strings.Split(sdp, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(l), "a=rtpmap:")
		num, name, _ := strings.Cut(rest, " ")
		if n, err := strconv.Atoi(num); ok && err == nil && n >= 96 && n <= 127 &&
			strings.EqualFold(strings.TrimSpace(name), "telephone-event/8000") {
			return byte(n)
		}
	}
	return 0
}

// tone generates 150 ms of a DTMF digit at 16 kHz for peers without telephone-event.
func tone(code byte) []int16 {
	rows, cols := []float64{697, 770, 852, 941}, []float64{1209, 1336, 1477, 1633}
	grid := "123A456B789C*0#D"
	i := strings.IndexByte(grid, digits[code])
	out := make([]int16, 2400)
	for n := range out {
		t := 2 * math.Pi * float64(n) / 16000
		out[n] = int16(6000*math.Sin(t*rows[i/4]) + 6000*math.Sin(t*cols[i%4]))
	}
	return out
}

// relay passes one event packet to everyone else in the room. s.mu must be held.
func (s *Server) relay(from *Call, event []byte, ts uint32, marker bool) {
	if len(event) < 4 {
		return
	}
	now := time.Now()
	for _, c := range s.calls {
		if c == from || c.room != from.room || c.modem != nil || c.remote == nil {
			continue
		}
		// One event at a time per listener.
		if c.evFrom != from && now.Before(c.evUntil) {
			continue
		}
		started := c.evFrom != from || c.evSrc != ts
		if started {
			c.evFrom, c.evSrc, c.evTS = from, ts, c.ts
		}
		if c.dtmf == 0 {
			if started && event[0] < 16 {
				c.tone = append(c.tone, tone(event[0])...)
			}
			continue
		}
		c.evUntil = now.Add(200 * time.Millisecond)
		if event[1]&0x80 != 0 { // end of event: resume audio soon
			c.evUntil = now.Add(40 * time.Millisecond)
		}
		pkt := make([]byte, 16)
		pkt[0], pkt[1] = 0x80, c.dtmf
		if marker {
			pkt[1] |= 0x80
		}
		binary.BigEndian.PutUint16(pkt[2:], c.seq)
		binary.BigEndian.PutUint32(pkt[4:], c.evTS)
		binary.BigEndian.PutUint32(pkt[8:], c.ssrc)
		copy(pkt[12:], event[:4])
		c.seq++
		c.rtp.WriteToUDP(pkt, c.remote)
	}
}

// sendDigits turns queued SIP INFO digits into event packets, one after another.
func (s *Server) sendDigits(c *Call, queue chan byte) {
	for code := range queue {
		ts := randomUint32()
		for i := 1; i <= 11; i++ { // 8 updates and 3 end packets
			event := []byte{code, 10, 0, 0}
			binary.BigEndian.PutUint16(event[2:], uint16(min(i, 8)*160))
			if i > 8 {
				event[1] |= 0x80
			}
			s.mu.Lock()
			s.relay(c, event, ts, i == 1)
			s.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond)
	}
}

// infoDigit reads application/dtmf-relay ("Signal=5") or application/dtmf ("5").
func infoDigit(contentType, body string) (byte, bool) {
	value := strings.TrimSpace(body)
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "application/dtmf-relay":
		value = ""
		for _, l := range strings.Split(body, "\n") {
			if k, v, ok := strings.Cut(l, "="); ok && strings.EqualFold(strings.TrimSpace(k), "signal") {
				value = strings.TrimSpace(v)
			}
		}
	case "application/dtmf":
	default:
		return 0, false
	}
	if len(value) == 1 {
		if i := strings.Index(digits, strings.ToUpper(value)); i >= 0 {
			return byte(i), true
		}
	}
	n, err := strconv.Atoi(value) // some phones send the event code: 10 = *, 11 = #
	return byte(n), err == nil && n >= 0 && n < 16
}

func (s *Server) info(m *Message, src *net.UDPAddr) {
	s.mu.Lock()
	c := s.calls[m.Get("call-id")]
	s.mu.Unlock()
	switch {
	case c == nil:
		s.reply(m, src, "481 Call/Transaction Does Not Exist")
		return
	case *authFile != "" && !src.IP.Equal(c.dlg.addr.IP):
		s.reply(m, src, "403 Forbidden")
		return
	case m.Body == "":
		s.reply(m, src, "200 OK")
		return
	}
	code, ok := infoDigit(m.Get("content-type"), m.Body)
	if !ok {
		s.reply(m, src, "415 Unsupported Media Type")
		return
	}
	s.mu.Lock()
	if s.calls[c.id] == c && c.infoSeq != m.Get("cseq") { // skip retransmissions
		c.infoSeq = m.Get("cseq")
		if c.digits == nil {
			c.digits = make(chan byte, 32)
			go s.sendDigits(c, c.digits)
		}
		select {
		case c.digits <- code:
		default:
		}
	}
	s.mu.Unlock()
	s.reply(m, src, "200 OK")
}
