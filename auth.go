package main

// SIP digest-аутентификация (MD5) по файлу "логин:пароль".

import (
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	realm    = "sipconf"
	nonceTTL = 5 * time.Minute
)

var (
	accountsMu sync.RWMutex
	accounts   map[string]string
	nonceKey   = token() + token()
	authFails  = map[string]*failure{} // только из цикла чтения SIP
	param      = regexp.MustCompile(`(\w+)\s*=\s*(?:"([^"]*)"|([^,\s]+))`)
)

// readAccounts: по строке "логин:пароль"; пустые строки и # пропускаются.
func readAccounts(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i, line := range strings.Split(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		user, pass, ok := strings.Cut(line, ":")
		if !ok || user == "" || pass == "" {
			return nil, fmt.Errorf("%s, line %d: expected login:password", path, i+1)
		}
		out[user] = pass
	}
	return out, nil
}

// watchAccounts раз в минуту перечитывает файл. При ошибке остаются прежние данные.
func (s *Server) watchAccounts(path string) {
	for range time.Tick(time.Minute) {
		fresh, err := readAccounts(path)
		if err != nil {
			log.Printf("auth: %v (keeping the previous list)", err)
			continue
		}
		accountsMu.Lock()
		var revoked []string
		for user, pass := range accounts {
			if fresh[user] != pass {
				revoked = append(revoked, user)
			}
		}
		changed := len(revoked) > 0 || len(fresh) != len(accounts)
		accounts = fresh
		accountsMu.Unlock()
		if changed {
			log.Printf("auth: list reloaded, users: %d", len(fresh))
		}
		for _, user := range revoked {
			s.revoke(user)
		}
	}
}

// revoke снимает регистрацию и разрывает вызовы удалённого или изменённого пользователя.
func (s *Server) revoke(user string) {
	s.mu.Lock()
	var ids []string
	for name := range s.users {
		if unescape(name) == user {
			s.dropUser(name, "access revoked")
		}
	}
	for id, c := range s.calls {
		if unescape(c.user) == user {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.hangup(id)
	}
}

func unescape(v string) string {
	if d, err := url.PathUnescape(v); err == nil {
		return d
	}
	return v
}

func md5hex(v string) string {
	sum := md5.Sum([]byte(v))
	return hex.EncodeToString(sum[:])
}

// nonce не хранится: это время и подпись, привязанная к IP клиента.
func nonce(ts int64, ip net.IP) string {
	h := hmac.New(sha256.New, []byte(nonceKey))
	fmt.Fprintf(h, "%d|%s", ts, ip)
	return fmt.Sprintf("%x.%x", ts, h.Sum(nil)[:16])
}

// authorize проверяет, что запрос подписан паролем пользователя user.
// Если нет, сам отвечает клиенту и возвращает false.
func (s *Server) authorize(m *Message, src *net.UDPAddr, user string) bool {
	if *authFile == "" {
		return true
	}
	ip := src.IP.String()
	f := authFails[ip]
	if f != nil && time.Since(f.last) > blockTime {
		delete(authFails, ip)
		f = nil
	}
	if f != nil && f.count >= maxFails {
		s.reply(m, src, "403 Forbidden")
		return false
	}

	p := map[string]string{}
	if h := m.Get("authorization"); strings.HasPrefix(strings.ToLower(h), "digest ") {
		for _, x := range param.FindAllStringSubmatch(h[7:], -1) {
			p[strings.ToLower(x[1])] = x[2] + x[3]
		}
	}
	stale := false
	if p["response"] != "" {
		accountsMu.RLock()
		pass, known := accounts[p["username"]]
		accountsMu.RUnlock()

		ha1 := md5hex(p["username"] + ":" + realm + ":" + pass)
		ha2 := md5hex(m.Method + ":" + p["uri"])
		want := md5hex(ha1 + ":" + p["nonce"] + ":" + ha2)
		if p["qop"] != "" {
			want = md5hex(ha1 + ":" + p["nonce"] + ":" + p["nc"] + ":" + p["cnonce"] + ":" + p["qop"] + ":" + ha2)
		}
		hexTS, _, _ := strings.Cut(p["nonce"], ".")
		ts, _ := strconv.ParseInt(hexTS, 16, 64)
		ours := hmac.Equal([]byte(p["nonce"]), []byte(nonce(ts, src.IP)))
		good := known && subtle.ConstantTimeCompare([]byte(want), []byte(p["response"])) == 1 &&
			userPart(p["uri"]) == userPart(m.URI)

		switch {
		case good && ours && time.Since(time.Unix(ts, 0)) < nonceTTL:
			if p["username"] != unescape(user) { // чужое имя в From/To
				s.reply(m, src, "403 Forbidden")
				return false
			}
			return true
		case good:
			stale = true // пароль верный, но nonce устарел
		default:
			if f == nil {
				f = &failure{}
				authFails[ip] = f
			}
			if f.key != p["response"] {
				f.count, f.last, f.key = f.count+1, time.Now(), p["response"]
				log.Printf("auth: wrong login or password (%s)", addrName(src))
			}
		}
	}
	challenge := fmt.Sprintf(`WWW-Authenticate: Digest realm="%s", nonce="%s", algorithm=MD5, qop="auth"`, realm, nonce(time.Now().Unix(), src.IP))
	if stale {
		challenge += ", stale=true"
	}
	s.reply(m, src, "401 Unauthorized", challenge)
	return false
}
