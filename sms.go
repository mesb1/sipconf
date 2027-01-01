package main

// Сеансы SMS и разбор TPDU (3GPP TS 23.040).

import (
	"log"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // пояса доступны и без системной базы
	"unicode/utf16"
)

const (
	smsData = 0x91
	smsErr  = 0x92
	smsEst  = 0x93
	smsRel  = 0x94
	smsAck  = 0x95
	smsNack = 0x96
)

type sms struct {
	from, text      string
	byPhone, report bool // submitted as SMS; is itself a failure report
}

var retryPause = time.Minute

var location = time.Local

func loadTimezone(name string) (err error) {
	if name == "" {
		return nil
	}
	if t, e := time.Parse("-07:00", name); e == nil {
		_, offset := t.Zone()
		location = time.FixedZone(name, offset)
		return nil
	}
	location, err = time.LoadLocation(name)
	return
}

// failureText — отчёт отправителю; номер обрезаем, чтобы уложиться в одну SMS.
func failureText(to string) string {
	if len(to) > 20 {
		to = to[:20]
	}
	if *smsLang == "en" {
		return "Not delivered: number " + to + " not found or offline"
	}
	return "Не доставлено: " + to + " не найден или не в сети"
}

var gsm = []rune("@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞ\x1bÆæßÉ !\"#¤%&'()*+,-./0123456789:;<=>?¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà")
var gsmExt = map[rune]byte{'\f': 10, '^': 20, '{': 40, '}': 41, '\\': 47, '[': 60, '~': 61, ']': 62, '|': 64, '€': 101}

func septets(text string) (out []byte, ok bool) {
	for _, r := range text {
		if i := slices.Index(gsm, r); i >= 0 && r != 0x1b {
			out = append(out, byte(i))
		} else if e, found := gsmExt[r]; found {
			out = append(out, 0x1b, e)
		} else {
			return nil, false
		}
	}
	return out, true
}

func pack7(s []byte) []byte {
	out := make([]byte, (len(s)*7+7)/8)
	for i, v := range s {
		p := i * 7
		out[p/8] |= v << (p % 8)
		if p%8 > 1 {
			out[p/8+1] |= v >> (8 - p%8)
		}
	}
	return out
}

func unpack7(d []byte, count, skip int) string {
	var b strings.Builder
	esc := false
	for i := skip; i < count && (i*7+6)/8 < len(d); i++ {
		p := i * 7
		v := int(d[p/8]) >> (p % 8)
		if p%8 > 1 {
			v |= int(d[p/8+1]) << (8 - p%8)
		}
		v &= 0x7f
		switch {
		case esc:
			for r, e := range gsmExt {
				if int(e) == v {
					b.WriteRune(r)
				}
			}
			esc = false
		case v == 0x1b:
			esc = true
		default:
			b.WriteRune(gsm[v])
		}
	}
	return b.String()
}

// parseSubmit разбирает SMS-SUBMIT от телефона.
func parseSubmit(d []byte) (to, text string, ok bool) {
	if len(d) < 4 || d[0]&3 != 1 {
		return
	}
	digits, i := int(d[2]), 4
	if len(d) < i+(digits+1)/2+3 {
		return
	}
	if d[3] == 0x91 {
		to = "+"
	}
	for k := 0; k < digits; k++ {
		n := d[i+k/2] >> (4 * (k % 2)) & 0x0f
		to += string("0123456789*#abc?"[n])
	}
	i += (digits + 1) / 2
	dcs := d[i+1]
	i += 2
	switch d[0] & 0x18 { // срок действия
	case 0x10:
		i++
	case 0x08, 0x18:
		i += 7
	}
	if len(d) <= i {
		return
	}
	count, ud, skip := int(d[i]), d[i+1:], 0
	if d[0]&0x40 != 0 && len(ud) > 0 { // пропускаем заголовок UDH
		skip = int(ud[0]) + 1
	}
	class := dcs & 0x0c
	if dcs&0xf0 == 0xf0 {
		class = dcs & 0x04
	}
	switch class {
	case 0:
		return to, unpack7(ud, count, (skip*8+6)/7), true
	case 8:
		var u []uint16
		for k := skip; k+1 < min(count, len(ud)); k += 2 {
			u = append(u, uint16(ud[k])<<8|uint16(ud[k+1]))
		}
		return to, string(utf16.Decode(u)), true
	}
	if count > len(ud) || skip > count {
		return
	}
	return to, string(ud[skip:count]), true
}

