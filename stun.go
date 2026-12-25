package main

// Клиент STUN (RFC 5389): узнаём внешний адрес сокета.

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"time"
)

const cookie = 0x2112A442

// stunQuery вызывается до того, как сокет начнут читать другие горутины.
func stunQuery(c *net.UDPConn, server string) (*net.UDPAddr, error) {
	srv, err := net.ResolveUDPAddr("udp4", server)
	if err != nil {
		return nil, err
	}
	req := make([]byte, 20)
	req[1] = 1 // Binding Request
	binary.BigEndian.PutUint32(req[4:], cookie)
	rand.Read(req[8:])
	defer c.SetReadDeadline(time.Time{})

	buf := make([]byte, 1500)
	for try := 0; try < 2; try++ {
		if _, err := c.WriteToUDP(req, srv); err != nil {
			return nil, err
		}
		c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		for {
			n, _, err := c.ReadFromUDP(buf)
			if err != nil {
				break
			}
			if a := stunParse(buf[:n], req[8:]); a != nil {
				return a, nil
			}
		}
	}
	return nil, errors.New("STUN: no response from " + server)
}

func stunParse(p, txid []byte) *net.UDPAddr {
	if len(p) < 20 || binary.BigEndian.Uint16(p) != 0x0101 || !bytes.Equal(p[8:20], txid) {
		return nil
	}
	var plain *net.UDPAddr
	for a := p[20:]; len(a) >= 4; {
		typ, l := binary.BigEndian.Uint16(a), int(binary.BigEndian.Uint16(a[2:]))
		if len(a) < 4+l {
			break
		}
		if v := a[4 : 4+l]; l >= 8 && v[1] == 1 && (typ == 0x0020 || typ == 0x0001) {
			port := binary.BigEndian.Uint16(v[2:])
			ip := binary.BigEndian.Uint32(v[4:])
			if typ == 0x0020 {
				port ^= cookie >> 16
				ip ^= cookie
			}
			addr := &net.UDPAddr{IP: binary.BigEndian.AppendUint32(nil, ip), Port: int(port)}
			if typ == 0x0020 {
				return addr
			}
			plain = addr
		}
		a = a[min(len(a), 4+(l+3)&^3):]
	}
	return plain
}
