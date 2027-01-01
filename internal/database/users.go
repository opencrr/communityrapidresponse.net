package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

var (
	ErrUserNotFound                 = errors.New("user not found")
	ErrUserAlreadyExists            = errors.New("user already exists")
	ErrEmailAlreadyExists           = errors.New("email already exists")
	ErrNormalizedEmailAlreadyExists = errors.New("an account with this email already exists")
	ErrMFAAlreadyEnabled            = errors.New("mfa already enabled")
)

// UserRepository handles user database operations
type UserRepository struct {
	db *DB
}

// NewUserRepository creates a new user repository
func NewUserRepository(db *DB) *UserRepository {
	return &UserRepository{db: db}
}

// Create creates a new user
func (r *UserRepository) Create(ctx context.Context, user *models.User) error {
	return r.insertUser(ctx, r.db, user)
}

// CreateWithGroupBanReattach creates the user and, in the same transaction,
// re-attaches group bans orphaned by a deleted account with the same email
// fingerprint. If re-attachment fails the user is not created.
func (r *UserRepository) CreateWithGroupBanReattach(ctx context.Context, user *models.User, emailFingerprint string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if err := r.insertUser(ctx, tx, user); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE group_blocked_users SET user_id = ?, email_fingerprint = NULL, orphaned_at = NULL
		 WHERE user_id IS NULL AND email_fingerprint = ?`,
		user.ID, emailFingerprint); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteOrphanedGroupBansOlderThan removes orphaned group bans whose account was
// deleted more than retention ago.
func (r *UserRepository) DeleteOrphanedGroupBansOlderThan(ctx context.Context, retention time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-retention)
	result, err := r.db.ExecContext(ctx,
		`DELETE FROM group_blocked_users WHERE user_id IS NULL AND orphaned_at IS NOT NULL AND orphaned_at < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// StartOrphanedGroupBanCleanupWorker periodically deletes expired orphaned group bans.
func (r *UserRepository) StartOrphanedGroupBanCleanupWorker(ctx context.Context, interval, retention time.Duration) {
	runCleanup := func() {
		deleted, err := r.DeleteOrphanedGroupBansOlderThan(ctx, retention)
		if err != nil {
			slog.Error("orphaned group ban cleanup failed", "error", err)
			_ = appSentry.CaptureError(err, "component", "group_ban_worker", "operation", "cleanup")
			return
		}
		if deleted > 0 {
			slog.Info("orphaned group ban cleanup deleted expired bans", "count", deleted)
		}
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		runCleanup()
		for {
			select {
			case <-ctx.Done():
				slog.Info("orphaned group ban cleanup worker stopped")
				return
			case <-ticker.C:
				runCleanup()
			}
		}
	}()

	slog.Info("orphaned group ban cleanup worker started", "interval", interval, "retention", retention)
}

type execContexter interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (r *UserRepository) insertUser(ctx context.Context, db execContexter, user *models.User) error {
	user.ID = uuid.New().String()
	user.CreatedAt = time.Now().UTC()
	user.MFASetupRequired = true // All new users must set up MFA

	query := `
		INSERT INTO users (id, username, email, password_hash, verification_tier,
		                   postcard_verified, vouch_verified, is_superuser,
		                   mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		                   email_verified, email_normalized,
		                   created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err := db.ExecContext(ctx, query,
		user.ID,
		user.Username,
		user.Email,
		user.PasswordHash,
		user.VerificationTier,
		user.PostcardVerified,
		user.VouchVerified,
		user.IsSuperuser,
		user.MFASecret,
		user.MFAEnabled,
		user.MFABackupCodes,
		user.MFASetupRequired,
		user.EmailVerified,
		user.EmailNormalized,
		user.CreatedAt,
	)

	if err != nil {
		// Check for duplicate key errors
		if isDuplicateKeyError(err) {
			if containsString(err.Error(), "username") {
				return ErrUserAlreadyExists
			}
			if containsString(err.Error(), "email_normalized") {
				return ErrNormalizedEmailAlreadyExists
			}
			if containsString(err.Error(), "email") {
				return ErrEmailAlreadyExists
			}
			return ErrUserAlreadyExists
		}
		return err
	}

	return nil
}

// GetByID retrieves a user by ID
func (r *UserRepository) GetByID(ctx context.Context, id string) (*models.User, error) {
	query := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users WHERE id = ?
	`

	user := &models.User{}
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.VerificationTier,
		&user.PostcardVerified,
		&user.VouchVerified,
		&user.IsSuperuser,
		&user.MFASecret,
		&user.MFAEnabled,
		&user.MFABackupCodes,
		&user.MFASetupRequired,
		&user.EmailVerified,
		&user.EmailNormalized,
		&user.IsBlocked,
		&user.BlockedAt,
		&user.BlockedBy,
		&user.BlockReason,
		&user.CreatedAt,
		&user.LastLogin,
		&user.DeletedAt,
		&user.FailedLoginAttempts,
		&user.LockedUntil,
		&user.FailedMFAAttempts,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// GetByEmail retrieves a user by email
func (r *UserRepository) GetByEmail(ctx context.Context, email string) (*models.User, error) {
	query := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users WHERE email = ?
	`

	user := &models.User{}
	err := r.db.QueryRowContext(ctx, query, email).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.VerificationTier,
		&user.PostcardVerified,
		&user.VouchVerified,
		&user.IsSuperuser,
		&user.MFASecret,
		&user.MFAEnabled,
		&user.MFABackupCodes,
		&user.MFASetupRequired,
		&user.EmailVerified,
		&user.EmailNormalized,
		&user.IsBlocked,
		&user.BlockedAt,
		&user.BlockedBy,
		&user.BlockReason,
		&user.CreatedAt,
		&user.LastLogin,
		&user.DeletedAt,
		&user.FailedLoginAttempts,
		&user.LockedUntil,
		&user.FailedMFAAttempts,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// GetByUsername retrieves a user by username
func (r *UserRepository) GetByUsername(ctx context.Context, username string) (*models.User, error) {
	query := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users WHERE username = ?
	`

	user := &models.User{}
	err := r.db.QueryRowContext(ctx, query, username).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.VerificationTier,
		&user.PostcardVerified,
		&user.VouchVerified,
		&user.IsSuperuser,
		&user.MFASecret,
		&user.MFAEnabled,
		&user.MFABackupCodes,
		&user.MFASetupRequired,
		&user.EmailVerified,
		&user.EmailNormalized,
		&user.IsBlocked,
		&user.BlockedAt,
		&user.BlockedBy,
		&user.BlockReason,
		&user.CreatedAt,
		&user.LastLogin,
		&user.DeletedAt,
		&user.FailedLoginAttempts,
		&user.LockedUntil,
		&user.FailedMFAAttempts,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// GetByEmailOrUsername retrieves a user by email or username
// Used for login where the user can enter either identifier
func (r *UserRepository) GetByEmailOrUsername(ctx context.Context, identifier string) (*models.User, error) {
	query := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users WHERE email = ? OR username = ?
	`

	user := &models.User{}
	err := r.db.QueryRowContext(ctx, query, identifier, identifier).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.VerificationTier,
		&user.PostcardVerified,
		&user.VouchVerified,
		&user.IsSuperuser,
		&user.MFASecret,
		&user.MFAEnabled,
		&user.MFABackupCodes,
		&user.MFASetupRequired,
		&user.EmailVerified,
		&user.EmailNormalized,
		&user.IsBlocked,
		&user.BlockedAt,
		&user.BlockedBy,
		&user.BlockReason,
		&user.CreatedAt,
		&user.LastLogin,
		&user.DeletedAt,
		&user.FailedLoginAttempts,
		&user.LockedUntil,
		&user.FailedMFAAttempts,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// UpdateLastLogin updates the user's last login timestamp
func (r *UserRepository) UpdateLastLogin(ctx context.Context, userID string) error {
	query := `UPDATE users SET last_login = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, time.Now().UTC(), userID)
	return err
}

// UpdateVerificationTier updates the user's verification tier
func (r *UserRepository) UpdateVerificationTier(ctx context.Context, userID string, tier models.VerificationTier) error {
	query := `UPDATE users SET verification_tier = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, tier, userID)
	return err
}

// SetPostcardVerified marks a user as postcard verified
func (r *UserRepository) SetPostcardVerified(ctx context.Context, userID string, verified bool) error {
	query := `UPDATE users SET postcard_verified = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, verified, userID)
	return err
}

// SetVouchVerified marks a user as vouch verified
func (r *UserRepository) SetVouchVerified(ctx context.Context, userID string, verified bool) error {
	query := `UPDATE users SET vouch_verified = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, verified, userID)
	return err
}

// Search searches for users by email or username with pagination
func (r *UserRepository) Search(ctx context.Context, query string, page, limit int) ([]models.User, int, error) {
	offset := (page - 1) * limit

	// Count total matching users
	countQuery := `
		SELECT COUNT(*) FROM users
		WHERE (? = '' OR email LIKE ? OR username LIKE ?)
	`
	searchPattern := "%" + query + "%"
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, query, searchPattern, searchPattern).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Get users with pagination
	selectQuery := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users
		WHERE (? = '' OR email LIKE ? OR username LIKE ?)
		ORDER BY created_at DESC
		LIMIT ? OFFSET ?
	`

	rows, err := r.db.QueryContext(ctx, selectQuery, query, searchPattern, searchPattern, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()

	users := make([]models.User, 0)
	for rows.Next() {
		var user models.User
		if err := rows.Scan(
			&user.ID,
			&user.Username,
			&user.Email,
			&user.PasswordHash,
			&user.VerificationTier,
			&user.PostcardVerified,
			&user.VouchVerified,
			&user.IsSuperuser,
			&user.MFASecret,
			&user.MFAEnabled,
			&user.MFABackupCodes,
			&user.MFASetupRequired,
			&user.EmailVerified,
			&user.EmailNormalized,
			&user.IsBlocked,
			&user.BlockedAt,
			&user.BlockedBy,
			&user.BlockReason,
			&user.CreatedAt,
			&user.LastLogin,
			&user.DeletedAt,
			&user.FailedLoginAttempts,
			&user.LockedUntil,
			&user.FailedMFAAttempts,
		); err != nil {
			return nil, 0, err
		}
		// Don't expose password hash
		user.PasswordHash = ""
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return users, total, nil
}

// Block marks a user as blocked
func (r *UserRepository) Block(ctx context.Context, userID, blockedBy, reason string) error {
	now := time.Now().UTC()
	query := `
		UPDATE users
		SET is_blocked = TRUE, blocked_at = ?, blocked_by = ?, block_reason = ?
		WHERE id = ?
	`
	_, err := r.db.ExecContext(ctx, query, now, blockedBy, reason, userID)
	return err
}

// Unblock removes a user from the blocklist
func (r *UserRepository) Unblock(ctx context.Context, userID string) error {
	query := `
		UPDATE users
		SET is_blocked = FALSE, blocked_at = NULL, blocked_by = NULL, block_reason = NULL
		WHERE id = ?
	`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// cancelInvitationsAndLinksOfSenderTx cancels every pending invitation the user
// sent, in every group, and deletes every invite link they created. The caller
// holds the user's row lock.
func cancelInvitationsAndLinksOfSenderTx(ctx context.Context, tx *sql.Tx, userID string) error {
	if _, err := tx.ExecContext(ctx,
		"UPDATE group_invitations SET status = ?, responded_at = ? WHERE invited_by = ? AND status = 'pending'",
		string(models.InvitationStatusCancelled), time.Now().UTC(), userID); err != nil {
		return fmt.Errorf("cancel user's invitations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM group_invite_links WHERE created_by = ?", userID); err != nil {
		return fmt.Errorf("revoke user's invite links: %w", err)
	}
	return nil
}

// Delete permanently deletes a user and all associated data
func (r *UserRepository) Delete(ctx context.Context, userID, emailFingerprint string) error {
	return r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := LockUsersTx(ctx, tx, userID); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrUserNotFound
			}
			return err
		}

		// Stop the user's invitations and links before any statement clears invited_by or created_by.
		if err := cancelInvitationsAndLinksOfSenderTx(ctx, tx, userID); err != nil {
			return err
		}

		// Audit rows survive the delete (user_id SET NULL); remove their IP/UA/identifying details first
		if err := scrubAuditEntriesForUser(ctx, tx, userID); err != nil {
			return err
		}
		if err := scrubGroupHistoryForUser(ctx, tx, userID); err != nil {
			return err
		}

		// Orphan the user's group bans so they survive deletion: key them by the email
		// fingerprint and drop the admin-written reason. The FK then sets user_id to NULL.
		if _, err := tx.ExecContext(ctx,
			`UPDATE group_blocked_users SET email_fingerprint = ?, reason = NULL, orphaned_at = ? WHERE user_id = ?`,
			emailFingerprint, time.Now().UTC(), userID); err != nil {
			return err
		}

		// The foreign key constraints with ON DELETE CASCADE will handle related records
		query := `DELETE FROM users WHERE id = ?`
		result, err := tx.ExecContext(ctx, query, userID)
		if err != nil {
			return err
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rowsAffected == 0 {
			return ErrUserNotFound
		}
		return nil
	})
}

// GetUserWithRegions retrieves a user with their associated regions
func (r *UserRepository) GetUserWithRegions(ctx context.Context, userID string) (*models.UserWithRegions, error) {
	user, err := r.GetByID(ctx, userID)
	if err != nil {
		return nil, err
	}

	result := &models.UserWithRegions{
		User: *user,
	}

	// Get user regions
	regionsQuery := `
		SELECT ur.region_id, gr.name, ur.is_admin
		FROM user_regions ur
		JOIN geographic_regions gr ON ur.region_id = gr.id
		WHERE ur.user_id = ?
	`
	rows, err := r.db.QueryContext(ctx, regionsQuery, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var region models.UserRegionInfo
		if err := rows.Scan(&region.RegionID, &region.RegionName, &region.IsAdmin); err != nil {
			return nil, err
		}
		result.Regions = append(result.Regions, region)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Get authorized boundaries
	boundariesQuery := `
		SELECT id, boundary_type, boundary_name, boundary_state, verified_at
		FROM admin_boundaries
		WHERE user_id = ?
	`
	boundaryRows, err := r.db.QueryContext(ctx, boundariesQuery, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = boundaryRows.Close() }()

	for boundaryRows.Next() {
		var boundary models.AdminBoundaryInfo
		if err := boundaryRows.Scan(
			&boundary.ID,
			&boundary.Type,
			&boundary.Name,
			&boundary.State,
			&boundary.VerifiedAt,
		); err != nil {
			return nil, err
		}
		result.AuthorizedBoundaries = append(result.AuthorizedBoundaries, boundary)
	}
	if err := boundaryRows.Err(); err != nil {
		return nil, err
	}

	return result, nil
}

// SetMFASecret sets the encrypted MFA secret for a user
// Only succeeds if MFA is not already enabled (safety check against race conditions)
func (r *UserRepository) SetMFASecret(ctx context.Context, userID string, encryptedSecret string) error {
	query := `UPDATE users SET mfa_secret = ? WHERE id = ? AND mfa_enabled = FALSE`
	result, err := r.db.ExecContext(ctx, query, encryptedSecret, userID)
	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return ErrMFAAlreadyEnabled
	}

	return nil
}

// EnableMFA enables MFA for a user and stores backup codes
// Only succeeds if MFA is not already enabled (safety check against race conditions)
func (r *UserRepository) EnableMFA(ctx context.Context, userID string, backupCodesJSON string) error {
	query := `UPDATE users SET mfa_enabled = TRUE, mfa_setup_required = FALSE, mfa_backup_codes = ? WHERE id = ? AND mfa_enabled = FALSE`
	result, err := r.db.ExecContext(ctx, query, backupCodesJSON, userID)
	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}

	if rowsAffected == 0 {
		return ErrMFAAlreadyEnabled
	}

	return nil
}

// UpdateBackupCodes updates the backup codes for a user
func (r *UserRepository) UpdateBackupCodes(ctx context.Context, userID string, backupCodesJSON string) error {
	query := `UPDATE users SET mfa_backup_codes = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, backupCodesJSON, userID)
	return err
}

// DisableMFA disables MFA for a user (for admin reset purposes)
func (r *UserRepository) DisableMFA(ctx context.Context, userID string) error {
	query := `UPDATE users SET mfa_enabled = FALSE, mfa_secret = NULL, mfa_backup_codes = NULL, mfa_setup_required = TRUE WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// GetByNormalizedEmail retrieves a user by their normalized email address
func (r *UserRepository) GetByNormalizedEmail(ctx context.Context, normalizedEmail string) (*models.User, error) {
	query := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users WHERE email_normalized = ?
	`

	user := &models.User{}
	err := r.db.QueryRowContext(ctx, query, normalizedEmail).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.VerificationTier,
		&user.PostcardVerified,
		&user.VouchVerified,
		&user.IsSuperuser,
		&user.MFASecret,
		&user.MFAEnabled,
		&user.MFABackupCodes,
		&user.MFASetupRequired,
		&user.EmailVerified,
		&user.EmailNormalized,
		&user.IsBlocked,
		&user.BlockedAt,
		&user.BlockedBy,
		&user.BlockReason,
		&user.CreatedAt,
		&user.LastLogin,
		&user.DeletedAt,
		&user.FailedLoginAttempts,
		&user.LockedUntil,
		&user.FailedMFAAttempts,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// SetEmailVerified marks a user's email as verified
func (r *UserRepository) SetEmailVerified(ctx context.Context, userID string, verified bool) error {
	query := `UPDATE users SET email_verified = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, verified, userID)
	return err
}

// UpdatePassword updates a user's password hash
func (r *UserRepository) UpdatePassword(ctx context.Context, userID, newPasswordHash string) error {
	query := `UPDATE users SET password_hash = ?, failed_mfa_attempts = 0, locked_until = NULL WHERE id = ?`
	result, err := r.db.ExecContext(ctx, query, newPasswordHash, userID)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return ErrUserNotFound
	}
	return nil
}

