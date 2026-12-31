package main

// SIP over TCP. A TCP peer is a *net.UDPAddr with Zone "tcp", so the rest of the server stays transport-agnostic.

import (
	"bufio"
	"errors"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxConns   = 2000
	maxSIPSize = 65535
)

type tcpPeer struct {
	conn net.Conn
	mu   sync.Mutex // serializes writes
}

var (
	dispatchMu sync.Mutex // messages are handled one at a time
	tcpMu      sync.Mutex
	tcpPeers   = map[string]*tcpPeer{}
)

func isTCP(a *net.UDPAddr) bool { return a != nil && a.Zone == "tcp" }

func transportParam(a *net.UDPAddr) string {
	if isTCP(a) {
		return ";transport=tcp"
	}
	return ""
}

func (s *Server) dispatch(m *Message, src *net.UDPAddr) {
	dispatchMu.Lock()
	defer dispatchMu.Unlock()
	s.handle(m, src)
}

// write sends a SIP message over the peer's transport.
func (s *Server) write(data []byte, dst *net.UDPAddr) error {
	if !isTCP(dst) {
		_, err := s.conn.WriteToUDP(data, dst)
		return err
	}
	tcpMu.Lock()
	p := tcpPeers[dst.String()]
	tcpMu.Unlock()
	if p == nil {
		return errors.New("TCP connection closed")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := p.conn.Write(data)
	if err != nil {
		p.conn.Close() // the reader cleans up
	}
	return err
}

func (s *Server) serveTCP(l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			log.Print(err)
			time.Sleep(time.Second)
			continue
		}
		a := conn.RemoteAddr().(*net.TCPAddr)
		src := &net.UDPAddr{IP: a.IP, Port: a.Port, Zone: "tcp"}
		p := &tcpPeer{conn: conn}
		tcpMu.Lock()
		full := len(tcpPeers) >= maxConns
		if !full {
			tcpPeers[src.String()] = p
		}
		tcpMu.Unlock()
		if full {
			conn.Close()
			continue
		}
		go s.readTCP(p, src)
	}
}

func (s *Server) readTCP(p *tcpPeer, src *net.UDPAddr) {
	defer func() {
		p.conn.Close()
		tcpMu.Lock()
		delete(tcpPeers, src.String())
		tcpMu.Unlock()
		s.mu.Lock() // registrations made over this connection are gone
		for user, b := range s.users {
			if b.addr.String() == src.String() {
				s.dropUser(user, "TCP closed")
			}
		}
		s.mu.Unlock()
	}()
	r := bufio.NewReaderSize(p.conn, maxSIPSize)
	for {
		p.conn.SetReadDeadline(time.Now().Add(65 * time.Minute))
		var head strings.Builder
		length := 0
		for {
			line, err := r.ReadSlice('\n')
			if err != nil || head.Len()+len(line) > maxSIPSize {
				return
			}
			l := strings.TrimRight(string(line), "\r\n")
			if l == "" {
				if head.Len() > 0 {
					break
				}
				continue // keep-alive
			}
			head.WriteString(l + "\r\n")
			k, v, _ := strings.Cut(l, ":")
			if k = strings.TrimSpace(k); strings.EqualFold(k, "content-length") || k == "l" {
				if length, err = strconv.Atoi(strings.TrimSpace(v)); err != nil || length < 0 || length > maxSIPSize {
					return
				}
			}
		}
		body := make([]byte, length)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		if m := parse(head.String() + "\r\n" + string(body)); m != nil {
			s.dispatch(m, src)
		}
	}
}

func addrName(a *net.UDPAddr) string {
	if isTCP(a) {
		return "tcp " + (&net.UDPAddr{IP: a.IP, Port: a.Port}).String()
	}
	return a.String()
}
