// sipconf — минимальный SIP-сервер конференций (UDP, G.711), только стандартная библиотека.
package main

import (
	"flag"
	"log"
	"net"
)

var (
	listen = flag.String("listen", ":5060", "SIP listen address (UDP)")
	pubIP  = flag.String("ip", "", "IP address advertised to clients (auto-detected by default)")
	rtpMin = flag.Int("rtp-min", 10000, "first port of the RTP range")
	rtpMax = flag.Int("rtp-max", 10200, "last port of the RTP range")
)

var (
	allowCalls  = flag.Bool("calls", true, "calls between registered users")
	allowMsg    = flag.Bool("messages", false, "relay SIP MESSAGE between users")
	useSMS      = flag.Bool("sms", false, "SMS per ETSI ES 201 912 (protocol 1)")
	authFile    = flag.String("auth", "", "login:password file; without it everyone is accepted")
	roomList    = flag.String("rooms", "", "the only conference rooms, also closed for registration: 100,200 (empty = any number is a room)")
	maxCallFlag = flag.String("max-call", "0", "maximum call duration: 90, 10s, 20m, 2h (0 = unlimited)")
	userCall    = flag.String("user-max-call", "", "per-login limits overriding -max-call: 201:10m,202:2h (0 = unlimited)")
	regFlag     = flag.String("reg-timeout", "1h", "maximum registration lifetime without refresh")
	rtpFlag     = flag.String("rtp-timeout", "5m", "end a call when no audio arrives for this long (0 = never)")
	logUsers    = flag.Bool("log-users", false, "log users connecting and disconnecting (IP, login, User-Agent, total)")
	logFile     = flag.String("logfile", "", "also write all messages to this file")
	localNet    = flag.String("localnet", "", "local networks that must not get the -ip address: 192.168.1.0/24,10.8.0.0/24")
	localAddr   = flag.String("local-ip", "", "address advertised to local networks (auto-detected by default)")
	useTCP      = flag.Bool("tcp", false, "also accept SIP over TCP on the -listen address")
	smsG722     = flag.Bool("sms-g722", false, "allow SMS over G.722 when the peer offers no G.711")
	smsc        = flag.String("smsc", "9000", "SMS centre number")
	timezone    = flag.String("timezone", "", "SMS time zone: Europe/Berlin or +03:00 (server zone by default)")
	smsLang     = flag.String("sms-lang", "en", "language of the \"not delivered\" SMS: en or ru")
	smsTries    = flag.Int("sms-retries", 10, "delivery attempts for an SMS before the sender is told it failed")
	smsPause    = flag.String("sms-retry-interval", "1m", "pause between SMS delivery attempts: 30s, 1m, 1h")
	smsUsers    = flag.String("sms-users", "", "logins that receive messages as SMS (comma-separated)")
)

var (
	stunSrv    = flag.String("stun", "", "STUN server host:port for internet clients (off by default)")
	useG722    = flag.Bool("g722", false, "enable G.722 (16 kHz)")
	useG729    = flag.Bool("g729", false, "enable G.729A (8 kbit/s)")
	usePCMU    = flag.Bool("pcmu", true, "enable G.711 µ-law")
	usePCMA    = flag.Bool("pcma", true, "enable G.711 A-law")
	defaultPin = flag.String("pin", "", "common PIN for rooms not listed in -pins")
	pinList    = flag.String("pins", "", "room PINs: 100:1234,200:5678")
)

func main() {
	flag.Parse()
	if err := setupLog(*logFile); err != nil {
		log.Fatal(err)
	}
	if !*usePCMU && !*usePCMA && !*useG722 && !*useG729 {
		log.Fatal("all codecs are disabled")
	}
	if *useSMS && !*usePCMU && !*usePCMA && !*smsG722 {
		log.Fatal("SMS requires PCMU, PCMA or -sms-g722")
	}
	if err := loadTimezone(*timezone); err != nil {
		log.Fatal(err)
	}
	if err := loadLocalNets(*localNet, *localAddr); err != nil {
		log.Fatal(err)
	}
	if err := loadLimits(*maxCallFlag, *userCall, *regFlag, *rtpFlag); err != nil {
		log.Fatal(err)
	}
	if d, err := duration(*smsPause); err != nil || d <= 0 || *smsTries < 1 {
		log.Fatal("bad -sms-retries or -sms-retry-interval")
	} else {
		retryPause = d
	}
	if err := loadQuotas(); err != nil {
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
		ringing: map[string]chan struct{}{}, dialing: map[string][2]string{}, seen: map[string][]byte{}, outbox: map[string][]sms{}}
	if *stunSrv != "" { // до запуска чтения из сокета
		if s.public, err = stunQuery(conn, *stunSrv); err != nil {
			log.Print(err)
		} else {
			log.Printf("public SIP address: %s", s.public)
		}
	}
	if *authFile != "" {
		if accounts, err = readAccounts(*authFile); err != nil {
			log.Fatal(err)
		}
		log.Printf("authentication enabled, users: %d", len(accounts))
		go s.watchAccounts(*authFile)
	}
	if *useTCP {
		l, err := net.Listen("tcp4", *listen)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("SIP server listening on TCP %s", l.Addr())
		go s.serveTCP(l)
	}
	go s.mix()
	go s.expireUsers()
	log.Printf("SIP server listening on UDP %s", conn.LocalAddr())

	buf := make([]byte, 65535)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			// В Windows ICMP "port unreachable" приходит как ошибка чтения.
			log.Print(err)
			continue
		}
		if m := parse(string(buf[:n])); m != nil {
			s.dispatch(m, src)
		}
	}
}
