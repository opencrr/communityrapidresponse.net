package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	gosentry "github.com/getsentry/sentry-go"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

var (
	ErrEncryptedSecretNotFound = errors.New("encrypted secret not found")
	// ErrNoPendingRekey means no flagged row matched a re-key submission.
	ErrNoPendingRekey = errors.New("no pending rekey found")
	// ErrRecipientKeysChanged means a submitted wrap was made for a public key that is no longer
	// the recipient's stored key (or the recipient has no key).
	ErrRecipientKeysChanged = errors.New("recipient public keys changed")
)

// EncryptedSecretRepository handles encrypted secret database operations
type EncryptedSecretRepository struct {
	db *DB
}

// NewEncryptedSecretRepository creates a new encrypted secret repository
func NewEncryptedSecretRepository(db *DB) *EncryptedSecretRepository {
	return &EncryptedSecretRepository{db: db}
}

// Create creates an encrypted secret with wrapped keys in a transaction
func (r *EncryptedSecretRepository) Create(ctx context.Context, secret *models.EncryptedSecret, wrappedKeys []models.WrappedKeyEntry) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		return r.CreateTx(ctx, tx, secret, wrappedKeys)
	})
}

// CreateTx creates an encrypted secret with wrapped keys within an existing transaction.
// The secret starts with one version, 1, in state current; each wrapped key takes a new wrap revision.
func (r *EncryptedSecretRepository) CreateTx(ctx context.Context, tx *sql.Tx, secret *models.EncryptedSecret, wrappedKeys []models.WrappedKeyEntry) error {
	secret.ID = uuid.New().String()
	secret.UpdatedAt = time.Now().UTC()
	secret.Version = 1

	// #nosec G101 -- variable name matches "secret" pattern, not a credential
	secretQuery := `
		INSERT INTO encrypted_secrets
		(id, secret_type, signal_group_id, meshtastic_channel_id, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`
	_, err := tx.ExecContext(ctx, secretQuery,
		secret.ID, secret.SecretType, secret.SignalGroupID, secret.MeshtasticChannelID,
		secret.UpdatedBy, secret.UpdatedAt,
	)
	if err != nil {
		return err
	}

	versionQuery := `
		INSERT INTO encrypted_secret_versions
		(secret_id, version, state, encrypted_payload, encryption_iv, created_by, created_at)
		VALUES (?, ?, 'current', ?, ?, ?, ?)
	`
	_, err = tx.ExecContext(ctx, versionQuery,
		secret.ID, secret.Version, secret.EncryptedPayload, secret.EncryptionIV, secret.UpdatedBy, secret.UpdatedAt,
	)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	for _, wk := range wrappedKeys {
		if err := insertWrappedKeyTx(ctx, tx, secret.ID, secret.Version, wk, now); err != nil {
			return err
		}
	}

	return nil
}

// insertWrappedKeyTx inserts one wrapped key into a version, taking a new wrap revision.
func insertWrappedKeyTx(ctx context.Context, tx *sql.Tx, secretID string, version uint32, wk models.WrappedKeyEntry, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO encrypted_secret_keys (secret_id, version, user_id, wrapped_dek, wrap_revision, created_at)
		VALUES (?, ?, ?, ?, NEXTVAL(wrap_revision_seq), ?)
	`, secretID, version, wk.UserID, wk.WrappedDEK, now)
	return err
}

// lockCurrentVersionTx returns the current version of a secret, locking the version row.
func lockCurrentVersionTx(ctx context.Context, tx *sql.Tx, secretID string) (uint32, error) {
	var version uint32
	err := tx.QueryRowContext(ctx, `
		SELECT version FROM encrypted_secret_versions
		WHERE secret_id = ? AND state = 'current'
		FOR UPDATE
	`, secretID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrEncryptedSecretNotFound
	}
	return version, err
}

// selectWithCurrentPayload reads a secret with the payload of its current version.
const selectWithCurrentPayload = `
	SELECT es.id, es.secret_type, es.signal_group_id, es.meshtastic_channel_id,
		v.encrypted_payload, v.encryption_iv, v.version, es.updated_by, es.updated_at
	FROM encrypted_secrets es
	INNER JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current'
`

func (r *EncryptedSecretRepository) getSecret(ctx context.Context, where string, arg string) (*models.EncryptedSecret, error) {
	secret := &models.EncryptedSecret{}
	var updatedBy sql.NullString // NULL once the updating user's account is deleted
	err := r.db.QueryRowContext(ctx, selectWithCurrentPayload+where, arg).Scan(
		&secret.ID, &secret.SecretType, &secret.SignalGroupID, &secret.MeshtasticChannelID,
		&secret.EncryptedPayload, &secret.EncryptionIV, &secret.Version, &updatedBy, &secret.UpdatedAt,
	)
	secret.UpdatedBy = updatedBy.String
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEncryptedSecretNotFound
	}
	if err != nil {
		return nil, err
	}
	return secret, nil
}

// GetByID retrieves an encrypted secret by its ID
func (r *EncryptedSecretRepository) GetByID(ctx context.Context, id string) (*models.EncryptedSecret, error) {
	return r.getSecret(ctx, ` WHERE es.id = ?`, id)
}

// GetBySignalGroupID retrieves the encrypted secret for a signal group
func (r *EncryptedSecretRepository) GetBySignalGroupID(ctx context.Context, groupID string) (*models.EncryptedSecret, error) {
	return r.getSecret(ctx, ` WHERE es.signal_group_id = ?`, groupID)
}

// GetByMeshtasticChannelID retrieves the encrypted secret for a meshtastic channel
func (r *EncryptedSecretRepository) GetByMeshtasticChannelID(ctx context.Context, channelID string) (*models.EncryptedSecret, error) {
	return r.getSecret(ctx, ` WHERE es.meshtastic_channel_id = ?`, channelID)
}

// GetWrappedDEK retrieves a user's wrapped DEK for the current version of a specific secret
func (r *EncryptedSecretRepository) GetWrappedDEK(ctx context.Context, secretID, userID string) (string, error) {
	query := `
		SELECT esk.wrapped_dek FROM encrypted_secret_keys esk
		INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
		WHERE esk.secret_id = ? AND esk.user_id = ?
	`
	var wrappedDEK string
	err := r.db.QueryRowContext(ctx, query, secretID, userID).Scan(&wrappedDEK)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrEncryptedSecretNotFound
	}
	return wrappedDEK, err
}

// GetWrappedDEKStatus returns the wrapped DEK, rekey_needed flag and wrap revision for a secret-user pair
// in the given version of the secret (callers pass the version of the secret they just read).
// Returns ErrEncryptedSecretNotFound if the row does not exist.
func (r *EncryptedSecretRepository) GetWrappedDEKStatus(ctx context.Context, secretID string, version uint32, userID string) (wrappedDEK string, rekeyNeeded bool, wrapRevision uint64, err error) {
	query := `SELECT wrapped_dek, rekey_needed, wrap_revision FROM encrypted_secret_keys WHERE secret_id = ? AND version = ? AND user_id = ?`
	err = r.db.QueryRowContext(ctx, query, secretID, version, userID).Scan(&wrappedDEK, &rekeyNeeded, &wrapRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, 0, ErrEncryptedSecretNotFound
	}
	return wrappedDEK, rekeyNeeded, wrapRevision, err
}

// CountPendingForUser counts the user's wrapped-key rows that cannot be used yet: placeholders
// (empty wrapped_dek) and rows flagged for re-keying, across every kind of encrypted secret.
// These are exactly the rows for which secret reads return key_pending.
func (r *EncryptedSecretRepository) CountPendingForUser(ctx context.Context, userID string) (int, error) {
	query := `
		SELECT COUNT(*) FROM encrypted_secret_keys esk
		INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
		WHERE esk.user_id = ? AND (esk.wrapped_dek = '' OR esk.rekey_needed = TRUE)
	`
	var count int
	err := r.db.QueryRowContext(ctx, query, userID).Scan(&count)
	return count, err
}

// UpdatePayloadAndKeys atomically updates the encrypted payload of the current version and all of its wrapped keys
func (r *EncryptedSecretRepository) UpdatePayloadAndKeys(ctx context.Context, secretID, payload, iv, updatedBy string, wrappedKeys []models.WrappedKeyEntry) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		// This row lock serialises writers of one secret.
		updateQuery := `
			UPDATE encrypted_secrets
			SET updated_by = ?, updated_at = ?
			WHERE id = ?
		`
		_, err := tx.ExecContext(ctx, updateQuery, updatedBy, time.Now().UTC(), secretID)
		if err != nil {
			return err
		}

		version, err := lockCurrentVersionTx(ctx, tx, secretID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE encrypted_secret_versions
			SET encrypted_payload = ?, encryption_iv = ?
			WHERE secret_id = ? AND version = ?
		`, payload, iv, secretID, version)
		if err != nil {
			return err
		}

		// Delete existing keys of this version and re-insert
		_, err = tx.ExecContext(ctx, `DELETE FROM encrypted_secret_keys WHERE secret_id = ? AND version = ?`, secretID, version)
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		for _, wk := range wrappedKeys {
			if err := insertWrappedKeyTx(ctx, tx, secretID, version, wk, now); err != nil {
				return err
			}
		}

		return nil
	})
}