// deliverTPDU делит текст на части и строит SMS-DELIVER.
func deliverTPDU(from, text string, now time.Time) (out [][]byte) {
	var digits []byte
	for _, r := range from {
		if r >= '0' && r <= '9' {
			digits = append(digits, byte(r-'0'))
		}
	}
	head := []byte{0x04, byte(len(digits)), 0x81}
	for k := 0; k < len(digits); k += 2 {
		hi := byte(0x0f)
		if k+1 < len(digits) {
			hi = digits[k+1]
		}
		head = append(head, hi<<4|digits[k])
	}
	bcd := func(v int) byte { return byte(v%10<<4 | v/10) }
	// Телефон показывает цифры как есть, поэтому кодируем местное время и смещение.
	t := now.In(location)
	_, offset := t.Zone()
	zone := bcd(max(offset, -offset) / 900)
	if offset < 0 {
		zone |= 0x08
	}
	stamp := []byte{bcd(t.Year() % 100), bcd(int(t.Month())), bcd(t.Day()),
		bcd(t.Hour()), bcd(t.Minute()), bcd(t.Second()), zone}
	build := func(dcs byte, udl int, ud []byte) {
		p := append(slices.Clone(head), 0, dcs)
		p = append(append(p, stamp...), byte(udl))
		out = append(out, append(p, ud...))
	}
	if s, ok := septets(text); ok {
		for len(s) > 0 {
			n := min(160, len(s))
			if n < len(s) && s[n-1] == 0x1b {
				n--
			}
			build(0, n, pack7(s[:n]))
			s = s[n:]
		}
		return
	}
	u := utf16.Encode([]rune(text))
	for len(u) > 0 {
		n := min(70, len(u))
		if n < len(u) && u[n-1] >= 0xd800 && u[n-1] < 0xdc00 {
			n--
		}
		var b []byte
		for _, c := range u[:n] {
			b = append(b, byte(c>>8), byte(c))
		}
		build(8, len(b), b)
		u = u[n:]
	}
	return
}

func (s *Server) transmit(c *Call, kind byte, data ...byte) {
	s.mu.Lock()
	c.modem.send(kind, data)
	s.mu.Unlock()
}

func (s *Server) expect(c *Call) []byte {
	select {
	case f := <-c.modem.frames:
		return f
	case <-time.After(8 * time.Second):
		return nil
	}
}

// smsReceive: телефон позвонил в SMS-центр.
func (s *Server) smsReceive(c *Call, from string) {
	defer s.hangup(c.id)
	time.Sleep(700 * time.Millisecond)
	var f []byte
	for try := 0; try < 3 && f == nil; try++ {
		s.transmit(c, smsEst)
		f = s.expect(c)
	}
	var previous []byte
	for f != nil && f[0] == smsData {
		to, text, ok := parseSubmit(f[2:])
		text = strings.TrimRight(text, "\x00")
		if !ok || text == "" {
			s.transmit(c, smsNack, 0, 0xff, 0)
		} else {
			status := "202 Accepted"
			if !slices.Equal(f, previous) { // повтор не доставляем дважды
				if isSMSUser(to) {
					status = s.enqueue(to, sms{from: from, text: text, byPhone: true})
				} else if _, found := s.lookup(to); found {
					go func() {
						if r := s.send(from, to, "text/plain;charset=UTF-8", text); !strings.HasPrefix(r, "20") {
							s.reportFailure(to, sms{from: from, text: text, byPhone: true})
						}
					}()
				} else {
					status = "404 Not Found"
				}
			}
			log.Printf("SMS %s -> %s: %s", from, to, status)
			// Вместо кода ошибки на телефоне принимаем SMS и отвечаем понятным текстом.
			if !strings.HasPrefix(status, "20") && !slices.Equal(f, previous) &&
				strings.HasPrefix(s.enqueue(from, sms{from: *smsc, text: failureText(to), report: true}), "20") {
				status = "202 Accepted"
			}
			if strings.HasPrefix(status, "20") {
				previous = f
				s.transmit(c, smsAck, 0, 0)
			} else {
				s.transmit(c, smsNack, 0, 0xff, 0)
			}
		}
		f = s.expect(c)
	}
}

