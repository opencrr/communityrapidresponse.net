package services

import (
	"sync"
	"time"
)

// wrongCodeSweepInterval is the minimum time between full sweeps of all users.
const wrongCodeSweepInterval = time.Hour

type wrongCodeUser struct {
	failures []time.Time // oldest first
	inFlight int
}

// WrongCodeLimiter limits how many wrong postcard codes a user may submit in a
// rolling window. Unlike RateLimiter it counts only failures, not every call.
type WrongCodeLimiter struct {
	mu        sync.Mutex
	limit     int
	window    time.Duration
	now       func() time.Time
	users     map[string]*wrongCodeUser
	lastSweep time.Time
}

// NewWrongCodeLimiter creates a limiter allowing limit wrong codes per window.
func NewWrongCodeLimiter(limit int, window time.Duration, now func() time.Time) *WrongCodeLimiter {
	return &WrongCodeLimiter{
		limit:     limit,
		window:    window,
		now:       now,
		users:     make(map[string]*wrongCodeUser),
		lastSweep: now(),
	}
}

// prune drops failures at least one window old. Caller holds l.mu.
func (l *WrongCodeLimiter) prune(u *wrongCodeUser, now time.Time) {
	cutoff := now.Add(-l.window)
	i := 0
	for i < len(u.failures) && !u.failures[i].After(cutoff) {
		i++
	}
	u.failures = u.failures[i:]
}

// Begin reserves an attempt for userID. When allowed is false the attempt is
// refused, nothing is recorded and finish is a no-op. Otherwise the caller must
// call finish; extra calls do nothing. wrong=true records a failure.
func (l *WrongCodeLimiter) Begin(userID string) (finish func(wrong bool), allowed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if now.Sub(l.lastSweep) >= wrongCodeSweepInterval {
		for id, u := range l.users {
			l.prune(u, now)
			if len(u.failures) == 0 && u.inFlight == 0 {
				delete(l.users, id)
			}
		}
		l.lastSweep = now
	}

	u := l.users[userID]
	if u == nil {
		u = &wrongCodeUser{}
		l.users[userID] = u
	}
	l.prune(u, now)
	if len(u.failures)+u.inFlight >= l.limit {
		if len(u.failures) == 0 && u.inFlight == 0 {
			delete(l.users, userID)
		}
		return func(bool) {}, false
	}
	u.inFlight++

	var once sync.Once
	return func(wrong bool) {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			cur := l.now()
			u := l.users[userID]
			if u == nil {
				u = &wrongCodeUser{}
				l.users[userID] = u
			}
			u.inFlight--
			if wrong {
				u.failures = append(u.failures, cur)
			}
			l.prune(u, cur)
			if len(u.failures) == 0 && u.inFlight == 0 {
				delete(l.users, userID)
			}
		})
	}, true
}
