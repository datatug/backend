package api4datatug

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// Per-instance abuse limits applied before any authority or provider call.
const (
	quickSearchIPRate     = 5
	quickSearchScopeRate  = 10
	quickSearchLimiterMax = 4096
)

type quickSearchLimiter struct {
	mu            sync.Mutex
	ips, scopes   map[string]*rate.Limiter
	ipRate, scope rate.Limit
	now           func() time.Time
}

var quickSearchLimits = newQuickSearchLimiter()

func newQuickSearchLimiter() *quickSearchLimiter {
	return &quickSearchLimiter{ips: map[string]*rate.Limiter{}, scopes: map[string]*rate.Limiter{}, ipRate: quickSearchIPRate, scope: quickSearchScopeRate, now: time.Now}
}

func (l *quickSearchLimiter) take(m map[string]*rate.Limiter, key string, limit rate.Limit) bool {
	lim := m[key]
	if lim == nil {
		if len(m) >= quickSearchLimiterMax {
			clear(m) // bounded memory; a flood only resets its own budgets.
		}
		lim = rate.NewLimiter(limit, int(limit))
		m[key] = lim
	}
	return lim.AllowN(l.now(), 1)
}

// allow charges the client IP first so one abuser cannot drain a scope's budget by being refused.
func (l *quickSearchLimiter) allow(ip, scope string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.take(l.ips, ip, l.ipRate) && l.take(l.scopes, scope, l.scope)
}

// clientIP prefers the last X-Forwarded-For hop (appended by the trusted front end) over the peer address.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
