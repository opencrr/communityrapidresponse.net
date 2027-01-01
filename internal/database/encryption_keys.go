package database

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

var ErrEncryptionKeyNotFound = errors.New("encryption key not found")

// ErrEncryptionKeyExists is returned when a first upload finds keys already stored.
var ErrEncryptionKeyExists = errors.New("encryption keys already exist")

func isValidPublicKey(publicKeyStr string) bool {
	decoded, err := base64.StdEncoding.DecodeString(publicKeyStr)
	if err != nil {
		return false
	}

	pubKey, err := x509.ParsePKIXPublicKey(decoded)
	if err != nil {
		return false
	}

	rsaKey, ok := pubKey.(*rsa.PublicKey)
	if !ok {
		return false
	}

	if rsaKey.N.BitLen() != 2048 {
		return false
	}

	if rsaKey.E != 65537 {
		return false
	}

	return true
}

// EncryptionKeyRepository handles user encryption key database operations
type EncryptionKeyRepository struct {
	db *DB
}

// NewEncryptionKeyRepository creates a new encryption key repository
func NewEncryptionKeyRepository(db *DB) *EncryptionKeyRepository {
	return &EncryptionKeyRepository{db: db}
}

// Create stores or replaces a user's encryption key outside any handler flow. Request handlers use
// CreateTx (never overwrites) or ReplaceKeysTx; this upsert exists for fixtures and tooling.
func (r *EncryptionKeyRepository) Create(ctx context.Context, key *models.UserEncryptionKey) error {
	now := time.Now().UTC()
	key.CreatedAt = now
	key.RotatedAt = now

	query := `
		INSERT INTO user_encryption_keys (user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			public_key = VALUES(public_key),
			wrapped_private_key = VALUES(wrapped_private_key),
			key_salt = VALUES(key_salt),
			key_iv = VALUES(key_iv),
			rotated_at = VALUES(rotated_at)
	`

	_, err := r.db.ExecContext(ctx, query,
		key.UserID,
		key.PublicKey,
		key.WrappedPrivateKey,
		key.KeySalt,
		key.KeyIV,
		key.CreatedAt,
		key.RotatedAt,
	)
	return err
}

// CreateTx stores a user's first encryption key within a transaction. It never overwrites:
// if a row already exists, including one inserted concurrently, it returns ErrEncryptionKeyExists.
func (r *EncryptionKeyRepository) CreateTx(ctx context.Context, tx *sql.Tx, key *models.UserEncryptionKey) error {
	now := time.Now().UTC()
	key.CreatedAt = now
	key.RotatedAt = now

	query := `
		INSERT INTO user_encryption_keys (user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`

	_, err := tx.ExecContext(ctx, query,
		key.UserID,
		key.PublicKey,
		key.WrappedPrivateKey,
		key.KeySalt,
		key.KeyIV,
		key.CreatedAt,
		key.RotatedAt,
	)
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return ErrEncryptionKeyExists
	}
	return err
}

// GetByUserIDForUpdateTx reads and locks a user's key row within a transaction.
func (r *EncryptionKeyRepository) GetByUserIDForUpdateTx(ctx context.Context, tx *sql.Tx, userID string) (*models.UserEncryptionKey, error) {
	query := `
		SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at
		FROM user_encryption_keys
		WHERE user_id = ?
		FOR UPDATE
	`

	key := &models.UserEncryptionKey{}
	err := tx.QueryRowContext(ctx, query, userID).Scan(
		&key.UserID,
		&key.PublicKey,
		&key.WrappedPrivateKey,
		&key.KeySalt,
		&key.KeyIV,
		&key.CreatedAt,
		&key.RotatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEncryptionKeyNotFound
	}
	if err != nil {
		return nil, err
	}
	return key, nil
}

