package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
)

// PasswordCheckLimit is the number of wrong passwords allowed per user per window.
const PasswordCheckLimit = 5

// PasswordCheckWindow is the fixed, clock-aligned window the limit applies to.
const PasswordCheckWindow = 15 * time.Minute

var (
	// ErrPasswordRequired is returned for an empty password. It is never counted.
	ErrPasswordRequired = errors.New("password required")
	// ErrPasswordIncorrect is returned for a wrong password, or one that changed after the check.
	ErrPasswordIncorrect = errors.New("password incorrect")
	// ErrPasswordCheckUnavailable is returned when the attempt could not be recorded. The check fails closed.
	ErrPasswordCheckUnavailable = errors.New("password check unavailable")
)

// PasswordAttemptsExceededError is returned when the user has used all attempts in the window.
type PasswordAttemptsExceededError struct {
	// RetryAfterSeconds is the whole seconds left in the window, from 1 to 900.
	RetryAfterSeconds int
}

func (e *PasswordAttemptsExceededError) Error() string {
	return fmt.Sprintf("too many incorrect passwords, retry in %d seconds", e.RetryAfterSeconds)
}

// VerifiedPassword is the proof that a password matched the hash it carries at check time.
type VerifiedPassword struct {
	UserID       string
	PasswordHash string
}

// PasswordChecker verifies the signed-in user's password with a per-user limit on wrong guesses.
type PasswordChecker struct {
	db       *database.DB
	userRepo *database.UserRepository
	now      func() time.Time
	compare  func(hash, password []byte) error
}

// NewPasswordChecker creates a PasswordChecker.
func NewPasswordChecker(db *database.DB, userRepo *database.UserRepository) *PasswordChecker {
	return &PasswordChecker{
		db:       db,
		userRepo: userRepo,
		now:      time.Now,
		compare:  bcrypt.CompareHashAndPassword,
	}
}

// Check reserves an attempt, compares the password and returns proof of a match.
func (c *PasswordChecker) Check(ctx context.Context, userID, password string) (VerifiedPassword, error) {
	if password == "" {
		return VerifiedPassword{}, ErrPasswordRequired
	}

	now := c.now().UTC()
	windowStart := now.Truncate(PasswordCheckWindow)

	if err := c.reserve(ctx, userID, now, windowStart); err != nil {
		return VerifiedPassword{}, err
	}

	user, err := c.userRepo.GetByID(ctx, userID)
	if err != nil {
		c.release(ctx, userID, windowStart)
		return VerifiedPassword{}, fmt.Errorf("%w: reading user: %v", ErrPasswordCheckUnavailable, err)
	}

	if c.compare([]byte(user.PasswordHash), []byte(password)) != nil {
		return VerifiedPassword{}, ErrPasswordIncorrect
	}
	c.release(ctx, userID, windowStart)
	return VerifiedPassword{UserID: userID, PasswordHash: user.PasswordHash}, nil
}

// reserve counts an attempt in its own short transaction, refusing it when over the limit.
func (c *PasswordChecker) reserve(ctx context.Context, userID string, now, windowStart time.Time) error {
	unavailable := func(err error) error {
		return fmt.Errorf("%w: %v", ErrPasswordCheckUnavailable, err)
	}

	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return unavailable(err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO password_check_attempts (user_id, window_start, attempts) VALUES (?, ?, 1)
		ON DUPLICATE KEY UPDATE
			attempts = IF(window_start = VALUES(window_start), attempts + 1, 1),
			window_start = VALUES(window_start)`, userID, windowStart); err != nil {
		return unavailable(err)
	}

	var attempts int
	if err := tx.QueryRowContext(ctx, `SELECT attempts FROM password_check_attempts WHERE user_id = ?`, userID).Scan(&attempts); err != nil {
		return unavailable(err)
	}

	if attempts > PasswordCheckLimit {
		// The rollback is what keeps a refused attempt uncounted; without it, fail closed.
		if err := tx.Rollback(); err != nil {
			return unavailable(err)
		}
		left := int((windowStart.Add(PasswordCheckWindow).Sub(now) + time.Second - 1) / time.Second)
		maxSeconds := int(PasswordCheckWindow / time.Second)
		if left < 1 {
			left = 1
		}
		if left > maxSeconds {
			left = maxSeconds
		}
		return &PasswordAttemptsExceededError{RetryAfterSeconds: left}
	}

	if err := tx.Commit(); err != nil {
		return unavailable(err)
	}
	return nil
}

// release gives back a reserved attempt. A failure only costs one extra counted attempt.
func (c *PasswordChecker) release(ctx context.Context, userID string, windowStart time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := c.db.ExecContext(ctx,
		`UPDATE password_check_attempts SET attempts = GREATEST(attempts - 1, 0) WHERE user_id = ? AND window_start = ?`,
		userID, windowStart); err != nil {
		slog.ErrorContext(ctx, "failed to release password check attempt", "user_id", userID, "error", err)
	}
}

// ConfirmTx confirms, under the caller's row lock, that the token is still valid and the password
// has not changed since Check.
func (v VerifiedPassword) ConfirmTx(claims *middleware.Claims, locked *database.LockedUserAuth) error {
	if locked.TokenInvalidatedAt != nil && claims.IssuedAt != nil && !claims.IssuedAt.After(*locked.TokenInvalidatedAt) {
		return errTokenRevoked
	}
	if v.UserID == "" || v.UserID != claims.UserID || locked.PasswordHash != v.PasswordHash {
		return ErrPasswordIncorrect
	}
	return nil
}

// writePasswordCheckError maps the checker's errors to responses. wrong is written for a wrong
// password. It reports whether err was one of the checker's errors.
func writePasswordCheckError(w http.ResponseWriter, err error, wrongStatus int, wrongMessage string) bool {
	var exceeded *PasswordAttemptsExceededError
	switch {
	case errors.As(err, &exceeded):
		w.Header().Set("Retry-After", strconv.Itoa(exceeded.RetryAfterSeconds))
		writeError(w, http.StatusTooManyRequests, "password_attempts_exceeded",
			"Too many incorrect passwords. Wait 15 minutes and try again. If you think someone else knows your password, reset it from the sign-in page. Resetting can make your encryption key backup unreadable, because it is locked with your current password, and you could lose access to encrypted chat links.")
	case errors.Is(err, ErrPasswordCheckUnavailable):
		writeError(w, http.StatusServiceUnavailable, "password_check_unavailable", "Password check is unavailable. Try again shortly.")
	case errors.Is(err, ErrPasswordIncorrect):
		writeError(w, wrongStatus, "invalid_password", wrongMessage)
	default:
		return false
	}
	return true
}