// Helper functions
func isDuplicateKeyError(err error) bool {
	return containsString(err.Error(), "Duplicate entry")
}

func containsString(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsStringHelper(s, substr))
}

func containsStringHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// --- Transactional methods for race condition prevention ---

// GetByIDForUpdate locks and retrieves a user by ID within a transaction
func (r *UserRepository) GetByIDForUpdate(ctx context.Context, tx *sql.Tx, id string) (*models.User, error) {
	query := `
		SELECT id, username, email, password_hash, verification_tier,
		       postcard_verified, vouch_verified, is_superuser,
		       mfa_secret, mfa_enabled, mfa_backup_codes, mfa_setup_required,
		       email_verified, email_normalized,
		       is_blocked, blocked_at, blocked_by, block_reason,
		       created_at, last_login, deleted_at,
		       failed_login_attempts, locked_until, failed_mfa_attempts
		FROM users WHERE id = ?
		FOR UPDATE
	`

	user := &models.User{}
	err := tx.QueryRowContext(ctx, query, id).Scan(
		&user.ID,
		&user.Username,
		&user.Email,
		&user.PasswordHash,
		&user.VerificationTier,
		&user.PostcardVerified,
		&user.VouchVerified,
		&user.IsSuperuser,
		&user.MFASecret,
		&user.MFAEnabled,
		&user.MFABackupCodes,
		&user.MFASetupRequired,
		&user.EmailVerified,
		&user.EmailNormalized,
		&user.IsBlocked,
		&user.BlockedAt,
		&user.BlockedBy,
		&user.BlockReason,
		&user.CreatedAt,
		&user.LastLogin,
		&user.DeletedAt,
		&user.FailedLoginAttempts,
		&user.LockedUntil,
		&user.FailedMFAAttempts,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return user, nil
}

// UpdateBackupCodesTx updates backup codes within a transaction
func (r *UserRepository) UpdateBackupCodesTx(ctx context.Context, tx *sql.Tx, userID string, backupCodesJSON string) error {
	query := `UPDATE users SET mfa_backup_codes = ? WHERE id = ?`
	_, err := tx.ExecContext(ctx, query, backupCodesJSON, userID)
	return err
}

// SetVouchVerifiedTx marks a user as vouch verified within a transaction
func (r *UserRepository) SetVouchVerifiedTx(ctx context.Context, tx *sql.Tx, userID string, verified bool) error {
	query := `UPDATE users SET vouch_verified = ? WHERE id = ?`
	_, err := tx.ExecContext(ctx, query, verified, userID)
	return err
}

// UpdateVerificationTierTx updates verification tier within a transaction
func (r *UserRepository) UpdateVerificationTierTx(ctx context.Context, tx *sql.Tx, userID string, tier models.VerificationTier) error {
	query := `UPDATE users SET verification_tier = ? WHERE id = ?`
	_, err := tx.ExecContext(ctx, query, tier, userID)
	return err
}

// SetPostcardVerifiedTx marks a user as postcard verified within a transaction
func (r *UserRepository) SetPostcardVerifiedTx(ctx context.Context, tx *sql.Tx, userID string, verified bool) error {
	query := `UPDATE users SET postcard_verified = ? WHERE id = ?`
	_, err := tx.ExecContext(ctx, query, verified, userID)
	return err
}

// softDeleteClearStmts lists the user-referencing columns removed on soft delete,
// mirroring ON DELETE CASCADE. Only platform-blocked users (users.is_blocked)
// are soft-deleted; the legacy block tables (blocked_users, school_blocked_users)
// and group_blocked_users are deliberately absent.
var softDeleteClearStmts = []string{
	"DELETE FROM user_regions WHERE user_id = ?",
	"DELETE FROM admin_boundaries WHERE user_id = ?",
	"DELETE FROM verification_requests WHERE user_id = ?",
	"DELETE FROM vouches WHERE voucher_user_id = ?",
	"DELETE FROM vouches WHERE vouched_user_id = ?",
	"DELETE FROM deletion_votes WHERE voter_id = ?",
	"DELETE FROM email_notifications WHERE user_id = ?",
	"DELETE FROM sub_region_membership_requests WHERE user_id = ?",
	"DELETE FROM sub_region_membership_requests WHERE initiated_by = ?",
	"DELETE FROM sub_region_membership_votes WHERE voter_id = ?",
	"DELETE FROM password_reset_tokens WHERE user_id = ?",
	"DELETE FROM user_schools WHERE user_id = ?",
	"DELETE FROM school_vouches WHERE voucher_user_id = ?",
	"DELETE FROM school_vouches WHERE vouched_user_id = ?",
	"DELETE FROM user_encryption_keys WHERE user_id = ?",
	"DELETE FROM encrypted_secret_keys WHERE user_id = ?",
	"DELETE FROM secret_update_votes WHERE voter_id = ?",
	"DELETE FROM proposal_wrapped_keys WHERE user_id = ?",
	"DELETE FROM group_members WHERE user_id = ?",
	"DELETE FROM group_invitations WHERE user_id = ?",
	"DELETE FROM group_trust_vouches WHERE voucher_user_id = ?",
	"DELETE FROM group_trust_vouches WHERE vouched_user_id = ?",
	"DELETE FROM password_check_attempts WHERE user_id = ?",
	// Group proposals. Account deletion locks users before it touches proposals,
	// the reverse of the proposal engine's order (groups, group_proposals, users).
	// SoftDelete runs in TransactionWithRetry, so until a later task brings
	// deletion into the lock order a rare deadlock retry is expected here.
	"DELETE FROM group_proposal_votes WHERE admin_user_id = ?",
}

// softDeleteNullStmts lists the user-referencing columns set to NULL on soft
// delete, mirroring ON DELETE SET NULL.
var softDeleteNullStmts = []string{
	"UPDATE geographic_regions SET created_by = NULL WHERE created_by = ?",
	"UPDATE signal_groups SET created_by = NULL WHERE created_by = ?",
	"UPDATE encrypted_secret_versions SET created_by = NULL WHERE created_by = ?",
	"UPDATE deletion_proposals SET proposed_by = NULL WHERE proposed_by = ?",
	"UPDATE audit_log SET user_id = NULL WHERE user_id = ?",
	"UPDATE `groups` SET created_by = NULL WHERE created_by = ?",
	"UPDATE group_invite_links SET created_by = NULL WHERE created_by = ?",
	"UPDATE group_invitations SET invited_by = NULL WHERE invited_by = ?",
	"UPDATE group_resources SET created_by = NULL WHERE created_by = ?",
	"UPDATE group_blocked_users SET blocked_by = NULL WHERE blocked_by = ?",
	"UPDATE connection_chat_proposals SET proposer_user_id = NULL WHERE proposer_user_id = ?",
	"UPDATE group_operator_requests SET requested_by = NULL WHERE requested_by = ?",
	"UPDATE group_operator_requests SET target_user_id = NULL WHERE target_user_id = ?",
	// Group proposals: see the lock-order note on softDeleteClearStmts. Cancelling
	// a deleted person's open proposals is a later task's.
	"UPDATE group_proposals SET proposed_by = NULL WHERE proposed_by = ?",
	"UPDATE group_proposals SET target_user_id = NULL WHERE target_user_id = ?",
	"UPDATE group_proposals SET subject_user_id = NULL WHERE subject_user_id = ?",
}

// SoftDelete scrubs PII from a user while preserving only what block enforcement
// needs. In a single transaction it replaces the username and email, stores the
// keyed email fingerprint in email_normalized, removes the user's rows from every
// table that would cascade on a hard delete (except the block tables), nulls
// SET NULL references, and resets the remaining non-block columns on the users row.
func (r *UserRepository) SoftDelete(ctx context.Context, userID, scrubUUID, emailFingerprint string) error {
	return r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := LockUsersTx(ctx, tx, userID); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrUserNotFound
			}
			return err
		}

		// Stop the user's invitations and links before any statement clears invited_by or created_by.
		if err := cancelInvitationsAndLinksOfSenderTx(ctx, tx, userID); err != nil {
			return err
		}

		if err := scrubAuditEntriesForUser(ctx, tx, userID); err != nil {
			return err
		}
		if err := scrubGroupHistoryForUser(ctx, tx, userID); err != nil {
			return err
		}

		query := `
		UPDATE users
		SET username = ?,
		    email = ?,
		    email_normalized = ?,
		    email_verified = FALSE,
		    password_hash = '',
		    verification_tier = 0,
		    postcard_verified = FALSE,
		    vouch_verified = FALSE,
		    is_superuser = FALSE,
		    mfa_secret = NULL,
		    mfa_backup_codes = NULL,
		    mfa_enabled = FALSE,
		    mfa_setup_required = TRUE,
		    last_login = NULL,
		    failed_login_attempts = 0,
		    failed_mfa_attempts = 0,
		    locked_until = NULL,
		    token_invalidated_at = NULL,
		    deleted_at = NOW()
		WHERE id = ?
	`
		scrubUsername := "deleted-" + scrubUUID
		scrubEmail := "deleted-" + scrubUUID + "@deleted.invalid"
		result, err := tx.ExecContext(ctx, query, scrubUsername, scrubEmail, emailFingerprint, userID)
		if err != nil {
			return err
		}
		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rowsAffected == 0 {
			return ErrUserNotFound
		}

		for _, stmt := range softDeleteClearStmts {
			if _, err := tx.ExecContext(ctx, stmt, userID); err != nil {
				return fmt.Errorf("clearing user rows (%s): %w", stmt, err)
			}
		}
		for _, stmt := range softDeleteNullStmts {
			if _, err := tx.ExecContext(ctx, stmt, userID); err != nil {
				return fmt.Errorf("nulling user references (%s): %w", stmt, err)
			}
		}
		return nil
	})
}

