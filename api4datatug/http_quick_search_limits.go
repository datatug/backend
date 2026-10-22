package api4datatug

import (
	"net"
	"net/http"
	"net/netip"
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

// cloudflareRanges are Cloudflare's published edge ranges, copied on 2026-10-22 from
// https://www.cloudflare.com/ips-v4 and https://www.cloudflare.com/ips-v6.
// Refresh them when Cloudflare announces changes; a stale list only makes the limiter
// treat a new edge address as one (shared) client.
var cloudflareRanges = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
		"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
		"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
		"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
		"2a06:98c0::/29", "2c0f:f248::/32",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func isCloudflare(ip netip.Addr) bool {
	for _, p := range cloudflareRanges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// limiterAddress aggregates IPv6 clients to their /64 so one host cannot rotate addresses.
func limiterAddress(ip netip.Addr) string {
	ip = ip.Unmap()
	if ip.Is6() {
		prefix, _ := ip.Prefix(64)
		return prefix.String()
	}
	return ip.String()
}

// clientIP takes the last X-Forwarded-For entry (appended by Google's front end, never a
// client-supplied one). Behind Cloudflare that entry is a Cloudflare edge address, so when it
// lies in Cloudflare's ranges the CF-Connecting-IP header names the client; from any other
// last hop that header is attacker-controlled and ignored.
func clientIP(r *http.Request) string {
	var last netip.Addr
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		last, _ = netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1]))
	}
	if !last.IsValid() {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		peer, err := netip.ParseAddr(host)
		if err != nil {
			return r.RemoteAddr
		}
		last = peer
	}
	if isCloudflare(last.Unmap()) {
		if client, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); err == nil {
			return limiterAddress(client)
		}
	}
	return limiterAddress(last)
}
