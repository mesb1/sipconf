// sipconf — минимальный SIP-сервер конференций (UDP, G.711), только стандартная библиотека.
package main

import (
	"flag"
	"log"
	"net"
)

var (
	listen = flag.String("listen", ":5060", "адрес SIP (UDP)")
	pubIP  = flag.String("ip", "", "IP, который сообщать клиентам (по умолчанию определяется сам)")
	rtpMin = flag.Int("rtp-min", 10000, "начало диапазона RTP-портов")
	rtpMax = flag.Int("rtp-max", 10200, "конец диапазона RTP-портов")
)

var (
	allowCalls = flag.Bool("calls", true, "звонки между зарегистрированными пользователями")
	allowMsg   = flag.Bool("messages", false, "пересылка SIP MESSAGE между пользователями")
	useSMS     = flag.Bool("sms", false, "SMS по ETSI ES 201 912 (protocol 1)")
	authFile   = flag.String("auth", "", "файл логин:пароль; без него принимаются все")
	roomList   = flag.String("rooms", "", "номера комнат, под которыми нельзя регистрироваться: 100,200")
	smsc       = flag.String("smsc", "9000", "номер SMS-центра")
	timezone   = flag.String("timezone", "", "часовой пояс для SMS: Europe/Moscow или +03:00 (по умолчанию пояс сервера)")
	smsLang    = flag.String("sms-lang", "ru", "язык SMS об ошибке доставки: ru или en")
	smsUsers   = flag.String("sms-users", "", "логины, получающие сообщения как SMS (через запятую)")
)

var (
	stunSrv    = flag.String("stun", "", "STUN-сервер host:port для клиентов из интернета (по умолчанию выключено)")
	useG722    = flag.Bool("g722", false, "разрешить G.722 (16 кГц)")
	usePCMU    = flag.Bool("pcmu", true, "разрешить G.711 µ-law")
	usePCMA    = flag.Bool("pcma", true, "разрешить G.711 A-law")
	defaultPin = flag.String("pin", "", "общий PIN для комнат, не указанных в -pins")
	pinList    = flag.String("pins", "", "PIN-коды комнат: 100:1234,200:5678")
)

func main() {
	flag.Parse()
	if !*usePCMU && !*usePCMA && !*useG722 {
		log.Fatal("выключены все кодеки")
	}
	if *useSMS && !*usePCMU && !*usePCMA {
		log.Fatal("для SMS нужен PCMU или PCMA")
	}
	if err := loadTimezone(*timezone); err != nil {
		log.Fatal(err)
	}
	if err := loadPins(*pinList); err != nil {
		log.Fatal(err)
	}
	addr, err := net.ResolveUDPAddr("udp4", *listen)
	if err != nil {
		log.Fatal(err)
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		log.Fatal(err)
	}
	s := &Server{conn: conn, calls: map[string]*Call{}, users: map[string]binding{}, pending: map[string]chan *Message{},
		ringing: map[string]chan struct{}{}, seen: map[string][]byte{}, outbox: map[string][]sms{}}
	if *stunSrv != "" { // до запуска чтения из сокета
		if s.public, err = stunQuery(conn, *stunSrv); err != nil {
			log.Print(err)
		} else {
			log.Printf("внешний SIP-адрес: %s", s.public)
		}
	}
	if *authFile != "" {
		if accounts, err = readAccounts(*authFile); err != nil {
			log.Fatal(err)
		}
		log.Printf("аутентификация включена, пользователей: %d", len(accounts))
		go s.watchAccounts(*authFile)
	}
	go s.mix()
	log.Printf("SIP-сервер слушает UDP %s", conn.LocalAddr())

	buf := make([]byte, 65535)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			// В Windows ICMP "port unreachable" приходит как ошибка чтения.
			log.Print(err)
			continue
		}
		if m := parse(string(buf[:n])); m != nil {
			s.handle(m, src)
		}
	}
}
