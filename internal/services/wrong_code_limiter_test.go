package services

import (
	"testing"
	"time"
)

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time          { return c.t }
func (c *testClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestWrongCodeLimiter() (*WrongCodeLimiter, *testClock) {
	c := &testClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return NewWrongCodeLimiter(10, 24*time.Hour, c.now), c
}

func failN(t *testing.T, l *WrongCodeLimiter, user string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		finish, ok := l.Begin(user)
		if !ok {
			t.Fatalf("attempt %d unexpectedly refused", i+1)
		}
		finish(true)
	}
}

func TestWrongCodeLimiter_RefusesEleventhAfterTenFailures(t *testing.T) {
	l, _ := newTestWrongCodeLimiter()
	failN(t, l, "u1", 10)
	if _, ok := l.Begin("u1"); ok {
		t.Fatal("11th attempt should be refused")
	}
	if _, ok := l.Begin("u2"); !ok {
		t.Fatal("other users must not be affected")
	}
}

func TestWrongCodeLimiter_RollingWindow(t *testing.T) {
	l, c := newTestWrongCodeLimiter()
	failN(t, l, "u1", 10)
	c.advance(24*time.Hour - time.Second)
	if _, ok := l.Begin("u1"); ok {
		t.Fatal("should still be refused just before 24h")
	}
	c.advance(time.Second)
	if _, ok := l.Begin("u1"); !ok {
		t.Fatal("should be allowed at 24h")
	}
}

func TestWrongCodeLimiter_RefusedAttemptsDoNotExtend(t *testing.T) {
	l, c := newTestWrongCodeLimiter()
	failN(t, l, "u1", 10)
	c.advance(23 * time.Hour)
	if _, ok := l.Begin("u1"); ok {
		t.Fatal("should be refused")
	}
	c.advance(time.Hour)
	if _, ok := l.Begin("u1"); !ok {
		t.Fatal("refused attempt must not have been recorded")
	}
}

func TestWrongCodeLimiter_FinishNotWrongUsesNoQuota(t *testing.T) {
	l, _ := newTestWrongCodeLimiter()
	failN(t, l, "u1", 9)
	for i := 0; i < 20; i++ {
		finish, ok := l.Begin("u1")
		if !ok {
			t.Fatalf("attempt %d refused", i)
		}
		finish(false)
	}
	finish, ok := l.Begin("u1")
	if !ok {
		t.Fatal("9 failures must not have been cleared or added to")
	}
	finish(true)
	if _, ok := l.Begin("u1"); ok {
		t.Fatal("10 failures should refuse")
	}
}

func TestWrongCodeLimiter_UnfinishedCountAndDoubleFinish(t *testing.T) {
	l, _ := newTestWrongCodeLimiter()
	failN(t, l, "u1", 8)
	f1, ok1 := l.Begin("u1")
	f2, ok2 := l.Begin("u1")
	if !ok1 || !ok2 {
		t.Fatal("first two reservations should be allowed")
	}
	if _, ok := l.Begin("u1"); ok {
		t.Fatal("8 failures + 2 unfinished should refuse")
	}
	f1(false)
	f1(true) // second call does nothing
	f3, ok := l.Begin("u1")
	if !ok {
		t.Fatal("released reservation should free a slot")
	}
	f3(false)
	f2(false)
	if _, ok := l.Begin("u1"); !ok {
		t.Fatal("double finish must not have recorded a failure")
	}
}

func TestWrongCodeLimiter_RemovesOldEntries(t *testing.T) {
	l, c := newTestWrongCodeLimiter()
	failN(t, l, "u1", 3)
	failN(t, l, "u2", 3)
	// Idle user with only a successful attempt is not retained.
	finish, _ := l.Begin("u3")
	finish(false)
	l.mu.Lock()
	if len(l.users) != 2 {
		t.Fatalf("expected 2 tracked users, got %d", len(l.users))
	}
	l.mu.Unlock()
	c.advance(25 * time.Hour)
	if _, ok := l.Begin("u4"); !ok {
		t.Fatal("u4 should be allowed")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.users["u1"]; ok {
		t.Error("u1 should have been swept")
	}
	if _, ok := l.users["u2"]; ok {
		t.Error("u2 should have been swept")
	}
}
