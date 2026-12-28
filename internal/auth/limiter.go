package auth

import (
	"net/netip"
	"sync"
	"time"
)

// limiter is a sliding-window attempt counter keyed by client network.
//
// Callers reserve a slot before doing the work being limited and refund it if the attempt
// turns out to be legitimate, so parallel requests cannot slip past the limit while earlier
// ones are still being checked.
type limiter struct {
	max    int
	window time.Duration
	mu     sync.Mutex
	hits   map[string][]time.Time
}

func newLimiter(maxHits int, window time.Duration) *limiter {
	return &limiter{max: maxHits, window: window, hits: map[string][]time.Time{}}
}

func keepAfter(times []time.Time, cut time.Time) []time.Time {
	var keep []time.Time
	for _, t := range times {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	return keep
}

// reserve records an attempt for key and reports whether it is within the limit.
// The returned time identifies the reservation for refund.
func (l *limiter) reserve(key string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cut := now.Add(-l.window)
	keep := keepAfter(l.hits[key], cut)
	if len(keep) >= l.max {
		l.hits[key] = keep
		return time.Time{}, false
	}
	if _, tracked := l.hits[key]; !tracked && len(l.hits) >= maxTrackedIPs {
		l.makeRoomLocked(cut)
	}
	l.hits[key] = append(keep, now)
	return now, true
}

// refund removes a reservation made by reserve.
func (l *limiter) refund(key string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	times := l.hits[key]
	for i, t := range times {
		if t.Equal(at) {
			times = append(times[:i], times[i+1:]...)
			break
		}
	}
	if len(times) == 0 {
		delete(l.hits, key)
	} else {
		l.hits[key] = times
	}
}

func (l *limiter) makeRoomLocked(cut time.Time) {
	for k, times := range l.hits {
		if keep := keepAfter(times, cut); len(keep) == 0 {
			delete(l.hits, k)
		} else {
			l.hits[k] = keep
		}
	}
	if len(l.hits) >= maxTrackedIPs {
		for k := range l.hits {
			delete(l.hits, k)
			break
		}
	}
}

// limiterKey groups IPv6 clients by /64, the smallest block normally assigned to one customer,
// so a single host cannot get a fresh allowance by rotating addresses. IPv4 is keyed per address.
func limiterKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return p.String()
}
