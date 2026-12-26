package handlers

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
)

type checkerClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *checkerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *checkerClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newTestChecker returns a checker with a fixed clock and a compare function that counts its calls.
func newTestChecker(db *database.DB) (*PasswordChecker, *checkerClock, *int32) {
	clock := &checkerClock{t: time.Date(2026, 3, 1, 12, 4, 30, 0, time.UTC)}
	var calls int32
	c := NewPasswordChecker(db, database.NewUserRepository(db))
	c.now = clock.Now
	real := c.compare
	c.compare = func(hash, password []byte) error {
		atomic.AddInt32(&calls, 1)
		return real(hash, password)
	}
	return c, clock, &calls
}

func attemptsFor(t *testing.T, db *database.DB, userID string) int {
	t.Helper()
	var n int
	err := db.QueryRowContext(context.Background(), "SELECT attempts FROM password_check_attempts WHERE user_id = ?", userID).Scan(&n)
	if err != nil {
		t.Fatalf("read attempts: %v", err)
	}
	return n
}

func wantExceeded(t *testing.T, err error) *PasswordAttemptsExceededError {
	t.Helper()
	var exceeded *PasswordAttemptsExceededError
	if !errors.As(err, &exceeded) {
		t.Fatalf("want PasswordAttemptsExceededError, got %v", err)
	}
	if exceeded.RetryAfterSeconds < 1 || exceeded.RetryAfterSeconds > 900 {
		t.Fatalf("retry-after %d out of range", exceeded.RetryAfterSeconds)
	}
	return exceeded
}

func TestPasswordChecker_FiveWrongThenRefused(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_limit")
	c, _, calls := newTestChecker(db)
	ctx := context.Background()

	for i := 0; i < PasswordCheckLimit; i++ {
		if _, err := c.Check(ctx, user.ID, "wrong"); !errors.Is(err, ErrPasswordIncorrect) {
			t.Fatalf("attempt %d: want ErrPasswordIncorrect, got %v", i+1, err)
		}
	}
	before := atomic.LoadInt32(calls)
	exceeded := wantExceeded(t, func() error { _, err := c.Check(ctx, user.ID, "wrong"); return err }())
	// 12:04:30 in the 12:00 window leaves 10m30s.
	if exceeded.RetryAfterSeconds != 630 {
		t.Errorf("retry-after = %d, want 630", exceeded.RetryAfterSeconds)
	}
	if atomic.LoadInt32(calls) != before {
		t.Error("compare ran for a refused attempt")
	}

	// Refusals are not counted.
	for i := 0; i < 3; i++ {
		wantExceeded(t, func() error { _, err := c.Check(ctx, user.ID, testKeyPassword); return err }())
	}
	if n := attemptsFor(t, db, user.ID); n != PasswordCheckLimit {
		t.Errorf("attempts = %d, want %d", n, PasswordCheckLimit)
	}
}

func TestPasswordChecker_EmptyPasswordNotCounted(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_empty")
	c, _, _ := newTestChecker(db)
	if _, err := c.Check(context.Background(), user.ID, ""); !errors.Is(err, ErrPasswordRequired) {
		t.Fatalf("want ErrPasswordRequired, got %v", err)
	}
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM password_check_attempts WHERE user_id = ?", user.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows = %d, err = %v; want none", n, err)
	}
}

func TestPasswordChecker_CorrectPasswordsDoNotCount(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_correct")
	c, _, _ := newTestChecker(db)
	ctx := context.Background()
	for i := 0; i < 6; i++ {
		v, err := c.Check(ctx, user.ID, testKeyPassword)
		if err != nil {
			t.Fatalf("correct check %d: %v", i+1, err)
		}
		if v.UserID != user.ID || v.PasswordHash != testKeyPasswordHash {
			t.Fatalf("unexpected verified password %+v", v)
		}
	}
	if _, err := c.Check(ctx, user.ID, "wrong"); !errors.Is(err, ErrPasswordIncorrect) {
		t.Fatalf("want ErrPasswordIncorrect, got %v", err)
	}
}

func TestPasswordChecker_Mixed(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_mixed")
	c, _, _ := newTestChecker(db)
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		if _, err := c.Check(ctx, user.ID, "wrong"); !errors.Is(err, ErrPasswordIncorrect) {
			t.Fatalf("want ErrPasswordIncorrect, got %v", err)
		}
	}
	if _, err := c.Check(ctx, user.ID, testKeyPassword); err != nil {
		t.Fatalf("right password: %v", err)
	}
	if _, err := c.Check(ctx, user.ID, "wrong"); !errors.Is(err, ErrPasswordIncorrect) {
		t.Fatalf("fifth failure: want ErrPasswordIncorrect, got %v", err)
	}
	_, err := c.Check(ctx, user.ID, testKeyPassword)
	wantExceeded(t, err)
}