// ExistsByNormalizedEmail reports whether any user row (including soft-deleted
// ones) has the given value in email_normalized.
func (r *UserRepository) ExistsByNormalizedEmail(ctx context.Context, normalizedEmail string) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE email_normalized = ?)`, normalizedEmail).Scan(&exists)
	return exists, err
}

// IsPlatformBlocked reports whether the user is blocked platform-wide
// (users.is_blocked = TRUE, set by a superuser). Only platform-blocked users
// take the soft-delete path on account deletion; group bans do not.
func (r *UserRepository) IsPlatformBlocked(ctx context.Context, userID string) (bool, error) {
	var isBlocked bool
	err := r.db.QueryRowContext(ctx, `SELECT is_blocked FROM users WHERE id = ?`, userID).Scan(&isBlocked)
	if err != nil {
		return false, err
	}
	return isBlocked, nil
}

// SoleAdminRegion represents a region where a user is the sole admin
type SoleAdminRegion struct {
	ID   string
	Name string
}

// GetSoleAdminRegions finds regions where the given user is the only admin
func (r *UserRepository) GetSoleAdminRegions(ctx context.Context, userID string) ([]SoleAdminRegion, error) {
	query := `
		SELECT gr.id, gr.name
		FROM user_regions ur
		JOIN geographic_regions gr ON ur.region_id = gr.id
		WHERE ur.user_id = ? AND ur.is_admin = TRUE
		AND NOT EXISTS (
			SELECT 1 FROM user_regions ur2
			WHERE ur2.region_id = ur.region_id
			AND ur2.is_admin = TRUE
			AND ur2.user_id != ?
		)
	`
	rows, err := r.db.QueryContext(ctx, query, userID, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var regions []SoleAdminRegion
	for rows.Next() {
		var region SoleAdminRegion
		if err := rows.Scan(&region.ID, &region.Name); err != nil {
			return nil, err
		}
		regions = append(regions, region)
	}
	return regions, rows.Err()
}

// SoleVerifiedSchool represents a school where a user is the sole verified member
type SoleVerifiedSchool struct {
	ID   string
	Name string
}

// GetSoleVerifiedSchools finds schools where the given user is the only verified member
func (r *UserRepository) GetSoleVerifiedSchools(ctx context.Context, userID string) ([]SoleVerifiedSchool, error) {
	query := `
		SELECT s.id, s.name
		FROM user_schools us
		JOIN schools s ON us.school_id = s.id
		WHERE us.user_id = ? AND us.verification_status = 'verified'
		AND NOT EXISTS (
			SELECT 1 FROM user_schools us2
			WHERE us2.school_id = us.school_id
			AND us2.verification_status = 'verified'
			AND us2.user_id != ?
		)
	`
	rows, err := r.db.QueryContext(ctx, query, userID, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var schools []SoleVerifiedSchool
	for rows.Next() {
		var school SoleVerifiedSchool
		if err := rows.Scan(&school.ID, &school.Name); err != nil {
			return nil, err
		}
		schools = append(schools, school)
	}
	return schools, rows.Err()
}

// IncrementFailedLoginAttempts atomically increments the failed login counter and returns the new count
func (r *UserRepository) IncrementFailedLoginAttempts(ctx context.Context, userID string) (int, error) {
	var count int
	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET failed_login_attempts = failed_login_attempts + 1 WHERE id = ?`, userID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT failed_login_attempts FROM users WHERE id = ?`, userID).Scan(&count)
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// LockAccount sets the locked_until timestamp for an account
func (r *UserRepository) LockAccount(ctx context.Context, userID string, lockedUntil time.Time) error {
	query := `UPDATE users SET locked_until = ? WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, lockedUntil.UTC(), userID)
	return err
}

