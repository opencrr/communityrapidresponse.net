package handlers

import (
	"database/sql/driver"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"golang.org/x/crypto/bcrypt"
)

// testKeyPassword is the account password the key-write tests send as current_password.
const testKeyPassword = "current-password-123"

var testKeyPasswordHash = func() string {
	hash, err := bcrypt.GenerateFromPassword([]byte(testKeyPassword), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	return string(hash)
}()

// expectKeyWriteLock expects the user-row lock that every key write starts with, returning a
// password hash that matches testKeyPassword and no token invalidation.
func expectKeyWriteLock(mock sqlmock.Sqlmock) {
	expectKeyWriteLockWith(mock, testKeyPasswordHash, nil)
}

func expectKeyWriteLockWith(mock sqlmock.Sqlmock, hash string, invalidatedAt *time.Time) {
	mock.ExpectQuery("SELECT password_hash, token_invalidated_at FROM users WHERE id = \\? AND deleted_at IS NULL FOR UPDATE").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"password_hash", "token_invalidated_at"}).AddRow(hash, invalidatedAt))
}

var keyRowColumns = []string{"user_id", "public_key", "wrapped_private_key", "key_salt", "key_iv", "created_at", "rotated_at"}

// expectKeyRowLock expects the FOR UPDATE read of the caller's key row.
func expectKeyRowLock(mock sqlmock.Sqlmock, publicKey, wrapped string) {
	mock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at\\s+FROM user_encryption_keys\\s+WHERE user_id = \\?\\s+FOR UPDATE").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows(keyRowColumns).AddRow("user-123", publicKey, wrapped, "salt", "iv", time.Now(), time.Now()))
}

// expectRecipientLocks expects the users-then-keys row locks that wrap-writing endpoints take,
// each in user-id order. ids must be sorted; keys maps user id to stored public key (users missing
// from keys have no key row).
func expectRecipientLocks(mock sqlmock.Sqlmock, ids []string, keys map[string]string) {
	args := make([]driver.Value, len(ids))
	userRows := sqlmock.NewRows([]string{"id"})
	keyRows := sqlmock.NewRows([]string{"user_id", "public_key"})
	for i, id := range ids {
		args[i] = id
		userRows.AddRow(id)
		if pub, ok := keys[id]; ok {
			keyRows.AddRow(id, pub)
		}
	}
	mock.ExpectQuery("SELECT id FROM users WHERE id IN \\(.*\\) ORDER BY id FOR UPDATE").
		WithArgs(args...).
		WillReturnRows(userRows)
	mock.ExpectQuery("SELECT user_id, public_key FROM user_encryption_keys WHERE user_id IN \\(.*\\) ORDER BY user_id FOR UPDATE").
		WithArgs(args...).
		WillReturnRows(keyRows)
}
