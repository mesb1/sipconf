package main

// Limits on online users and simultaneous calls. SMS sessions are not counted.

import (
	"flag"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"time"
)

var (
	maxUsers     = flag.Int("max-users", 0, "maximum number of registered users (0 = unlimited)")
	maxCalls     = flag.Int("max-calls", 0, "maximum simultaneous calls: private calls plus non-empty rooms (0 = unlimited)")
	callsPerUser = flag.String("calls-per-user", "0", "simultaneous calls per login, with overrides: 1,201:3,admin:0 (0 = unlimited)")

	defaultQuota int
	userQuota    = map[string]int{}
)

func loadQuotas() error {
	if *maxUsers < 0 || *maxCalls < 0 {
		return fmt.Errorf("-max-users and -max-calls must not be negative")
	}
	for _, item := range strings.Split(*callsPerUser, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		user, value, own := strings.Cut(item, ":")
		if !own {
			value = user
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 || own && user == "" {
			return fmt.Errorf("bad -calls-per-user entry %q: expected N or login:N", item)
		}
		if own {
			userQuota[user] = n
		} else {
			defaultQuota = n
		}
	}
	return nil
}

// usersFull reports whether a new login may not register. s.mu must be held.
func (s *Server) usersFull(user string) bool {
	if _, known := s.users[user]; known || *maxUsers == 0 {
		return false
	}
	online := 0
	for _, b := range s.users {
		if time.Now().Before(b.expires) {
			online++
		}
	}
	return online >= *maxUsers
}

// userBusy reports whether the login already has as many calls as allowed, ringing ones included. s.mu must be held.
func (s *Server) userBusy(user string) bool {
	user = unescape(user)
	limit, own := userQuota[user]
	if !own {
		limit = defaultQuota
	}
	if limit == 0 {
		return false
	}
	n := 0
	for _, c := range s.calls {
		// Legs of a call that is still being set up are counted through s.dialing.
		id, private := strings.CutPrefix(c.room, "\x00")
		if _, pending := s.dialing[id]; c.modem == nil && !(private && pending) && unescape(c.user) == user {
			n++
		}
	}
	for _, p := range s.dialing {
		if unescape(p[0]) == user || unescape(p[1]) == user {
			n++
		}
	}
	return n >= limit
}

// admit checks the call limits and answers the INVITE itself if one is reached.
// callee is "" for a conference; room is "" for a private call.
func (s *Server) admit(m *Message, src *net.UDPAddr, caller, callee, room string) bool {
	s.mu.Lock()
	calls, _ := s.activity()
	calls += len(s.dialing)
	newCall := true
	for _, c := range s.calls {
		if room != "" && c.room == room {
			newCall = false // joining a running conference adds no call
		}
	}
	status, reason := "", ""
	switch {
	case s.userBusy(caller):
		status, reason = "486 Busy Here", "call limit of "+caller
	case callee != "" && s.userBusy(callee):
		status, reason = "486 Busy Here", "call limit of "+callee
	case *maxCalls > 0 && newCall && calls >= *maxCalls:
		status, reason = "503 Service Unavailable", "server call limit"
	}
	s.mu.Unlock()
	if status == "" {
		return true
	}
	log.Printf("call from %s (%s) rejected: %s", caller, addrName(src), reason)
	s.reply(m, src, status)
	return false
}