// ResetFailedLoginAttempts clears the failed login counter and lock
func (r *UserRepository) ResetFailedLoginAttempts(ctx context.Context, userID string) error {
	query := `UPDATE users SET failed_login_attempts = 0, locked_until = NULL WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// IncrementFailedMFAAttempts atomically increments the failed MFA counter and returns the new count
func (r *UserRepository) IncrementFailedMFAAttempts(ctx context.Context, userID string) (int, error) {
	var count int
	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET failed_mfa_attempts = failed_mfa_attempts + 1 WHERE id = ?`, userID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT failed_mfa_attempts FROM users WHERE id = ?`, userID).Scan(&count)
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

// ResetFailedMFAAttempts clears the failed MFA attempt counter
func (r *UserRepository) ResetFailedMFAAttempts(ctx context.Context, userID string) error {
	query := `UPDATE users SET failed_mfa_attempts = 0 WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// SetMFALockout atomically sets locked_until and resets failed_mfa_attempts
func (r *UserRepository) SetMFALockout(ctx context.Context, userID string, lockedUntil time.Time) error {
	query := `UPDATE users SET locked_until = ?, failed_mfa_attempts = 0 WHERE id = ?`
	result, err := r.db.ExecContext(ctx, query, lockedUntil.UTC(), userID)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return ErrUserNotFound
	}
	return nil
}

