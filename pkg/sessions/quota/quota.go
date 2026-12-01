// Package quota is the per-human startsPerHour limit of Session Store §12.4:
// the starts a user made in the last 60 minutes, counted from session_started
// timestamps. The leader rebuilds the count from the journal's summaries and
// keeps it current as it starts sessions.
package quota

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/morozj01/kaddie/pkg/session"
)

const (
	// DefaultStartsPerHour is quotas.human.startsPerHour's default.
	DefaultStartsPerHour = 20
	// Window is how far back starts count.
	Window = time.Hour
)

// ErrExceeded is what an ExceededError matches with errors.Is.
var ErrExceeded = errors.New("quota: starts per hour exceeded")

// ExceededError says how long until the user's oldest start leaves the window.
type ExceededError struct {
	Limit int
	After time.Duration
}

func (e *ExceededError) Error() string {
	return fmt.Sprintf("%v: the limit is %d in %v", ErrExceeded, e.Limit, Window)
}

func (e *ExceededError) Is(target error) bool { return target == ErrExceeded }

// RetryAfter is when a retry can succeed, at least a second.
func (e *ExceededError) RetryAfter() time.Duration { return max(e.After, time.Second) }

type start struct {
	session string
	at      time.Time
}

// Limiter counts starts per user. It is safe for concurrent use.
type Limiter struct {
	limit int
	now   func() time.Time

	mu      sync.Mutex
	starts  map[string][]start
	pending map[string]int
}

// New returns a Limiter allowing limit starts per Window; a limit of zero or
// less means DefaultStartsPerHour and a nil now means time.Now.
func New(limit int, now func() time.Time) *Limiter {
	if limit <= 0 {
		limit = DefaultStartsPerHour
	}
	if now == nil {
		now = time.Now
	}
	return &Limiter{limit: limit, now: now, starts: map[string][]start{}, pending: map[string]int{}}
}

// Load replaces the counts with those of the Human-source sessions in sums
// that started inside the window.
func (l *Limiter) Load(sums []session.Summary) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.starts = map[string][]start{}
	cutoff := l.now().Add(-Window)
	for _, s := range sums {
		at, err := time.Parse(time.RFC3339Nano, s.CreatedAt)
		if s.Source != session.SourceHuman || err != nil || !at.After(cutoff) {
			continue
		}
		l.starts[s.RequestedBy] = append(l.starts[s.RequestedBy], start{s.ID, at})
	}
	for _, v := range l.starts {
		slices.SortFunc(v, func(a, b start) int { return cmp.Compare(a.at.UnixNano(), b.at.UnixNano()) })
	}
}

// Reservation is one start in flight. Exactly one of Commit and Cancel ends it.
type Reservation struct {
	l    *Limiter
	user string
	done bool
}

// Reserve counts a start by user that is about to be made, so concurrent
// starts cannot all pass the check. It fails with an *ExceededError at the
// limit.
func (l *Limiter) Reserve(user string) (*Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	live := l.prune(user, now)
	if len(live)+l.pending[user] >= l.limit {
		after := time.Duration(0)
		if len(live) > 0 {
			after = live[0].at.Add(Window).Sub(now)
		}
		return nil, &ExceededError{Limit: l.limit, After: after}
	}
	l.pending[user]++
	return &Reservation{l: l, user: user}, nil
}

// Commit records the start of sessionID. A session already counted, as when a
// retried start returns the first attempt's session, is not counted twice.
func (r *Reservation) Commit(sessionID string) {
	l := r.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if !r.release() {
		return
	}
	for _, s := range l.starts[r.user] {
		if s.session == sessionID {
			return
		}
	}
	l.starts[r.user] = append(l.starts[r.user], start{sessionID, l.now()})
}

// Cancel gives the reservation back: the start failed.
func (r *Reservation) Cancel() {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	r.release()
}

func (r *Reservation) release() bool {
	if r.done {
		return false
	}
	r.done = true
	if r.l.pending[r.user]--; r.l.pending[r.user] <= 0 {
		delete(r.l.pending, r.user)
	}
	return true
}

// prune drops user's starts that left the window and returns the rest, oldest
// first.
func (l *Limiter) prune(user string, now time.Time) []start {
	cutoff := now.Add(-Window)
	live := l.starts[user][:0]
	for _, s := range l.starts[user] {
		if s.at.After(cutoff) {
			live = append(live, s)
		}
	}
	if len(live) == 0 {
		delete(l.starts, user)
		return nil
	}
	l.starts[user] = live
	return live
}
