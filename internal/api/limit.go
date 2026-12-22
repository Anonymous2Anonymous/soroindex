package api

import (
	"net"
	"sync"
	"time"
)

type ipWindow struct {
	start     time.Time
	used      int
	remaining int // remaining requests after this one
}
type ipLimiter struct {
	mu        sync.Mutex
	windows   map[string]ipWindow
	nextSweep time.Time
}

// newIPLimiter creates an empty limiter. The per-minute limit is passed to
// each allowN call, so one limiter serves any configured limit.
func newIPLimiter() *ipLimiter {
	return &ipLimiter{windows: make(map[string]ipWindow), nextSweep: time.Now().Add(time.Minute)}
}

// allowN charges cost requests to the peer's window in scope. A cost above
// the limit is charged as the whole window, so a large request can still
// succeed once per minute instead of never. Returns the remaining count after
// the call and the time at which the current window resets (epoch seconds).
//
// scope is the network served: each network keeps its own window per peer,
// so a client using its testnet budget does not spend its mainnet one, and a
// network with a lower limit is not starved by traffic to the other.
func (l *ipLimiter) allowN(scope, remote string, limit, cost int, now time.Time) (bool, int, int64) {
	if cost < 1 {
		cost = 1
	}
	if cost > limit {
		cost = limit
	}
	if limit == 0 {
		return true, limit, 0
	}
	ip, _, err := net.SplitHostPort(remote)
	if err != nil {
		ip = remote
	}
	// A NUL cannot appear in a network name or an address, so the two
	// parts of the key never run together.
	key := scope + "\x00" + ip
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]ipWindow{}
	}
	if !now.Before(l.nextSweep) {
		for key, w := range l.windows {
			if now.Sub(w.start) >= time.Minute {
				delete(l.windows, key)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	w, exists := l.windows[key]
	if !exists && len(l.windows) >= 50000 {
		return false, 0, 0
	}
	if !exists || now.Sub(w.start) >= time.Minute {
		w = ipWindow{start: now, remaining: limit - cost}
	} else {
		w.remaining -= cost
		if w.remaining < 0 {
			return false, 0, 0
		}
	}
	w.used += cost
	l.windows[key] = w
	return true, w.remaining, w.start.Add(time.Minute).Unix()
}