// UpdateBackupTx replaces the wrapped private key backup within a transaction. The public key is
// never changed.
func (r *EncryptionKeyRepository) UpdateBackupTx(ctx context.Context, tx *sql.Tx, userID, wrappedPrivateKey, keySalt, keyIV string) error {
	query := `
		UPDATE user_encryption_keys
		SET wrapped_private_key = ?, key_salt = ?, key_iv = ?
		WHERE user_id = ?
	`
	result, err := tx.ExecContext(ctx, query, wrappedPrivateKey, keySalt, keyIV, userID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		// A same-value update reports 0 affected rows; confirm the row is still there.
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM user_encryption_keys WHERE user_id = ?`, userID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrEncryptionKeyNotFound
			}
			return err
		}
	}
	return nil
}

// ReplaceKeysTx replaces an existing key row (public key and backup) within a transaction.
func (r *EncryptionKeyRepository) ReplaceKeysTx(ctx context.Context, tx *sql.Tx, key *models.UserEncryptionKey) error {
	key.RotatedAt = time.Now().UTC()
	query := `
		UPDATE user_encryption_keys
		SET public_key = ?, wrapped_private_key = ?, key_salt = ?, key_iv = ?, rotated_at = ?
		WHERE user_id = ?
	`
	result, err := tx.ExecContext(ctx, query,
		key.PublicKey, key.WrappedPrivateKey, key.KeySalt, key.KeyIV, key.RotatedAt, key.UserID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrEncryptionKeyNotFound
	}
	return nil
}

// LockPublicKeysTx locks the users rows and then the user_encryption_keys rows of userIDs, each in
// user-id order, and returns the stored public keys by user id. Users with no key row are absent
// from the result. Callers use it after the group, connection and fingerprint locks, and before any
// other lock, as docs/LOCKING.md orders, so that writers wrapping for, or replacing, a public key
// serialize on the same rows in the same order.
func LockPublicKeysTx(ctx context.Context, tx *sql.Tx, userIDs []string) (map[string]string, error) {
	seen := make(map[string]bool, len(userIDs))
	ids := make([]string, 0, len(userIDs))
	for _, id := range userIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	keys := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return keys, nil
	}
	sort.Strings(ids)

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		args[i] = id
	}

	// #nosec G202 -- only "?" placeholders are interpolated; values are bound
	userRows, err := tx.QueryContext(ctx, `SELECT id FROM users WHERE id IN (`+placeholders+`) ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return nil, err
	}
	for userRows.Next() {
		var id string
		if err := userRows.Scan(&id); err != nil {
			_ = userRows.Close()
			return nil, err
		}
	}
	if err := userRows.Err(); err != nil {
		_ = userRows.Close()
		return nil, err
	}
	_ = userRows.Close()

	// #nosec G202 -- only "?" placeholders are interpolated; values are bound
	keyRows, err := tx.QueryContext(ctx, `SELECT user_id, public_key FROM user_encryption_keys WHERE user_id IN (`+placeholders+`) ORDER BY user_id FOR UPDATE`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = keyRows.Close() }()
	for keyRows.Next() {
		var id, pub string
		if err := keyRows.Scan(&id, &pub); err != nil {
			return nil, err
		}
		keys[id] = pub
	}
	if err := keyRows.Err(); err != nil {
		return nil, err
	}
	return keys, nil
}

// GetByUserID retrieves encryption keys for a user
func (r *EncryptionKeyRepository) GetByUserID(ctx context.Context, userID string) (*models.UserEncryptionKey, error) {
	query := `
		SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at
		FROM user_encryption_keys
		WHERE user_id = ?
	`

	key := &models.UserEncryptionKey{}
	err := r.db.QueryRowContext(ctx, query, userID).Scan(
		&key.UserID,
		&key.PublicKey,
		&key.WrappedPrivateKey,
		&key.KeySalt,
		&key.KeyIV,
		&key.CreatedAt,
		&key.RotatedAt,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEncryptionKeyNotFound
	}
	if err != nil {
		return nil, err
	}

	return key, nil
}

