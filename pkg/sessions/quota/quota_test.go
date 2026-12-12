package quota_test

import (
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/quota"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)} }

func start(t *testing.T, l *quota.Limiter, user, sid string) error {
	t.Helper()
	r, err := l.Reserve(user)
	if err != nil {
		return err
	}
	r.Commit(sid)
	return nil
}

func TestTheLimitCountsOneUsersStartsInTheLastHour(t *testing.T) {
	c := newClock()
	l := quota.New(3, c.Now)
	for i := range 3 {
		if err := start(t, l, "ann", "ses_"+strconv.Itoa(i)); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
		c.Advance(10 * time.Minute)
	}
	err := start(t, l, "ann", "ses_x")
	var ex *quota.ExceededError
	if !errors.Is(err, quota.ErrExceeded) || !errors.As(err, &ex) {
		t.Fatalf("4th start: %v", err)
	}
	if ex.RetryAfter() != 30*time.Minute {
		t.Errorf("RetryAfter = %v, want the 30 min until the first start leaves the window", ex.RetryAfter())
	}
	if err := start(t, l, "bob", "ses_b"); err != nil {
		t.Errorf("another user: %v", err)
	}
	c.Advance(30*time.Minute + time.Second)
	if err := start(t, l, "ann", "ses_y"); err != nil {
		t.Errorf("after the first start aged out: %v", err)
	}
}

func TestReservationsCountUntilCancelled(t *testing.T) {
	l := quota.New(1, newClock().Now)
	r, err := l.Reserve("ann")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Reserve("ann"); !errors.Is(err, quota.ErrExceeded) {
		t.Fatalf("second reservation while one is in flight: %v", err)
	}
	r.Cancel()
	r.Cancel()
	if err := start(t, l, "ann", "ses_1"); err != nil {
		t.Fatalf("after Cancel: %v", err)
	}
}

func TestCommitOfACountedSessionCountsOnce(t *testing.T) {
	l := quota.New(2, newClock().Now)
	for range 5 {
		if err := start(t, l, "ann", "ses_same"); err != nil {
			t.Fatal(err)
		}
	}
	if err := start(t, l, "ann", "ses_other"); err != nil {
		t.Fatalf("a replayed start must not use the quota: %v", err)
	}
	if err := start(t, l, "ann", "ses_third"); !errors.Is(err, quota.ErrExceeded) {
		t.Fatalf("third distinct session: %v", err)
	}
}

func TestLoadCountsHumanSessionsFromTheLastHourOnly(t *testing.T) {
	c := newClock()
	at := func(ago time.Duration) string { return c.Now().Add(-ago).Format(time.RFC3339Nano) }
	sum := func(id string, src session.Source, by string, ago time.Duration) session.Summary {
		return session.Summary{ID: id, Source: src, RequestedBy: by, CreatedAt: at(ago)}
	}
	l := quota.New(2, c.Now)
	l.Load([]session.Summary{
		sum("ses_1", session.SourceHuman, "ann", 5*time.Minute),
		sum("ses_2", session.SourceHuman, "ann", 59*time.Minute),
		sum("ses_3", session.SourceHuman, "ann", 61*time.Minute),
		sum("ses_4", session.SourceTrigger, "ann", time.Minute),
		sum("ses_5", session.SourceHuman, "bob", time.Minute),
		{ID: "ses_6", Source: session.SourceHuman, RequestedBy: "ann", CreatedAt: "garbage"},
	})
	var ex *quota.ExceededError
	if err := start(t, l, "ann", "ses_new"); !errors.As(err, &ex) {
		t.Fatalf("ann has 2 starts in the hour: %v", err)
	}
	if ex.RetryAfter() != time.Minute {
		t.Errorf("RetryAfter = %v, want 1 min (the 59-minute-old start leaves first)", ex.RetryAfter())
	}
	if err := start(t, l, "bob", "ses_new"); err != nil {
		t.Errorf("bob: %v", err)
	}
}

func TestConcurrentStartsNeverExceedTheLimit(t *testing.T) {
	l := quota.New(20, newClock().Now)
	var wg sync.WaitGroup
	var ok, refused int
	var mu sync.Mutex
	for i := range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := start(t, l, "ann", "ses_"+strconv.Itoa(i))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else {
				refused++
			}
		}()
	}
	wg.Wait()
	if ok != 20 || refused != 80 {
		t.Fatalf("ok=%d refused=%d", ok, refused)
	}
}
