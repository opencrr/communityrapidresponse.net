package database

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	gosentry "github.com/getsentry/sentry-go"
	"github.com/google/uuid"

	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

var (
	ErrResetTokenNotFound = errors.New("password reset token not found")
	ErrResetTokenExpired  = errors.New("password reset token has expired")
	ErrResetTokenUsed     = errors.New("password reset token has already been used")
	ErrTooManyResetTokens = errors.New("too many active password reset tokens")
)

// PasswordResetToken represents a password reset token record
type PasswordResetToken struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	TokenHash string     `json:"token_hash"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
}

// PasswordResetRepository handles password reset token database operations
type PasswordResetRepository struct {
	db *DB
}

// NewPasswordResetRepository creates a new password reset repository
func NewPasswordResetRepository(db *DB) *PasswordResetRepository {
	return &PasswordResetRepository{db: db}
}

// Create inserts a new password reset token
func (r *PasswordResetRepository) Create(ctx context.Context, userID, tokenHash string, expiresAt time.Time) (*PasswordResetToken, error) {
	token := &PasswordResetToken{
		ID:        uuid.New().String(),
		UserID:    userID,
		TokenHash: tokenHash,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: expiresAt,
	}

	query := `
		INSERT INTO password_reset_tokens (id, user_id, token_hash, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`
	_, err := r.db.ExecContext(ctx, query,
		token.ID, token.UserID, token.TokenHash, token.CreatedAt, token.ExpiresAt,
	)
	if err != nil {
		return nil, err
	}

	return token, nil
}

// GetByTokenHash retrieves a token by its hash, rejecting used or expired tokens
func (r *PasswordResetRepository) GetByTokenHash(ctx context.Context, tokenHash string) (*PasswordResetToken, error) {
	query := `
		SELECT id, user_id, token_hash, created_at, expires_at, used_at
		FROM password_reset_tokens
		WHERE token_hash = ?
	`

	token := &PasswordResetToken{}
	err := r.db.QueryRowContext(ctx, query, tokenHash).Scan(
		&token.ID, &token.UserID, &token.TokenHash,
		&token.CreatedAt, &token.ExpiresAt, &token.UsedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrResetTokenNotFound
	}
	if err != nil {
		return nil, err
	}

	if token.UsedAt != nil {
		return nil, ErrResetTokenUsed
	}
	if time.Now().UTC().After(token.ExpiresAt) {
		return nil, ErrResetTokenExpired
	}

	return token, nil
}

// ClaimToken claims a password reset token atomically (non-transactional).
// Returns ErrResetTokenUsed if the token has already been used or is expired.
func (r *PasswordResetRepository) ClaimToken(ctx context.Context, tokenID string) error {
	query := `
		UPDATE password_reset_tokens
		SET used_at = ?
		WHERE id = ? AND used_at IS NULL AND expires_at > ?
	`
	result, err := r.db.ExecContext(ctx, query, time.Now().UTC(), tokenID, time.Now().UTC())
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrResetTokenUsed
	}
	return nil
}

// MarkUsed sets the used_at timestamp for a token
func (r *PasswordResetRepository) MarkUsed(ctx context.Context, tokenID string) error {
	query := `UPDATE password_reset_tokens SET used_at = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, time.Now().UTC(), tokenID)
	return err
}

// InvalidateForUser marks all unused tokens for a user as used
func (r *PasswordResetRepository) InvalidateForUser(ctx context.Context, userID string) error {
	query := `
		UPDATE password_reset_tokens
		SET used_at = ?
		WHERE user_id = ? AND used_at IS NULL
	`
	_, err := r.db.ExecContext(ctx, query, time.Now().UTC(), userID)
	return err
}

// CountActiveForUser counts unexpired, unused tokens for a user
func (r *PasswordResetRepository) CountActiveForUser(ctx context.Context, userID string) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM password_reset_tokens
		WHERE user_id = ? AND used_at IS NULL AND expires_at > ?
	`
	var count int
	err := r.db.QueryRowContext(ctx, query, userID, time.Now().UTC()).Scan(&count)
	return count, err
}

// --- Transactional methods for race condition prevention ---

// CountActiveForUserForUpdate counts active tokens with a lock for rate limiting
func (r *PasswordResetRepository) CountActiveForUserForUpdate(ctx context.Context, tx *sql.Tx, userID string) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM password_reset_tokens
		WHERE user_id = ? AND used_at IS NULL AND expires_at > ?
		FOR UPDATE
	`
	var count int
	err := tx.QueryRowContext(ctx, query, userID, time.Now().UTC()).Scan(&count)
	return count, err
}