// FlagRekeyForUser sets rekey_needed=true on all keys for a user, in every version, with a new wrap revision
func (r *EncryptedSecretRepository) FlagRekeyForUser(ctx context.Context, userID string) error {
	query := `UPDATE encrypted_secret_keys SET rekey_needed = TRUE, wrap_revision = NEXTVAL(wrap_revision_seq) WHERE user_id = ?`
	_, err := r.db.ExecContext(ctx, query, userID)
	return err
}

// FlagRekeyForUserTx sets rekey_needed=true on all keys for a user within a transaction.
func (r *EncryptedSecretRepository) FlagRekeyForUserTx(ctx context.Context, tx *sql.Tx, userID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE encrypted_secret_keys SET rekey_needed = TRUE, wrap_revision = NEXTVAL(wrap_revision_seq) WHERE user_id = ?`, userID)
	return err
}

// FlagRekeyForCaller sets rekey_needed=TRUE on a specific secret for the caller only.
// Returns ErrEncryptedSecretNotFound if the caller has no key for this secret.
// This is idempotent.
func (r *EncryptedSecretRepository) FlagRekeyForCaller(ctx context.Context, secretID, userID string) error {
	// Check existence first, since MySQL DSN defaults to clientFoundRows=false,
	// where a second UPDATE of an already-true row reports 0 affected rows.
	checkQuery := `
		SELECT 1 FROM encrypted_secret_keys esk
		INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
		WHERE esk.secret_id = ? AND esk.user_id = ?
	`
	var exists int
	if err := r.db.QueryRowContext(ctx, checkQuery, secretID, userID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return ErrEncryptedSecretNotFound
		}
		return err
	}

	query := `
		UPDATE encrypted_secret_keys esk
		INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
		SET esk.rekey_needed = TRUE, esk.wrap_revision = NEXTVAL(wrap_revision_seq)
		WHERE esk.secret_id = ? AND esk.user_id = ?
	`
	_, err := r.db.ExecContext(ctx, query, secretID, userID)
	return err
}

// GetPendingRekeys returns secrets where another user needs re-keying and the calling user has a valid key.
// Also returns the calling user's wrapped DEK so they can unwrap and re-wrap for the target.
// Covers both signal-group and meshtastic-channel scoped secrets.
// Excludes superusers from the target set.
func (r *EncryptedSecretRepository) GetPendingRekeys(ctx context.Context, memberUserID string) ([]PendingRekey, error) {
	// #nosec G202 -- eligibility fragments are constant SQL; all values are bound with ?
	query := `
		SELECT DISTINCT esk_need.secret_id, esk_need.user_id AS target_user_id,
			uek.public_key AS target_public_key,
			esk_have.wrapped_dek AS caller_wrapped_dek,
			sg.id AS group_id,
			sg.group_name,
			sg.connection_id
		FROM encrypted_secret_keys esk_need
		INNER JOIN encrypted_secret_keys esk_have ON esk_need.secret_id = esk_have.secret_id
		INNER JOIN user_encryption_keys uek ON esk_need.user_id = uek.user_id
		INNER JOIN users u ON esk_need.user_id = u.id
		INNER JOIN encrypted_secrets es ON esk_need.secret_id = es.id
		INNER JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current'
		LEFT JOIN signal_groups sg ON es.signal_group_id = sg.id
		WHERE esk_need.version = v.version
		AND esk_have.version = v.version
		AND esk_need.rekey_needed = TRUE
		AND esk_have.user_id = ?
		AND esk_have.rekey_needed = FALSE
		AND esk_have.wrapped_dek <> ''
		AND u.is_superuser = FALSE
		AND ` + SecretRecipientSQL("esk_need.secret_id", "esk_have.user_id") + `
		AND ` + SecretRecipientSQL("esk_need.secret_id", "esk_need.user_id") + `
	`

	rows, err := r.db.QueryContext(ctx, query, memberUserID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var results []PendingRekey
	for rows.Next() {
		var pr PendingRekey
		if err := rows.Scan(&pr.SecretID, &pr.TargetUserID, &pr.TargetPublicKey, &pr.CallerWrappedDEK,
			&pr.GroupID, &pr.GroupName, &pr.ConnectionID); err != nil {
			return nil, err
		}
		results = append(results, pr)
	}
	return results, rows.Err()
}

// SubmitRekey updates a single wrapped key for a target user, submitted by callerUserID.
// Only updates rows where rekey_needed is TRUE to prevent replay/overwrite attacks.
// Excludes superusers to prevent wrapped secrets delivery to superusers.
func (r *EncryptedSecretRepository) SubmitRekey(ctx context.Context, secretID, callerUserID, targetUserID, wrappedDEK string) error {
	return submitRekey(ctx, r.db, secretID, callerUserID, targetUserID, wrappedDEK)
}

// SubmitRekeyTx is SubmitRekey inside a transaction. It returns ErrNoPendingRekey when no row matched.
func (r *EncryptedSecretRepository) SubmitRekeyTx(ctx context.Context, tx *sql.Tx, secretID, callerUserID, targetUserID, wrappedDEK string) error {
	return submitRekey(ctx, tx, secretID, callerUserID, targetUserID, wrappedDEK)
}

func submitRekey(ctx context.Context, exec execContexter, secretID, callerUserID, targetUserID, wrappedDEK string) error {
	// Both the caller and the target must be recipients of the secret, whatever its tier, and the
	// caller's own row must be usable in the current version.
	// #nosec G202 -- eligibility fragments are constant SQL; all values are bound with ?
	query := `
		UPDATE encrypted_secret_keys
		SET wrapped_dek = ?, rekey_needed = FALSE, wrap_revision = NEXTVAL(wrap_revision_seq), created_at = ?
		WHERE secret_id = ? AND user_id = ? AND rekey_needed = TRUE
		AND version = (
			SELECT v.version FROM encrypted_secret_versions v
			WHERE v.secret_id = encrypted_secret_keys.secret_id AND v.state = 'current'
		)
		AND NOT EXISTS (SELECT 1 FROM users WHERE id = ? AND is_superuser = TRUE)
		AND EXISTS (
			SELECT 1 FROM encrypted_secret_keys caller_key
			WHERE caller_key.secret_id = encrypted_secret_keys.secret_id
			AND caller_key.version = encrypted_secret_keys.version
			AND caller_key.user_id = ?
			AND caller_key.wrapped_dek <> '' AND caller_key.rekey_needed = FALSE
			AND ` + SecretRecipientSQL("encrypted_secret_keys.secret_id", "caller_key.user_id") + `
		)
		AND ` + SecretRecipientSQL("encrypted_secret_keys.secret_id", "encrypted_secret_keys.user_id") + `
	`
	args := []any{wrappedDEK, time.Now().UTC(), secretID, targetUserID, targetUserID, callerUserID}
	result, err := exec.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return fmt.Errorf("%w: secret %s user %s", ErrNoPendingRekey, secretID, targetUserID)
	}
	return nil
}

// LockPlaceholderRecipientsTx locks, in docs/LOCKING.md order, the rows that
// InsertMembershipPlaceholders reads for each person: their users row (LockUsersTx) and, when
// they have one, their user_encryption_keys row in share mode. A transaction that changes a
// person's group_members row and then inserts their placeholders calls it before that write.
// A first key upload holds the person's users and key rows while it reads their memberships for
// its own placeholders, so a transaction that locked the key row only after writing the
// membership would deadlock with it. It returns ErrLockTargetMissing when a users row is gone.
func (r *EncryptedSecretRepository) LockPlaceholderRecipientsTx(ctx context.Context, tx *sql.Tx, userIDs ...string) error {
	if err := LockUsersTx(ctx, tx, userIDs...); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(userIDs))
	sorted := make([]string, 0, len(userIDs))
	for _, id := range userIDs {
		if _, dup := seen[id]; id == "" || dup {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	for _, id := range sorted {
		var one int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM user_encryption_keys WHERE user_id = ? LOCK IN SHARE MODE", id).Scan(&one)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("lock key row of %s: %w", id, err)
		}
	}
	return nil
}

// InsertMembershipPlaceholders inserts placeholder encrypted_secret_keys rows for a user
// granted access in a group. It covers all encrypted secrets of signal groups owned by the
// group for which the user is a recipient (SecretRecipientSQL).
// Only inserts if the user has a user_encryption_keys row; otherwise rotation would wedge.
// That check is a locking read. A caller that writes the user's group_members row in the same
// transaction calls LockPlaceholderRecipientsTx before that write, so the key row is locked
// before the membership (docs/LOCKING.md); here the read then finds its own lock. A caller that
// holds no lock on the user's users row yet (postcard verification) also calls it first: the
// INSERT … SELECT below reads that row, and RotateKeys holds it while waiting for the key row.
// Uses INSERT IGNORE semantics to handle duplicates idempotently.
func (r *EncryptedSecretRepository) InsertMembershipPlaceholders(ctx context.Context, tx *sql.Tx, userID, groupID string) error {
	// Check if user has encryption keys
	var hasKeys int
	if err := tx.QueryRowContext(ctx, "SELECT 1 FROM user_encryption_keys WHERE user_id = ? LOCK IN SHARE MODE", userID).Scan(&hasKeys); err != nil {
		if err == sql.ErrNoRows {
			return nil // User has no encryption keys, skip
		}
		return fmt.Errorf("check user encryption keys: %w", err)
	}

	// The recipient condition excludes blocked, deleted and superuser accounts inside the
	// same statement, so a user changed between discovery and the INSERT SELECT is excluded.
	recipient := SecretRecipientSQL("es.id", "pu.id")
	// #nosec G202 -- recipient is a constant SQL fragment from SecretRecipientSQL; all values are bound with ?
	query := `
		INSERT IGNORE INTO encrypted_secret_keys (secret_id, version, user_id, wrapped_dek, rekey_needed, created_at, wrap_revision)
		SELECT es.id, v.version, pu.id, '', TRUE, NOW(), NEXTVAL(wrap_revision_seq)
		FROM users pu
		CROSS JOIN encrypted_secrets es
		INNER JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current'
		INNER JOIN signal_groups sg ON es.signal_group_id = sg.id
		WHERE pu.id = ? AND sg.owner_group_id = ? AND ` + recipient

	if _, execErr := tx.ExecContext(ctx, query, userID, groupID); execErr != nil {
		return fmt.Errorf("insert membership placeholders: %w", execErr)
	}

	return nil
}

// PendingRekey represents a pending re-key operation
type PendingRekey struct {
	SecretID         string  `json:"secret_id"`
	TargetUserID     string  `json:"target_user_id"`
	TargetPublicKey  string  `json:"target_public_key"`
	CallerWrappedDEK string  `json:"caller_wrapped_dek"`
	GroupID          *string `json:"group_id,omitempty"`
	GroupName        *string `json:"group_name,omitempty"`
	ConnectionID     *string `json:"connection_id,omitempty"`
}

// PendingGroupRotation represents a pending group/connection DEK rotation where a member was removed.
// Unlike PendingRekey (user key-pair rotation), this requires generating a fresh DEK and
// re-encrypting the payload for all surviving recipients.
type PendingGroupRotation struct {
	SecretID         string                  `json:"secret_id"`
	EncryptedPayload string                  `json:"encrypted_payload"`
	EncryptionIV     string                  `json:"encryption_iv"`
	CallerWrappedDEK string                  `json:"caller_wrapped_dek"`
	GroupID          *string                 `json:"group_id,omitempty"`
	GroupName        *string                 `json:"group_name,omitempty"`
	ConnectionID     *string                 `json:"connection_id,omitempty"`
	Recipients       []models.PublicKeyEntry `json:"recipients"`
}

// GetUsersWithSharedSecrets returns distinct user IDs who share at least one secret with the given user
func (r *EncryptedSecretRepository) GetUsersWithSharedSecrets(ctx context.Context, userID string) ([]string, error) {
	query := `
		SELECT DISTINCT esk2.user_id
		FROM encrypted_secret_keys esk1
		INNER JOIN encrypted_secret_versions v ON v.secret_id = esk1.secret_id AND v.version = esk1.version AND v.state = 'current'
		INNER JOIN encrypted_secret_keys esk2 ON esk1.secret_id = esk2.secret_id AND esk2.version = v.version
		WHERE esk1.user_id = ? AND esk2.user_id != ?
	`

	rows, err := r.db.QueryContext(ctx, query, userID, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var userIDs []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		userIDs = append(userIDs, uid)
	}
	return userIDs, rows.Err()
}

// GetPendingGroupRotations returns secrets where the caller is a surviving recipient of a group/connection
// member-removal rotation. Each entry includes the caller's wrapped DEK (to decrypt the old payload)
// and the full list of current recipients to re-wrap the fresh DEK for.
// Excludes superusers from the caller and the recipient set.
func (r *EncryptedSecretRepository) GetPendingGroupRotations(ctx context.Context, callerUserID string) ([]PendingGroupRotation, error) {
	// #nosec G202 -- eligibility fragments are constant SQL; all values are bound with ?
	query := `
		SELECT es.id, v.encrypted_payload, v.encryption_iv,
			esk_self.wrapped_dek AS caller_wrapped_dek,
			sg.id AS signal_group_id, sg.group_name, sg.connection_id,
			esk_all.user_id AS recipient_user_id,
			uek.public_key AS recipient_public_key
		FROM encrypted_secret_keys esk_self
		INNER JOIN users u_self ON esk_self.user_id = u_self.id
		INNER JOIN encrypted_secrets es ON esk_self.secret_id = es.id
		INNER JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current' AND esk_self.version = v.version
		INNER JOIN encrypted_secret_keys esk_all ON esk_all.secret_id = es.id AND esk_all.version = v.version
		INNER JOIN user_encryption_keys uek ON esk_all.user_id = uek.user_id
		INNER JOIN users u ON esk_all.user_id = u.id
		LEFT JOIN signal_groups sg ON es.signal_group_id = sg.id
		WHERE esk_self.user_id = ?
		AND esk_self.group_rotation_pending = TRUE
		AND esk_self.wrapped_dek != ''
		AND u_self.is_superuser = FALSE
		AND u.is_superuser = FALSE
		AND ` + SecretRecipientSQL("es.id", "esk_self.user_id") + `
		AND ` + SecretRecipientSQL("es.id", "esk_all.user_id") + `
		ORDER BY es.id, esk_all.user_id
	`

	rows, err := r.db.QueryContext(ctx, query, callerUserID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	rotationMap := make(map[string]*PendingGroupRotation)
	var order []string

	for rows.Next() {
		var secretID, encryptedPayload, encryptionIV, callerWrappedDEK string
		var groupID, groupName, connectionID *string
		var recipientUserID, recipientPublicKey string

		if err := rows.Scan(
			&secretID, &encryptedPayload, &encryptionIV, &callerWrappedDEK,
			&groupID, &groupName, &connectionID,
			&recipientUserID, &recipientPublicKey,
		); err != nil {
			return nil, err
		}

		if _, exists := rotationMap[secretID]; !exists {
			rotationMap[secretID] = &PendingGroupRotation{
				SecretID:         secretID,
				EncryptedPayload: encryptedPayload,
				EncryptionIV:     encryptionIV,
				CallerWrappedDEK: callerWrappedDEK,
				GroupID:          groupID,
				GroupName:        groupName,
				ConnectionID:     connectionID,
				Recipients:       []models.PublicKeyEntry{},
			}
			order = append(order, secretID)
		}

		rotationMap[secretID].Recipients = append(rotationMap[secretID].Recipients, models.PublicKeyEntry{
			UserID:    recipientUserID,
			PublicKey: recipientPublicKey,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	results := make([]PendingGroupRotation, 0, len(order))
	for _, id := range order {
		results = append(results, *rotationMap[id])
	}
	return results, nil
}

// SubmitGroupRotation validates that the caller is a pending group-rotation survivor for the secret,
// then atomically replaces the encrypted payload and all wrapped keys. The submitted wrapped_keys set
// must EXACTLY match the authoritative current-recipient set for the secret (every surviving recipient,
// including the caller, and no one else). This prevents a survivor from dropping other survivors
// (locking them out of the re-encrypted payload) or re-granting access to a removed/arbitrary user.
// Excludes superusers to prevent wrapped secrets delivery to superusers.
// All checks and the destructive delete/re-insert run in a single transaction to avoid TOCTOU races.
func (r *EncryptedSecretRepository) SubmitGroupRotation(ctx context.Context, secretID, callerUserID, payload, iv string, wrappedKeys []models.WrappedKeyEntry) error {
	return r.submitGroupRotation(ctx, secretID, callerUserID, payload, iv, wrappedKeys, nil)
}

// SubmitGroupRotationChecked is SubmitGroupRotation for request handlers. Before taking any other
// lock it locks the recipients' users and key rows (in user-id order) and requires recipientKeys to
// map every submitted user id to that user's currently stored public key; otherwise it returns
// ErrRecipientKeysChanged and changes nothing.
func (r *EncryptedSecretRepository) SubmitGroupRotationChecked(ctx context.Context, secretID, callerUserID, payload, iv string, wrappedKeys []models.WrappedKeyEntry, recipientKeys map[string]string) error {
	if recipientKeys == nil {
		recipientKeys = map[string]string{}
	}
	return r.submitGroupRotation(ctx, secretID, callerUserID, payload, iv, wrappedKeys, recipientKeys)
}

func (r *EncryptedSecretRepository) submitGroupRotation(ctx context.Context, secretID, callerUserID, payload, iv string, wrappedKeys []models.WrappedKeyEntry, recipientKeys map[string]string) error {
	submittedIDs := make([]string, 0, len(wrappedKeys))
	for _, wk := range wrappedKeys {
		submittedIDs = append(submittedIDs, wk.UserID)
	}

	var holders []string
	var currentVersion int
	return r.runInSecretScopes(ctx, r.db, func(ctx context.Context) (SecretScopes, error) {
		// Without locks: the secret's scopes, and everyone with a row in its current version.
		scopes, err := r.LookupSecretScopes(ctx, []string{secretID})
		if err != nil {
			return SecretScopes{}, err
		}
		holders = holders[:0]
		currentVersion = 0
		err = r.db.QueryRowContext(ctx, `SELECT version FROM encrypted_secret_versions WHERE secret_id = ? AND state = 'current'`, secretID).Scan(&currentVersion)
		if errors.Is(err, sql.ErrNoRows) {
			return scopes, nil
		}
		if err != nil {
			return SecretScopes{}, fmt.Errorf("look up current version: %w", err)
		}
		holders, err = queryIDs(ctx, r.db, `SELECT user_id FROM encrypted_secret_keys WHERE secret_id = ? AND version = ?`, secretID, currentVersion)
		if err != nil {
			return SecretScopes{}, fmt.Errorf("look up key holders: %w", err)
		}
		return scopes, nil
	}, func(ctx context.Context, tx *sql.Tx) error {
		// One call locks the caller, the submitted users and the holders: their users rows, then
		// their key rows. A holder left out of the submission is locked before any key row.
		lockIDs := append(append([]string{callerUserID}, submittedIDs...), holders...)
		stored, err := LockPublicKeysTx(ctx, tx, lockIDs)
		if err != nil {
			return fmt.Errorf("lock recipient keys: %w", err)
		}
		if currentVersion != 0 {
			locked := make(map[string]bool, len(lockIDs))
			for _, id := range lockIDs {
				locked[id] = true
			}
			current, err := queryIDs(ctx, tx, `SELECT user_id FROM encrypted_secret_keys WHERE secret_id = ? AND version = ? LOCK IN SHARE MODE`, secretID, currentVersion)
			if err != nil {
				return fmt.Errorf("recheck key holders: %w", err)
			}
			for _, id := range current {
				if !locked[id] {
					return fmt.Errorf("%w: key holder %s", ErrLockTargetMissing, id)
				}
			}
		}
		if recipientKeys != nil {
			for _, wk := range wrappedKeys {
				if wk.UserID == "" {
					continue
				}
				if cur, ok := stored[wk.UserID]; !ok || recipientKeys[wk.UserID] != cur {
					return ErrRecipientKeysChanged
				}
			}
		}

		// 1. The caller must be a flagged survivor of a pending group rotation for this secret.
		// Use locking read to ensure we see current user state during transaction.
		var count int
		// #nosec G202 -- eligibility fragments are constant SQL; all values are bound with ?
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM encrypted_secret_keys esk
			INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
			WHERE esk.secret_id = ? AND esk.user_id = ? AND esk.group_rotation_pending = TRUE
			AND `+SecretRecipientSQLLocking("esk.secret_id", "esk.user_id")+`
			LOCK IN SHARE MODE
		`, secretID, callerUserID).Scan(&count); err != nil {
			return fmt.Errorf("check pending group rotation: %w", err)
		}
		if count == 0 {
			return fmt.Errorf("no pending group rotation for secret %s caller %s", secretID, callerUserID)
		}

		// 2. Load the authoritative current-recipient set (rows survive after removed members were deleted).
		// Ineligible recipients are excluded so the delete-and-reinsert drops their rows.
		currentRecipients, err := rotationRecipientsTx(ctx, tx, secretID)
		if err != nil {
			return err
		}

		// 3. The submitted wrapped_keys set must exactly match the current recipient set.
		submitted := make(map[string]bool, len(wrappedKeys))
		for _, wk := range wrappedKeys {
			if wk.UserID == "" || wk.WrappedDEK == "" {
				return fmt.Errorf("wrapped_keys entries must have a user_id and wrapped_dek")
			}
			if submitted[wk.UserID] {
				return fmt.Errorf("duplicate wrapped_key entry for user %s", wk.UserID)
			}
			submitted[wk.UserID] = true
			if !currentRecipients[wk.UserID] {
				return fmt.Errorf("wrapped_keys includes user %s who is not a current recipient", wk.UserID)
			}
		}
		for uid := range currentRecipients {
			if !submitted[uid] {
				return fmt.Errorf("wrapped_keys is missing surviving recipient %s", uid)
			}
		}

		// 4. Replace the current version's payload in place and re-insert exactly the validated wrapped keys
		// (clearing pending flags). Other versions of the secret are left alone.
		if _, err := tx.ExecContext(ctx, `
			UPDATE encrypted_secrets
			SET updated_by = ?, updated_at = ?
			WHERE id = ?
		`, callerUserID, time.Now().UTC(), secretID); err != nil {
			return fmt.Errorf("update secret metadata: %w", err)
		}

		version, err := lockCurrentVersionTx(ctx, tx, secretID)
		if err != nil {
			return fmt.Errorf("lock current version: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE encrypted_secret_versions
			SET encrypted_payload = ?, encryption_iv = ?
			WHERE secret_id = ? AND version = ?
		`, payload, iv, secretID, version); err != nil {
			return fmt.Errorf("update payload: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM encrypted_secret_keys WHERE secret_id = ? AND version = ?`, secretID, version); err != nil {
			return fmt.Errorf("delete old keys: %w", err)
		}

		now := time.Now().UTC()
		for _, wk := range wrappedKeys {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO encrypted_secret_keys (secret_id, version, user_id, wrapped_dek, wrap_revision, created_at)
				SELECT ?, ?, ?, ?, NEXTVAL(wrap_revision_seq), ?
				WHERE NOT EXISTS (SELECT 1 FROM users WHERE id = ? AND is_superuser = TRUE)
			`, secretID, version, wk.UserID, wk.WrappedDEK, now, wk.UserID); err != nil {
				return fmt.Errorf("insert wrapped key for user %s: %w", wk.UserID, err)
			}
		}

		return nil
	})
}

// rotationRecipientsTx returns the current recipients of the secret's current version: key holders
// that may still hold a key (SecretRecipientSQL). It reads with locks.
func rotationRecipientsTx(ctx context.Context, tx *sql.Tx, secretID string) (map[string]bool, error) {
	// #nosec G202 -- eligibility fragments are constant SQL; all values are bound with ?
	ids, err := queryIDs(ctx, tx, `
		SELECT esk.user_id FROM encrypted_secret_keys esk
		INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
		WHERE esk.secret_id = ?
		AND `+SecretRecipientSQLLocking("esk.secret_id", "esk.user_id")+`
		LOCK IN SHARE MODE
	`, secretID)
	if err != nil {
		return nil, fmt.Errorf("load current recipients: %w", err)
	}
	current := make(map[string]bool, len(ids))
	for _, id := range ids {
		current[id] = true
	}
	return current, nil
}

// RevokeConnectionSecretKeysForGroup deletes encrypted_secret_keys for users in a leaving group
// who are NOT entitled through another remaining member group, and flags group_rotation_pending
// on users whose keys survive.
func (r *EncryptedSecretRepository) RevokeConnectionSecretKeysForGroup(ctx context.Context, tx *sql.Tx, connID, groupID string) error {
	// Get all encrypted secrets for this connection
	// #nosec G101 -- variable name matches "secret" pattern, not a credential
	secretIDsQuery := `
		SELECT DISTINCT es.id
		FROM encrypted_secrets es
		INNER JOIN signal_groups sg ON es.signal_group_id = sg.id
		WHERE sg.connection_id = ?
		LOCK IN SHARE MODE
	`
	// Locking reads here and below: they see rows committed after this transaction's
	// snapshot was taken (e.g. a chat finalized while the departure waited on the
	// connection lock, or another group that departed concurrently).
	rows, err := tx.QueryContext(ctx, secretIDsQuery, connID)
	if err != nil {
		return fmt.Errorf("get connection secrets: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var secretIDs []string
	for rows.Next() {
		var secretID string
		if err := rows.Scan(&secretID); err != nil {
			return fmt.Errorf("scan secret id: %w", err)
		}
		secretIDs = append(secretIDs, secretID)
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("iterate secrets: %w", err)
	}

	if len(secretIDs) == 0 {
		return nil
	}

	// Get users in the leaving group
	leavingUsersQuery := `SELECT user_id FROM group_members WHERE group_id = ? LOCK IN SHARE MODE`
	rows, err = tx.QueryContext(ctx, leavingUsersQuery, groupID)
	if err != nil {
		return fmt.Errorf("get leaving group users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var leavingUserIDs []string
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return fmt.Errorf("scan leaving user id: %w", err)
		}
		leavingUserIDs = append(leavingUserIDs, userID)
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("iterate leaving users: %w", err)
	}

	// Get users entitled through remaining admin_only groups in the connection.
	// These users should not have their keys deleted.
	// Exclude the departing group from the entitled calculation.
	entitledQuery := `
		SELECT DISTINCT gm.user_id
		FROM group_members gm
		INNER JOIN connection_members cm ON gm.group_id = cm.group_id
		WHERE cm.connection_id = ?
		AND cm.group_id != ?
		AND gm.is_admin = TRUE
		LOCK IN SHARE MODE
	`
	rows, err = tx.QueryContext(ctx, entitledQuery, connID, groupID)
	if err != nil {
		return fmt.Errorf("get entitled users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	entitledMap := make(map[string]bool)
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return fmt.Errorf("scan entitled user id: %w", err)
		}
		entitledMap[userID] = true
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("iterate entitled users: %w", err)
	}

	// Filter leaving users to only those NOT entitled through another group
	var usersToDelete []string
	for _, uid := range leavingUserIDs {
		if !entitledMap[uid] {
			usersToDelete = append(usersToDelete, uid)
		}
	}

	// Delete keys for departing-group users who are NOT entitled through another remaining member group
	var rowsDeleted int64
	if len(usersToDelete) > 0 {
		secretPlaceholders := make([]string, len(secretIDs))
		userPlaceholders := make([]string, len(usersToDelete))
		args := make([]interface{}, 0, len(secretIDs)+len(usersToDelete))

		for i, sID := range secretIDs {
			secretPlaceholders[i] = "?"
			args = append(args, sID)
		}
		for i, uID := range usersToDelete {
			userPlaceholders[i] = "?"
			args = append(args, uID)
		}

		// #nosec G201 -- SQL string is parameterized with ? placeholders; no user input in format
		deleteQuery := fmt.Sprintf(`
			DELETE FROM encrypted_secret_keys
			WHERE secret_id IN (%s)
			AND user_id IN (%s)
		`, strings.Join(secretPlaceholders, ","), strings.Join(userPlaceholders, ","))

		result, err := tx.ExecContext(ctx, deleteQuery, args...)
		if err != nil {
			return fmt.Errorf("delete leaving user keys: %w", err)
		}
		rowsDeleted, err = result.RowsAffected()
		if err != nil {
			return fmt.Errorf("get rows deleted: %w", err)
		}
	}

	// Flag group_rotation_pending only on surviving rows if keys were actually deleted
	if rowsDeleted > 0 {
		// Get users in surviving groups (members of other groups in the connection)
		survivingUsersQuery := `
			SELECT DISTINCT gm.user_id
			FROM group_members gm
			INNER JOIN connection_members cm ON gm.group_id = cm.group_id
			WHERE cm.connection_id = ?
			AND gm.group_id != ?
			LOCK IN SHARE MODE
		`
		rows, err = tx.QueryContext(ctx, survivingUsersQuery, connID, groupID)
		if err != nil {
			return fmt.Errorf("get surviving group users: %w", err)
		}
		defer func() { _ = rows.Close() }()

		var survivingUserIDs []string
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				return fmt.Errorf("scan surviving user id: %w", err)
			}
			survivingUserIDs = append(survivingUserIDs, userID)
		}
		if err = rows.Err(); err != nil {
			return fmt.Errorf("iterate surviving users: %w", err)
		}

		// Flag group_rotation_pending on surviving rows
		if len(survivingUserIDs) > 0 {
			secretPlaceholders := make([]string, len(secretIDs))
			userPlaceholders := make([]string, len(survivingUserIDs))
			args := make([]interface{}, 0, len(secretIDs)+len(survivingUserIDs))

			for i, sID := range secretIDs {
				secretPlaceholders[i] = "?"
				args = append(args, sID)
			}
			for i, uID := range survivingUserIDs {
				userPlaceholders[i] = "?"
				args = append(args, uID)
			}

			// #nosec G201 -- SQL string is parameterized with ? placeholders; no user input in format
			updateQuery := fmt.Sprintf(`
				UPDATE encrypted_secret_keys
				SET group_rotation_pending = TRUE
				WHERE secret_id IN (%s)
				AND user_id IN (%s)
			`, strings.Join(secretPlaceholders, ","), strings.Join(userPlaceholders, ","))

			_, err = tx.ExecContext(ctx, updateQuery, args...)
			if err != nil {
				return fmt.Errorf("flag group rotation for survivors: %w", err)
			}
		}
	}

	return nil
}

// RevokeConnectionChatKeysForUser deletes encrypted_secret_keys for a user being removed/demoted from a group,
// covering connection-chat secrets of every connection the group belongs to.
// Only deletes keys when the user is no longer entitled through any other member group of that connection.
// Flags group_rotation_pending for the survivors of each affected secret.
func (r *EncryptedSecretRepository) RevokeConnectionChatKeysForUser(ctx context.Context, tx *sql.Tx, groupID, userID string) error {
	// Get all connections that this group belongs to
	connectionsQuery := `
		SELECT DISTINCT connection_id
		FROM connection_members
		WHERE group_id = ?
	`
	rows, err := tx.QueryContext(ctx, connectionsQuery, groupID)
	if err != nil {
		return fmt.Errorf("get connections for group: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var connectionIDs []string
	for rows.Next() {
		var connID string
		if err := rows.Scan(&connID); err != nil {
			return fmt.Errorf("scan connection id: %w", err)
		}
		connectionIDs = append(connectionIDs, connID)
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("iterate connections: %w", err)
	}

	// For each connection, revoke the user's keys if not entitled through another group
	for _, connID := range connectionIDs {
		// Get all encrypted secrets for this connection
		// #nosec G101 -- variable name matches "secret" pattern, not a credential
		connSecretsQuery := `
			SELECT DISTINCT es.id
			FROM encrypted_secrets es
			INNER JOIN signal_groups sg ON es.signal_group_id = sg.id
			WHERE sg.connection_id = ?
			LOCK IN SHARE MODE
		`
		secretRows, err := tx.QueryContext(ctx, connSecretsQuery, connID)
		if err != nil {
			return fmt.Errorf("get connection secrets: %w", err)
		}
		defer func() { _ = secretRows.Close() }()

		var secretIDs []string
		for secretRows.Next() {
			var secretID string
			if err := secretRows.Scan(&secretID); err != nil {
				return fmt.Errorf("scan secret id: %w", err)
			}
			secretIDs = append(secretIDs, secretID)
		}
		if err = secretRows.Err(); err != nil {
			return fmt.Errorf("iterate secrets: %w", err)
		}

		if len(secretIDs) == 0 {
			continue
		}

		// Check if user is entitled through any other member group of this connection
		// Users are entitled to connection-chat secrets if they're admins in a member group
		entitledQuery := `
			SELECT EXISTS(
				SELECT 1
				FROM group_members gm
				INNER JOIN connection_members cm ON gm.group_id = cm.group_id
				WHERE cm.connection_id = ?
				AND gm.user_id = ?
				AND gm.is_admin = TRUE
				AND cm.group_id != ?
				LOCK IN SHARE MODE
			)
		`
		var isEntitled bool
		if err := tx.QueryRowContext(ctx, entitledQuery, connID, userID, groupID).Scan(&isEntitled); err != nil {
			return fmt.Errorf("check user entitlement: %w", err)
		}

		// If user is not entitled through another group, delete their keys
		if !isEntitled {
			secretPlaceholders := make([]string, len(secretIDs))
			args := make([]interface{}, 0, len(secretIDs)+1)
			args = append(args, userID)

			for i, sID := range secretIDs {
				secretPlaceholders[i] = "?"
				args = append(args, sID)
			}

			// #nosec G201 -- SQL string is parameterized with ? placeholders; no user input in format
			deleteQuery := fmt.Sprintf(`
				DELETE FROM encrypted_secret_keys
				WHERE user_id = ?
				AND secret_id IN (%s)
			`, strings.Join(secretPlaceholders, ","))

			result, err := tx.ExecContext(ctx, deleteQuery, args...)
			if err != nil {
				return fmt.Errorf("delete user connection keys: %w", err)
			}

			rowsDeleted, err := result.RowsAffected()
			if err != nil {
				return fmt.Errorf("get rows deleted: %w", err)
			}

			// Flag group_rotation_pending on surviving users if any keys were deleted
			if rowsDeleted > 0 {
				survivingQuery := `
					SELECT DISTINCT gm.user_id
					FROM group_members gm
					INNER JOIN connection_members cm ON gm.group_id = cm.group_id
					WHERE cm.connection_id = ?
					AND gm.user_id != ?
					LOCK IN SHARE MODE
				`
				survRows, err := tx.QueryContext(ctx, survivingQuery, connID, userID)
				if err != nil {
					return fmt.Errorf("get surviving users: %w", err)
				}
				defer func() { _ = survRows.Close() }()

				var survivingUserIDs []string
				for survRows.Next() {
					var uid string
					if err := survRows.Scan(&uid); err != nil {
						return fmt.Errorf("scan surviving user id: %w", err)
					}
					survivingUserIDs = append(survivingUserIDs, uid)
				}
				if err = survRows.Err(); err != nil {
					return fmt.Errorf("iterate surviving users: %w", err)
				}

				// Flag group_rotation_pending for surviving users
				if len(survivingUserIDs) > 0 {
					secretPlaceholders := make([]string, len(secretIDs))
					userPlaceholders := make([]string, len(survivingUserIDs))
					updateArgs := make([]interface{}, 0, len(secretIDs)+len(survivingUserIDs))

					for i, sID := range secretIDs {
						secretPlaceholders[i] = "?"
						updateArgs = append(updateArgs, sID)
					}
					for i, uid := range survivingUserIDs {
						userPlaceholders[i] = "?"
						updateArgs = append(updateArgs, uid)
					}

					// #nosec G201 -- SQL string is parameterized with ? placeholders; no user input in format
					updateQuery := fmt.Sprintf(`
						UPDATE encrypted_secret_keys
						SET group_rotation_pending = TRUE
						WHERE secret_id IN (%s)
						AND user_id IN (%s)
					`, strings.Join(secretPlaceholders, ","), strings.Join(userPlaceholders, ","))

					if _, err := tx.ExecContext(ctx, updateQuery, updateArgs...); err != nil {
						return fmt.Errorf("flag group rotation for survivors: %w", err)
					}
				}
			}
		}
	}

	return nil
}

// RevokeGroupSecretKeysForUser deletes encrypted_secret_keys for a user leaving a group
// and flags rekey_needed=TRUE on the remaining recipients' rows for those secrets.
// Also revokes connection-chat secrets where the user is no longer entitled through another group.
func (r *EncryptedSecretRepository) RevokeGroupSecretKeysForUser(ctx context.Context, tx *sql.Tx, groupID, userID string) error {
	// Revoke keys for signal groups owned by this group
	deleteQuery := `
		DELETE esk FROM encrypted_secret_keys esk
		JOIN encrypted_secrets es ON esk.secret_id = es.id
		JOIN signal_groups sg ON es.signal_group_id = sg.id
		WHERE sg.owner_group_id = ? AND esk.user_id = ?
	`
	if _, err := tx.ExecContext(ctx, deleteQuery, groupID, userID); err != nil {
		return fmt.Errorf("delete revoked user keys: %w", err)
	}

	flagQuery := `
		UPDATE encrypted_secret_keys esk
		JOIN encrypted_secrets es ON esk.secret_id = es.id
		JOIN signal_groups sg ON es.signal_group_id = sg.id
		SET esk.group_rotation_pending = TRUE
		WHERE sg.owner_group_id = ? AND esk.wrapped_dek != ''
	`
	if _, err := tx.ExecContext(ctx, flagQuery, groupID); err != nil {
		return fmt.Errorf("flag group rotation for survivors: %w", err)
	}

	// Revoke connection-chat keys if user is no longer entitled through another group
	if err := r.RevokeConnectionChatKeysForUser(ctx, tx, groupID, userID); err != nil {
		return fmt.Errorf("revoke connection chat keys: %w", err)
	}

	return nil
}

// DeleteSuperuserKeys deletes every encrypted_secret_keys row (wrapped or
// placeholder), in every version, whose user is a current superuser and returns the number of rows
// deleted. Superusers are promoted directly in the database, so this runs
// periodically to revoke keys held from before promotion. It is idempotent.
func (r *EncryptedSecretRepository) DeleteSuperuserKeys(ctx context.Context) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		DELETE FROM encrypted_secret_keys
		WHERE user_id IN (SELECT id FROM users WHERE is_superuser = TRUE)
	`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// StartSuperuserKeyRevocationWorker revokes superuser-held keys once at startup
// and then every interval until ctx is cancelled. The returned channel is closed
// once the worker goroutine has exited.
func (r *EncryptedSecretRepository) StartSuperuserKeyRevocationWorker(ctx context.Context, interval time.Duration, auditRepo *AuditRepository) <-chan struct{} {
	if interval <= 0 {
		interval = time.Hour
	}
	monitorSlug := "crr-superuser-key-revocation"
	intervalHours := int(interval.Hours())
	if intervalHours < 1 {
		intervalHours = 1
	}
	monitorConfig := appSentry.IntervalSchedule(intervalHours, gosentry.MonitorScheduleUnitHour)

	run := func() {
		checkInID := appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusInProgress, nil, monitorConfig)
		deleted, err := r.DeleteSuperuserKeys(ctx)
		if err != nil {
			slog.Error("superuser key revocation failed", "error", err)
			_ = appSentry.CaptureError(err, "component", "superuser_key_revocation_worker", "operation", "revoke")
			appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusError, checkInID, monitorConfig)
			return
		}
		if deleted > 0 {
			slog.Info("revoked encrypted secret keys held by superusers", "count", deleted)
			if auditRepo != nil {
				if err := auditRepo.Log(ctx, nil, models.AuditActionSuperuserKeysRevoked, nil, nil, map[string]any{"count": deleted}); err != nil {
					slog.Error("failed to audit superuser key revocation", "error", err)
				}
			}
		}
		appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusOK, checkInID, monitorConfig)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		run()

		for {
			select {
			case <-ctx.Done():
				slog.Info("superuser key revocation worker stopped")
				return
			case <-ticker.C:
				run()
			}
		}
	}()

	slog.Info("superuser key revocation worker started", "interval", interval)
	return done
}

