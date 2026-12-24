package main

// PIN-коды комнат: абонент набирает "комната*PIN".

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	maxFails  = 5
	blockTime = 5 * time.Minute
)

type failure struct {
	count int
	last  time.Time
	key   string // последняя неудачная попытка: повторы пакета не считаем
}

var (
	roomPins = map[string]string{}
	failures = map[string]*failure{} // по IP; используется только из цикла чтения SIP
)

// loadPins разбирает "100:1234,200:5678".
func loadPins(list string) error {
	for _, item := range strings.Split(list, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		room, pin, ok := strings.Cut(item, ":")
		if !ok || room == "" || pin == "" || strings.Contains(room, "*") {
			return fmt.Errorf("неверный формат -pins (пара номер %q): нужно комната:PIN", room)
		}
		roomPins[room] = pin
	}
	return nil
}

// checkPin возвращает номер комнаты и SIP-статус отказа (пусто, если доступ разрешён).
func checkPin(dialed, key string, ip net.IP) (string, string) {
	if d, err := url.PathUnescape(dialed); err == nil {
		dialed = d
	}
	if len(roomPins) == 0 && *defaultPin == "" {
		return dialed, ""
	}
	room, pin, _ := strings.Cut(dialed, "*")
	want, ok := roomPins[room]
	if !ok {
		want = *defaultPin
	}
	if want == "" {
		return room, ""
	}
	f := failures[ip.String()]
	if f != nil && time.Since(f.last) > blockTime {
		f = nil
	}
	if f != nil && f.count >= maxFails {
		return room, "403 Forbidden"
	}
	if subtle.ConstantTimeCompare([]byte(pin), []byte(want)) == 1 {
		return room, ""
	}
	if f == nil {
		f = &failure{}
		failures[ip.String()] = f
	}
	if f.key != key {
		f.count, f.last, f.key = f.count+1, time.Now(), key
	}
	return room, "403 Forbidden"
}