// GetPublicKeysByUserIDs retrieves public keys for multiple users
func (r *EncryptionKeyRepository) GetPublicKeysByUserIDs(ctx context.Context, userIDs []string) ([]models.PublicKeyEntry, error) {
	if len(userIDs) == 0 {
		return []models.PublicKeyEntry{}, nil
	}

	query := `SELECT user_id, public_key FROM user_encryption_keys WHERE user_id IN (`
	args := make([]interface{}, len(userIDs))
	for i, id := range userIDs {
		if i > 0 {
			query += ", "
		}
		query += "?"
		args[i] = id
	}
	query += ")"

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var keys []models.PublicKeyEntry
	for rows.Next() {
		var entry models.PublicKeyEntry
		if err := rows.Scan(&entry.UserID, &entry.PublicKey); err != nil {
			return nil, err
		}
		keys = append(keys, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if keys == nil {
		keys = []models.PublicKeyEntry{}
	}
	return keys, nil
}

// Update re-wraps the private key (e.g. after password change) without changing the public key
func (r *EncryptionKeyRepository) Update(ctx context.Context, userID, wrappedPrivateKey, keySalt, keyIV string) error {
	query := `
		UPDATE user_encryption_keys
		SET wrapped_private_key = ?, key_salt = ?, key_iv = ?
		WHERE user_id = ?
	`
	result, err := r.db.ExecContext(ctx, query, wrappedPrivateKey, keySalt, keyIV, userID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrEncryptionKeyNotFound
	}
	return nil
}

// GetPublicKeysForRegion retrieves public keys for all verified members of a region
func (r *EncryptionKeyRepository) GetPublicKeysForRegion(ctx context.Context, regionID string) ([]models.PublicKeyEntry, error) {
	query := `
		SELECT ek.user_id, ek.public_key
		FROM user_encryption_keys ek
		INNER JOIN user_regions ur ON ek.user_id = ur.user_id
		INNER JOIN users u ON ek.user_id = u.id
		WHERE ur.region_id = ? AND u.vouch_verified = TRUE AND u.is_superuser = FALSE
	`
	return r.queryPublicKeys(ctx, query, regionID)
}

// GetPublicKeysForSchool retrieves public keys for all verified members of a school
func (r *EncryptionKeyRepository) GetPublicKeysForSchool(ctx context.Context, schoolID string) ([]models.PublicKeyEntry, error) {
	query := `
		SELECT ek.user_id, ek.public_key
		FROM user_encryption_keys ek
		INNER JOIN user_schools us ON ek.user_id = us.user_id
		INNER JOIN users u ON ek.user_id = u.id
		WHERE us.school_id = ? AND us.verification_status = 'verified' AND u.is_superuser = FALSE
	`
	return r.queryPublicKeys(ctx, query, schoolID)
}

// GetPublicKeysForDistrict retrieves public keys for verified members of any school in a district
func (r *EncryptionKeyRepository) GetPublicKeysForDistrict(ctx context.Context, districtID string) ([]models.PublicKeyEntry, error) {
	query := `
		SELECT DISTINCT ek.user_id, ek.public_key
		FROM user_encryption_keys ek
		INNER JOIN user_schools us ON ek.user_id = us.user_id
		INNER JOIN schools s ON us.school_id = s.id
		INNER JOIN users u ON ek.user_id = u.id
		WHERE s.district_id = ? AND us.verification_status = 'verified' AND u.is_superuser = FALSE
	`
	return r.queryPublicKeys(ctx, query, districtID)
}

// GetPublicKeysForGroup retrieves public keys for entitled members of a group at a specific access tier
func (r *EncryptionKeyRepository) GetPublicKeysForGroup(ctx context.Context, groupID string, tier models.AccessTier) ([]models.PublicKeyEntry, error) {
	predicate, err := AccessPredicateSQL(tier, "g.id", "ek.user_id")
	if err != nil {
		return nil, err
	}

	// #nosec G202 -- predicate is a constant SQL fragment from AccessPredicateSQL; the group ID is bound with ?
	query := `
		SELECT ek.user_id, ek.public_key
		FROM user_encryption_keys ek
		INNER JOIN ` + "`groups`" + ` g ON g.id = ?
		WHERE ` + predicate
	return r.queryPublicKeys(ctx, query, groupID)
}

// GetPublicKeysForConnection retrieves public keys for users eligible to access a connection chat.
// level must be a models.ConnectionAccessLevel value (all_members or admin_only).
func (r *EncryptionKeyRepository) GetPublicKeysForConnection(ctx context.Context, connID string, level string) ([]models.PublicKeyEntry, error) {
	predicate, err := ConnectionAudienceSQL(level, "c.id", "ek.user_id")
	if err != nil {
		return nil, err
	}
	// #nosec G202 -- predicate is a constant SQL fragment from ConnectionAudienceSQL; the connection ID is bound with ?
	query := `
		SELECT ek.user_id, ek.public_key
		FROM user_encryption_keys ek
		INNER JOIN connections c ON c.id = ?
		WHERE ` + predicate
	return r.queryPublicKeys(ctx, query, connID)
}

func (r *EncryptionKeyRepository) queryPublicKeys(ctx context.Context, query string, scopeID string) ([]models.PublicKeyEntry, error) {
	rows, err := r.db.QueryContext(ctx, query, scopeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var keys []models.PublicKeyEntry
	for rows.Next() {
		var entry models.PublicKeyEntry
		if err := rows.Scan(&entry.UserID, &entry.PublicKey); err != nil {
			return nil, err
		}
		if !isValidPublicKey(entry.PublicKey) {
			slog.WarnContext(ctx, "skipping invalid public key", "user_id", entry.UserID)
			continue
		}
		keys = append(keys, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if keys == nil {
		keys = []models.PublicKeyEntry{}
	}
	return keys, nil
}