// SecretScopes are the groups and connections whose locks a rekey or rotation of some secrets needs:
// the owner groups of their chats and channels, the connections of their chats, and those
// connections' member groups.
type SecretScopes struct {
	GroupIDs      []string
	ConnectionIDs []string
	// connectionGroups are the member groups of ConnectionIDs when they were looked up.
	connectionGroups []string
}

// SecretScopeLockHook, when set, is called with the group IDs each successful LockSecretScopesTx
// locked. Tests use it to see what the last attempt locked.
var SecretScopeLockHook func(groupIDs []string)

// secretScopeAttempts is the number of times a scoped transaction reruns its lookup.
const secretScopeAttempts = 3

func placeholderList(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func stringArgs(ids []string) []any {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return args
}

func sortedUnique(ids ...[]string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, list := range ids {
		for _, id := range list {
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	sort.Strings(out)
	return out
}

// LookupSecretScopes reads, without locks, the owner groups of the secrets' chats and channels, the
// connections of their chats, and those connections' member groups.
func (r *EncryptedSecretRepository) LookupSecretScopes(ctx context.Context, secretIDs []string) (SecretScopes, error) {
	ids := sortedUnique(secretIDs)
	var scopes SecretScopes
	if len(ids) == 0 {
		return scopes, nil
	}
	in := placeholderList(len(ids))
	args := stringArgs(ids)

	// #nosec G202 -- only "?" placeholders are interpolated; values are bound
	chatRows, err := r.db.QueryContext(ctx, `SELECT sg.owner_group_id, sg.connection_id FROM encrypted_secrets es
		INNER JOIN signal_groups sg ON sg.id = es.signal_group_id WHERE es.id IN (`+in+`)`, args...)
	if err != nil {
		return SecretScopes{}, fmt.Errorf("look up chat scopes: %w", err)
	}
	var groups, conns []string
	for chatRows.Next() {
		var owner, conn sql.NullString
		if err := chatRows.Scan(&owner, &conn); err != nil {
			_ = chatRows.Close()
			return SecretScopes{}, err
		}
		groups = append(groups, owner.String)
		conns = append(conns, conn.String)
	}
	if err := chatRows.Err(); err != nil {
		_ = chatRows.Close()
		return SecretScopes{}, err
	}
	_ = chatRows.Close()

	// #nosec G202 -- only "?" placeholders are interpolated; values are bound
	chanRows, err := r.db.QueryContext(ctx, `SELECT mc.owner_group_id FROM encrypted_secrets es
		INNER JOIN meshtastic_channels mc ON mc.id = es.meshtastic_channel_id WHERE es.id IN (`+in+`)`, args...)
	if err != nil {
		return SecretScopes{}, fmt.Errorf("look up channel scopes: %w", err)
	}
	for chanRows.Next() {
		var owner sql.NullString
		if err := chanRows.Scan(&owner); err != nil {
			_ = chanRows.Close()
			return SecretScopes{}, err
		}
		groups = append(groups, owner.String)
	}
	if err := chanRows.Err(); err != nil {
		_ = chanRows.Close()
		return SecretScopes{}, err
	}
	_ = chanRows.Close()

	scopes.ConnectionIDs = sortedUnique(conns)
	if len(scopes.ConnectionIDs) > 0 {
		// #nosec G202 -- only "?" placeholders are interpolated; values are bound
		members, err := queryIDs(ctx, r.db, `SELECT group_id FROM connection_members WHERE connection_id IN (`+
			placeholderList(len(scopes.ConnectionIDs))+`)`, stringArgs(scopes.ConnectionIDs)...)
		if err != nil {
			return SecretScopes{}, fmt.Errorf("look up connection groups: %w", err)
		}
		scopes.connectionGroups = sortedUnique(members)
	}
	scopes.GroupIDs = sortedUnique(groups, scopes.connectionGroups)
	return scopes, nil
}

// LockSecretScopesTx locks the scopes' groups, then their connections, and rechecks that the
// connections have no member group that was not locked. It returns ErrLockTargetMissing when a lock
// target is gone or a connection gained a group; the caller rolls back and reruns the lookup.
func (r *EncryptedSecretRepository) LockSecretScopesTx(ctx context.Context, tx *sql.Tx, scopes SecretScopes) error {
	if err := LockGroupsTx(ctx, tx, scopes.GroupIDs...); err != nil {
		return err
	}
	if err := LockConnectionsTx(ctx, tx, scopes.ConnectionIDs...); err != nil {
		return err
	}
	if len(scopes.ConnectionIDs) > 0 {
		// #nosec G202 -- only "?" placeholders are interpolated; values are bound
		members, err := queryIDs(ctx, tx, `SELECT group_id FROM connection_members WHERE connection_id IN (`+
			placeholderList(len(scopes.ConnectionIDs))+`) LOCK IN SHARE MODE`, stringArgs(scopes.ConnectionIDs)...)
		if err != nil {
			return fmt.Errorf("recheck connection groups: %w", err)
		}
		locked := make(map[string]bool, len(scopes.GroupIDs))
		for _, id := range scopes.GroupIDs {
			locked[id] = true
		}
		for _, id := range members {
			if !locked[id] {
				return fmt.Errorf("%w: connection group %s", ErrLockTargetMissing, id)
			}
		}
	}
	if SecretScopeLockHook != nil {
		SecretScopeLockHook(append([]string{}, scopes.GroupIDs...))
	}
	return nil
}

// InSecretScopesTx runs fn in a transaction on db after locking the scopes of the given secrets, in the
// order of docs/LOCKING.md. The lookup runs before the transaction without locks; if the recheck
// fails the lookup reruns, in at most 3 attempts, then ErrDeadlock. fn may run more than once and
// must have no effects outside the transaction.
func (r *EncryptedSecretRepository) InSecretScopesTx(ctx context.Context, db *DB, secretIDs []string, fn func(tx *sql.Tx) error) error {
	return r.runInSecretScopes(ctx, db, func(ctx context.Context) (SecretScopes, error) {
		return r.LookupSecretScopes(ctx, secretIDs)
	}, func(_ context.Context, tx *sql.Tx) error { return fn(tx) })
}

func (r *EncryptedSecretRepository) runInSecretScopes(ctx context.Context, db *DB, lookup func(context.Context) (SecretScopes, error), fn func(context.Context, *sql.Tx) error) error {
	var lastErr error
	for attempt := 0; attempt < secretScopeAttempts; attempt++ {
		scopes, err := lookup(ctx)
		if err != nil {
			return err
		}
		err = db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
			if err := r.LockSecretScopesTx(ctx, tx, scopes); err != nil {
				return err
			}
			return fn(ctx, tx)
		})
		if err == nil || !errors.Is(err, ErrLockTargetMissing) {
			return err
		}
		lastErr = err
	}
	return fmt.Errorf("%w: %w", ErrDeadlock, lastErr)
}