// ClearMFALockout clears both locked_until and failed_mfa_attempts
func (r *UserRepository) ClearMFALockout(ctx context.Context, userID string) error {
	query := `UPDATE users SET locked_until = NULL, failed_mfa_attempts = 0 WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// GetUserStatus returns the minimal fields needed for token validation.
// This is a lightweight query used by the middleware status cache.
func (r *UserRepository) GetUserStatus(ctx context.Context, userID string) (*models.UserStatus, error) {
	query := `SELECT token_invalidated_at, is_blocked, deleted_at FROM users WHERE id = ?`

	status := &models.UserStatus{}
	err := r.db.QueryRowContext(ctx, query, userID).Scan(
		&status.TokenInvalidatedAt,
		&status.IsBlocked,
		&status.DeletedAt,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}

	return status, nil
}

// InvalidateTokens sets the token_invalidated_at timestamp so existing tokens
// issued before this time will be rejected by the auth middleware.
func (r *UserRepository) InvalidateTokens(ctx context.Context, userID string) error {
	query := `UPDATE users SET token_invalidated_at = NOW() WHERE id = ?`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// UpdatePasswordTx updates a user's password hash within a transaction
func (r *UserRepository) UpdatePasswordTx(ctx context.Context, tx *sql.Tx, userID, newPasswordHash string) error {
	query := `UPDATE users SET password_hash = ?, failed_mfa_attempts = 0, locked_until = NULL WHERE id = ?`
	result, err := tx.ExecContext(ctx, query, newPasswordHash, userID)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return ErrUserNotFound
	}
	return nil
}

// LockedUserAuth is the state of a user row read under a write lock.
type LockedUserAuth struct {
	PasswordHash       string
	TokenInvalidatedAt *time.Time
}

// LockForUpdateTx locks a user row and returns the fields needed to authorize a credential-bound
// write: the current password hash and the token invalidation time.
func (r *UserRepository) LockForUpdateTx(ctx context.Context, tx *sql.Tx, userID string) (*LockedUserAuth, error) {
	query := `SELECT password_hash, token_invalidated_at FROM users WHERE id = ? AND deleted_at IS NULL FOR UPDATE`
	locked := &LockedUserAuth{}
	err := tx.QueryRowContext(ctx, query, userID).Scan(&locked.PasswordHash, &locked.TokenInvalidatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return locked, nil
}

// InvalidateTokensTx sets the token_invalidated_at timestamp within a transaction
func (r *UserRepository) InvalidateTokensTx(ctx context.Context, tx *sql.Tx, userID string) error {
	query := `UPDATE users SET token_invalidated_at = NOW() WHERE id = ?`
	_, err := tx.ExecContext(ctx, query, userID)
	return err
}

// GetVerifiedUsersInRegion returns users who are postcard OR vouch verified in a specific region.
// Results are paginated for memory efficiency when dealing with large regions.
func (r *UserRepository) GetVerifiedUsersInRegion(ctx context.Context, regionID string, offset, limit int) ([]*models.User, error) {
	query := `
		SELECT u.id, u.username, u.email, u.verification_tier,
		       u.postcard_verified, u.vouch_verified, u.is_superuser,
		       u.email_verified, u.is_blocked, u.created_at
		FROM users u
		JOIN user_regions ur ON u.id = ur.user_id
		WHERE ur.region_id = ?
		  AND (u.postcard_verified = TRUE OR u.vouch_verified = TRUE)
		  AND u.is_blocked = FALSE
		ORDER BY u.created_at ASC
		LIMIT ? OFFSET ?
	`

	rows, err := r.db.QueryContext(ctx, query, regionID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var users []*models.User
	for rows.Next() {
		user := &models.User{}
		if err := rows.Scan(
			&user.ID,
			&user.Username,
			&user.Email,
			&user.VerificationTier,
			&user.PostcardVerified,
			&user.VouchVerified,
			&user.IsSuperuser,
			&user.EmailVerified,
			&user.IsBlocked,
			&user.CreatedAt,
		); err != nil {
			return nil, err
		}
		users = append(users, user)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return users, nil
}
