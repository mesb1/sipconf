package main

// Connect/disconnect events and the log file.

import (
	"io"
	"log"
	"os"
	"time"
)

func setupLog(path string) error {
	log.SetFlags(log.Ldate | log.Ltime)
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	log.SetOutput(io.MultiWriter(f, os.Stderr)) // file first: stderr may be closed
	return nil
}

// userEvent logs one event with the number of registered users. s.mu must be held.
func (s *Server) userEvent(event, user string, b binding) {
	if *logUsers {
		log.Printf("%s: login=%q ip=%s user-agent=%q; users online: %d", event, user, addrName(b.addr), b.agent, len(s.users))
	}
}

// addUser stores a registration; a refresh from the same IP is not a new connection. s.mu must be held.
func (s *Server) addUser(user string, b binding) {
	old, known := s.users[user]
	if known && (!old.addr.IP.Equal(b.addr.IP) || old.addr.Zone != b.addr.Zone) {
		s.dropUser(user, "replaced")
		known = false
	}
	s.users[user] = b
	if !known {
		s.userEvent("connected", user, b)
	}
}

// dropUser removes a registration. s.mu must be held.
func (s *Server) dropUser(user, reason string) {
	if b, ok := s.users[user]; ok {
		delete(s.users, user)
		s.userEvent("disconnected ("+reason+")", user, b)
	}
}

// expireUsers drops registrations that were not refreshed in time.
func (s *Server) expireUsers() {
	for range time.Tick(5 * time.Second) {
		s.mu.Lock()
		for user, b := range s.users {
			if time.Now().After(b.expires) {
				s.dropUser(user, "expired")
			}
		}
		s.mu.Unlock()
	}
}
