package hub

import (
	"sync"
	"time"
)

// LoginLimiter limits failed logins per username and per client IP using a
// sliding window. It never reveals whether a username exists: the same limit
// applies to unknown names.
type LoginLimiter struct {
	mu       sync.Mutex
	now      func() time.Time
	window   time.Duration
	maxUser  int
	maxIP    int
	maxKeys  int
	failUser map[string][]time.Time
	failIP   map[string][]time.Time
}

// NewLoginLimiter allows 5 failures per username and 20 per IP in 15 minutes.
func NewLoginLimiter(now func() time.Time) *LoginLimiter {
	if now == nil {
		now = time.Now
	}
	return &LoginLimiter{
		now: now, window: 15 * time.Minute, maxUser: 5, maxIP: 20, maxKeys: 10000,
		failUser: map[string][]time.Time{}, failIP: map[string][]time.Time{},
	}
}

func (l *LoginLimiter) prune(m map[string][]time.Time, key string) []time.Time {
	cut := l.now().Add(-l.window)
	ts := m[key]
	i := 0
	for i < len(ts) && !ts[i].After(cut) {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(m, key)
		return nil
	}
	m[key] = ts
	return ts
}

// Allow reports whether a login attempt may proceed. When it may not, it
// returns how long until the oldest failure leaves the window.
func (l *LoginLimiter) Allow(ip, user string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var wait time.Duration
	blocked := false
	check := func(m map[string][]time.Time, key string, max int) {
		ts := l.prune(m, key)
		if len(ts) >= max {
			blocked = true
			if w := ts[len(ts)-max].Add(l.window).Sub(l.now()); w > wait {
				wait = w
			}
		}
	}
	check(l.failUser, user, l.maxUser)
	check(l.failIP, ip, l.maxIP)
	return !blocked, wait
}

// Fail records a failed attempt.
func (l *LoginLimiter) Fail(ip, user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.failUser[user] = append(l.failUser[user], now)
	l.failIP[ip] = append(l.failIP[ip], now)
	l.evict(l.failUser)
	l.evict(l.failIP)
}

// Success clears the username's failures (not the IP's).
func (l *LoginLimiter) Success(user string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failUser, user)
}

// evict keeps memory bounded by dropping expired keys, then arbitrary ones.
func (l *LoginLimiter) evict(m map[string][]time.Time) {
	if len(m) <= l.maxKeys {
		return
	}
	for k := range m {
		l.prune(m, k)
	}
	for k := range m {
		if len(m) <= l.maxKeys {
			return
		}
		delete(m, k)
	}
}
