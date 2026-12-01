package server

import (
	"net"
	"strings"
	"time"
)

const (
	loginWindow   = time.Minute
	loginLimit    = 10
	maxLoginPeers = 1024
)

type loginAttemptWindow struct {
	started  time.Time
	attempts int
	logged   bool
}

func loginPeer(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return ip.String()
	}
	return "unknown"
}

// admitLogin counts attempts by the direct TCP peer and bounds retained peers.
func (s *Server) admitLogin(peer string, now time.Time) (time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loginAttempts == nil {
		s.loginAttempts = make(map[string]loginAttemptWindow)
	}

	window, ok := s.loginAttempts[peer]
	if ok && now.Before(window.started.Add(loginWindow)) {
		if window.attempts >= loginLimit {
			firstLimit := !window.logged
			window.logged = true
			s.loginAttempts[peer] = window
			return window.started.Add(loginWindow).Sub(now), firstLimit
		}
		window.attempts++
		s.loginAttempts[peer] = window
		return 0, false
	}
	for key, expired := range s.loginAttempts {
		if !now.Before(expired.started.Add(loginWindow)) {
			delete(s.loginAttempts, key)
		}
	}
	if !ok && len(s.loginAttempts) >= maxLoginPeers {
		return loginWindow, false
	}
	s.loginAttempts[peer] = loginAttemptWindow{started: now, attempts: 1}
	return 0, false
}
