package main

import "strings"

// activity counts current conversations (a private call or a non-empty room) and their participants.
// SMS sessions are not calls. s.mu must be held.
func (s *Server) activity() (calls, participants int) {
	rooms := map[string]int{}
	for _, c := range s.calls {
		if c.modem == nil {
			rooms[c.room]++
		}
	}
	for room, n := range rooms {
		if strings.HasPrefix(room, "\x00") && n < 2 {
			continue // the other side of a private call is not connected
		}
		calls++
		participants += n
	}
	return
}