func TestPasswordChecker_ParallelWrongGuesses(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_parallel")
	c, _, calls := newTestChecker(db)

	var wg sync.WaitGroup
	var incorrect, exceeded int32
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.Check(context.Background(), user.ID, "wrong")
			var ex *PasswordAttemptsExceededError
			switch {
			case errors.Is(err, ErrPasswordIncorrect):
				atomic.AddInt32(&incorrect, 1)
			case errors.As(err, &ex):
				atomic.AddInt32(&exceeded, 1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if incorrect != PasswordCheckLimit || exceeded != 10-PasswordCheckLimit || atomic.LoadInt32(calls) != PasswordCheckLimit {
		t.Errorf("incorrect=%d exceeded=%d compares=%d", incorrect, exceeded, atomic.LoadInt32(calls))
	}
}

func TestPasswordChecker_NewWindow(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_window")
	c, clock, _ := newTestChecker(db)
	ctx := context.Background()
	for i := 0; i < PasswordCheckLimit; i++ {
		_, _ = c.Check(ctx, user.ID, "wrong")
	}
	_, err := c.Check(ctx, user.ID, "wrong")
	wantExceeded(t, err)

	clock.Advance(PasswordCheckWindow)
	if _, err := c.Check(ctx, user.ID, "wrong"); !errors.Is(err, ErrPasswordIncorrect) {
		t.Fatalf("want ErrPasswordIncorrect in the new window, got %v", err)
	}
	if n := attemptsFor(t, db, user.ID); n != 1 {
		t.Errorf("attempts = %d, want 1", n)
	}
}

func TestPasswordChecker_FailsClosed(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_closed")
	closed := testDB(t)
	_ = closed.Close()
	c := NewPasswordChecker(closed, database.NewUserRepository(db))
	_, err := c.Check(context.Background(), user.ID, testKeyPassword)
	if !errors.Is(err, ErrPasswordCheckUnavailable) {
		t.Fatalf("want ErrPasswordCheckUnavailable, got %v", err)
	}
}

func TestPasswordChecker_ReleasesWhenRequestCancelled(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_cancel")
	c, _, _ := newTestChecker(db)
	ctx, cancel := context.WithCancel(context.Background())
	c.compare = func(hash, password []byte) error {
		cancel()
		return nil
	}
	if _, err := c.Check(ctx, user.ID, "anything"); err != nil {
		t.Fatalf("check: %v", err)
	}
	if n := attemptsFor(t, db, user.ID); n != 0 {
		t.Errorf("attempts = %d, want 0 after release", n)
	}
}

func TestVerifiedPassword_ConfirmTx(t *testing.T) {
	now := time.Now()
	earlier, later := now.Add(-time.Hour), now.Add(time.Hour)
	claims := &middleware.Claims{UserID: "u1"}
	claims.IssuedAt = nil
	v := VerifiedPassword{UserID: "u1", PasswordHash: "h1"}

	issued := func(ts time.Time) *middleware.Claims {
		c := &middleware.Claims{UserID: "u1"}
		c.IssuedAt = jwt.NewNumericDate(ts)
		return c
	}

	if err := v.ConfirmTx(claims, &database.LockedUserAuth{PasswordHash: "h1"}); err != nil {
		t.Errorf("unchanged: %v", err)
	}
	if err := v.ConfirmTx(claims, &database.LockedUserAuth{PasswordHash: "h2"}); !errors.Is(err, ErrPasswordIncorrect) {
		t.Errorf("changed hash: got %v", err)
	}
	if err := v.ConfirmTx(issued(earlier), &database.LockedUserAuth{PasswordHash: "h1", TokenInvalidatedAt: &now}); !errors.Is(err, errTokenRevoked) {
		t.Errorf("invalidated token: got %v", err)
	}
	if err := v.ConfirmTx(issued(earlier), &database.LockedUserAuth{PasswordHash: "h2", TokenInvalidatedAt: &now}); !errors.Is(err, errTokenRevoked) {
		t.Errorf("token and hash changed: got %v", err)
	}
	if err := v.ConfirmTx(issued(later), &database.LockedUserAuth{PasswordHash: "h1", TokenInvalidatedAt: &now}); err != nil {
		t.Errorf("token issued after invalidation: %v", err)
	}
	if err := v.ConfirmTx(&middleware.Claims{UserID: "u2"}, &database.LockedUserAuth{PasswordHash: "h1"}); !errors.Is(err, ErrPasswordIncorrect) {
		t.Errorf("different user: got %v", err)
	}
	if err := (VerifiedPassword{}).ConfirmTx(&middleware.Claims{}, &database.LockedUserAuth{}); !errors.Is(err, ErrPasswordIncorrect) {
		t.Errorf("zero value: got %v", err)
	}
}

func TestSoftDelete_RemovesPasswordCheckAttempts(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "pc_softdelete")
	c, _, _ := newTestChecker(db)
	_, _ = c.Check(context.Background(), user.ID, "wrong")
	if err := database.NewUserRepository(db).SoftDelete(context.Background(), user.ID, "scrub-"+user.ID, "fingerprint-"+user.ID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM password_check_attempts WHERE user_id = ?", user.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows = %d, err = %v; want none", n, err)
	}
}