// queueSMS puts a message into the in-memory queue.
func (s *Server) queueSMS(from, to, text string) string {
	return s.enqueue(to, sms{from: from, text: text})
}

func (s *Server) enqueue(to string, m sms) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.outbox[to]) >= 20 || len(m.text) > 2000 {
		return "480 Temporarily Unavailable"
	}
	s.outbox[to] = append(s.outbox[to], m)
	if len(s.outbox[to]) == 1 {
		go s.deliver(to)
	}
	return "202 Accepted"
}

// reportFailure tells the sender the way the message was sent: SMS or SIP MESSAGE.
func (s *Server) reportFailure(to string, m sms) {
	if m.report { // never report a report
		return
	}
	if m.byPhone || isSMSUser(m.from) {
		status := s.enqueue(m.from, sms{from: *smsc, text: failureText(to), report: true})
		log.Printf("failure report to %s queued as SMS: %s", m.from, status)
		return
	}
	text := failureText(to) + "\n> " + m.text
	for try := 1; try <= *smsTries; try++ { // the sender may be offline too
		status := s.send(to, m.from, "text/plain;charset=UTF-8", text)
		log.Printf("failure report %s -> %s: %s", to, m.from, status)
		if strings.HasPrefix(status, "20") {
			return
		}
		time.Sleep(retryPause)
	}
}

func (s *Server) deliver(to string) {
	tries := 0
	for {
		time.Sleep(2 * time.Second) // отправитель успеет освободить линию
		s.mu.Lock()
		if len(s.outbox[to]) == 0 {
			s.mu.Unlock()
			return
		}
		msg := s.outbox[to][0]
		s.mu.Unlock()
		ok := s.deliverOne(to, msg)
		tries++
		if !ok && tries < *smsTries {
			log.Printf("SMS for %s not delivered yet (attempt %d)", to, tries)
			time.Sleep(retryPause)
			continue
		}
		log.Printf("SMS for %s: delivered=%v", to, ok)
		tries = 0
		if !ok {
			go s.reportFailure(to, msg)
		}
		s.mu.Lock()
		s.outbox[to] = s.outbox[to][1:]
		empty := len(s.outbox[to]) == 0
		s.mu.Unlock()
		if empty { // следующий queueSMS запустит новый обработчик
			return
		}
	}
}

// deliverOne звонит телефону с номера SMS-центра и ждёт от него SMS_EST.
func (s *Server) deliverOne(to string, msg sms) bool {
	c, _ := s.dial(to, *smsc, "\x00sms"+token(), newModem(), nil)
	if c == nil {
		return false
	}
	defer s.hangup(c.id)
	if f := s.expect(c); f == nil || f[0] != smsEst {
		return false
	}
	for _, pdu := range deliverTPDU(msg.from, msg.text, time.Now()) {
		var f []byte
		for try := 0; try < 3; try++ {
			s.transmit(c, smsData, pdu...)
			if f = s.expect(c); f != nil && f[0] != smsErr && f[0] != smsEst {
				break
			}
		}
		if f == nil || f[0] != smsAck {
			return false
		}
	}
	s.transmit(c, smsRel)
	time.Sleep(time.Second)
	return true
}
