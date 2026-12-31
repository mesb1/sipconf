package main

// Call duration limits, registration lifetime and lost-connection timeout.

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	maxCall, rtpTimeout time.Duration
	regTimeout          = time.Hour
	userMaxCall         = map[string]time.Duration{}
)

// duration accepts seconds ("90") or units: 10s, 20m, 30h, 1h30m.
func duration(v string) (time.Duration, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if n, err := strconv.ParseUint(v, 10, 31); err == nil {
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("bad duration %q: use e.g. 90, 10s, 20m, 2h", v)
	}
	return d, nil
}

func loadLimits(call, users, reg, rtp string) (err error) {
	if maxCall, err = duration(call); err != nil {
		return
	}
	if rtpTimeout, err = duration(rtp); err != nil {
		return
	}
	if regTimeout, err = duration(reg); err != nil {
		return
	}
	if regTimeout < 10*time.Second {
		return fmt.Errorf("-reg-timeout must be at least 10s")
	}
	for _, item := range strings.Split(users, ",") {
		if item = strings.TrimSpace(item); item == "" {
			continue
		}
		user, value, ok := strings.Cut(item, ":")
		if !ok || user == "" {
			return fmt.Errorf("bad -user-max-call entry %q: expected login:duration", item)
		}
		if userMaxCall[user], err = duration(value); err != nil {
			return
		}
	}
	return nil
}

// expired returns why the call must be ended, or "". s.mu must be held.
func (c *Call) expired() string {
	limit, own := userMaxCall[unescape(c.user)]
	if !own {
		limit = maxCall
	}
	if c.modem == nil && limit > 0 && time.Since(c.start) > limit {
		return "duration limit " + limit.String()
	}
	silence := rtpTimeout
	if c.held && silence > 0 { // a phone on hold may legitimately send nothing
		silence = max(silence, 30*time.Minute)
	}
	if silence > 0 && time.Since(c.last) > silence {
		return "no RTP for " + silence.String()
	}
	return ""
}