// CreateTx inserts a new password reset token within a transaction
func (r *PasswordResetRepository) CreateTx(ctx context.Context, tx *sql.Tx, userID, tokenHash string, expiresAt time.Time) (*PasswordResetToken, error) {
	token := &PasswordResetToken{
		ID:        uuid.New().String(),
		UserID:    userID,
		TokenHash: tokenHash,
		CreatedAt: time.Now().UTC(),
		ExpiresAt: expiresAt,
	}

	query := `
		INSERT INTO password_reset_tokens (id, user_id, token_hash, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)
	`
	_, err := tx.ExecContext(ctx, query,
		token.ID, token.UserID, token.TokenHash, token.CreatedAt, token.ExpiresAt,
	)
	if err != nil {
		return nil, err
	}

	return token, nil
}

// ClaimTokenTx claims a password reset token atomically within a transaction.
// Returns ErrResetTokenUsed if the token has already been used or is expired.
func (r *PasswordResetRepository) ClaimTokenTx(ctx context.Context, tx *sql.Tx, tokenID string) error {
	now := time.Now().UTC()
	query := `
		UPDATE password_reset_tokens
		SET used_at = ?
		WHERE id = ? AND used_at IS NULL AND expires_at > ?
	`
	result, err := tx.ExecContext(ctx, query, now, tokenID, now)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrResetTokenUsed
	}
	return nil
}

// MarkUsedTx sets the used_at timestamp for a token within a transaction
func (r *PasswordResetRepository) MarkUsedTx(ctx context.Context, tx *sql.Tx, tokenID string) error {
	query := `UPDATE password_reset_tokens SET used_at = ? WHERE id = ?`
	_, err := tx.ExecContext(ctx, query, time.Now().UTC(), tokenID)
	return err
}

// InvalidateForUserTx marks all unused tokens for a user as used within a transaction
func (r *PasswordResetRepository) InvalidateForUserTx(ctx context.Context, tx *sql.Tx, userID string) error {
	query := `
		UPDATE password_reset_tokens
		SET used_at = ?
		WHERE user_id = ? AND used_at IS NULL
	`
	_, err := tx.ExecContext(ctx, query, time.Now().UTC(), userID)
	return err
}

// CleanupExpired deletes tokens that expired more than 24 hours ago or were used more than 24 hours ago
func (r *PasswordResetRepository) CleanupExpired(ctx context.Context) (int64, error) {
	cutoff := time.Now().UTC().Add(-24 * time.Hour)
	query := `
		DELETE FROM password_reset_tokens
		WHERE expires_at < ? OR used_at < ?
	`
	result, err := r.db.ExecContext(ctx, query, cutoff, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// StartCleanupWorker starts a background goroutine that periodically cleans up expired password reset tokens
func (r *PasswordResetRepository) StartCleanupWorker(ctx context.Context, interval time.Duration) {
	intervalHours := int(interval.Hours())
	if intervalHours < 1 {
		intervalHours = 1
	}
	monitorConfig := appSentry.IntervalSchedule(intervalHours, gosentry.MonitorScheduleUnitHour)

	runCleanup := func() {
		checkInID := appSentry.CheckIn("crr-password-reset-cleanup", gosentry.CheckInStatusInProgress, nil, monitorConfig)
		deleted, err := r.CleanupExpired(ctx)
		if err != nil {
			slog.Error("password reset token cleanup failed", "error", err)
			_ = appSentry.CaptureError(err, "component", "password_reset_worker", "operation", "cleanup")
			appSentry.CheckIn("crr-password-reset-cleanup", gosentry.CheckInStatusError, checkInID, monitorConfig)
		} else {
			if deleted > 0 {
				slog.Info("password reset token cleanup deleted old tokens", "count", deleted)
			}
			appSentry.CheckIn("crr-password-reset-cleanup", gosentry.CheckInStatusOK, checkInID, monitorConfig)
		}
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		runCleanup()

		for {
			select {
			case <-ctx.Done():
				slog.Info("password reset token cleanup worker stopped")
				return
			case <-ticker.C:
				runCleanup()
			}
		}
	}()

	slog.Info("password reset token cleanup worker started", "interval", interval)
}
