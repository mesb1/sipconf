package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
)

type Message struct {
	Method, URI string
	Status      int // для ответов
	Headers     map[string][]string
	Body        string
}

func (m *Message) Get(k string) string {
	if v := m.Headers[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

var compact = map[string]string{"v": "via", "f": "from", "t": "to", "i": "call-id", "m": "contact", "l": "content-length", "c": "content-type"}

// parse разбирает запросы и ответы; keep-alive пакеты игнорируются.
func parse(raw string) *Message {
	head, body, _ := strings.Cut(raw, "\r\n\r\n")
	lines := strings.Split(head, "\r\n")
	first := strings.Fields(lines[0])
	m := &Message{Headers: map[string][]string{}, Body: body}
	switch {
	case len(first) >= 2 && first[0] == "SIP/2.0":
		m.Status, _ = strconv.Atoi(first[1])
	case len(first) == 3 && first[2] == "SIP/2.0":
		m.Method, m.URI = first[0], first[1]
	default:
		return nil
	}
	for _, l := range lines[1:] {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		if full, ok := compact[k]; ok {
			k = full
		}
		m.Headers[k] = append(m.Headers[k], strings.TrimSpace(v))
	}
	if m.Get("call-id") == "" || m.Get("via") == "" {
		return nil
	}
	return m
}

// userPart: "sip:100@host;x=y" -> "100".
func userPart(uri string) string {
	_, rest, ok := strings.Cut(uri, ":")
	if !ok {
		return ""
	}
	user, _, ok := strings.Cut(rest, "@")
	if !ok {
		return ""
	}
	user, _, _ = strings.Cut(user, ";")
	return user
}

func token() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func response(req *Message, src *net.UDPAddr, status, tag string, extra []string, body string) []byte {
	var b strings.Builder
	b.WriteString("SIP/2.0 " + status + "\r\n")
	for i, v := range req.Headers["via"] {
		if i == 0 { // NAT: отвечаем с received/rport (RFC 3581)
			v = strings.Replace(v, ";rport", ";rport="+strconv.Itoa(src.Port), 1) + ";received=" + src.IP.String()
		}
		b.WriteString("Via: " + v + "\r\n")
	}
	for _, v := range req.Headers["record-route"] {
		b.WriteString("Record-Route: " + v + "\r\n")
	}
	to := req.Get("to")
	if tag != "" && !strings.Contains(to, ";tag=") {
		to += ";tag=" + tag
	}
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\nCall-ID: %s\r\nCSeq: %s\r\n", req.Get("from"), to, req.Get("call-id"), req.Get("cseq"))
	for _, h := range extra {
		b.WriteString(h + "\r\n")
	}
	fmt.Fprintf(&b, "Content-Length: %d\r\n\r\n%s", len(body), body)
	return []byte(b.String())
}

func isLocal(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}

func localIP(dst *net.UDPAddr) string {
	c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: dst.IP, Port: dst.Port})
	if err != nil {
		return "127.0.0.1"
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}
