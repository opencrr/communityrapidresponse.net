package handlers

import (
	"database/sql/driver"
	"strings"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"golang.org/x/crypto/bcrypt"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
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

// expectSecretScopeLookup expects the unlocked lookup of the scopes of group-owned chats: the owner
// groups of the secrets' chats (one row per entry in ownerGroups), and no channels or connections.
// secretIDs must be sorted and unique.
func expectSecretScopeLookup(mock sqlmock.Sqlmock, secretIDs []string, ownerGroups []string) {
	args := make([]driver.Value, len(secretIDs))
	for i, id := range secretIDs {
		args[i] = id
	}
	chats := sqlmock.NewRows([]string{"owner_group_id", "connection_id"})
	for _, g := range ownerGroups {
		chats.AddRow(g, nil)
	}
	mock.ExpectQuery("SELECT sg.owner_group_id, sg.connection_id FROM encrypted_secrets es INNER JOIN signal_groups sg").
		WithArgs(args...).
		WillReturnRows(chats)
	mock.ExpectQuery("SELECT mc.owner_group_id FROM encrypted_secrets es INNER JOIN meshtastic_channels mc").
		WithArgs(args...).
		WillReturnRows(sqlmock.NewRows([]string{"owner_group_id"}))
}

// expectGroupLocks expects the ordered group row locks of the secrets' scopes. groupIDs must be sorted.
func expectGroupLocks(mock sqlmock.Sqlmock, groupIDs ...string) {
	for _, id := range groupIDs {
		mock.ExpectQuery("SELECT id FROM `groups` WHERE id = \\? FOR UPDATE").
			WithArgs(id).
			WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(id))
	}
}

// expectRotationLookup expects what a group rotation reads before its transaction: the scopes of a
// group-owned secret, its current version and its key holders.
func expectRotationLookup(mock sqlmock.Sqlmock, secretID, ownerGroup string, version int, holders []string) {
	expectSecretScopeLookup(mock, []string{secretID}, []string{ownerGroup})
	mock.ExpectQuery("SELECT version FROM encrypted_secret_versions WHERE secret_id = \\? AND state = 'current'$").
		WithArgs(secretID).
		WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(version))
	rows := sqlmock.NewRows([]string{"user_id"})
	for _, h := range holders {
		rows.AddRow(h)
	}
	mock.ExpectQuery("SELECT user_id FROM encrypted_secret_keys WHERE secret_id = \\? AND version = \\?$").
		WithArgs(secretID, version).
		WillReturnRows(rows)
}

// expectRotationLocks expects what a group rotation locks after Begin: the owner group, the users and
// key rows of lockIDs (sorted), and the recheck of the holders.
func expectRotationLocks(mock sqlmock.Sqlmock, secretID, ownerGroup string, version int, lockIDs []string, keys map[string]string, holders []string) {
	expectGroupLocks(mock, ownerGroup)
	expectRecipientLocks(mock, lockIDs, keys)
	rows := sqlmock.NewRows([]string{"user_id"})
	for _, h := range holders {
		rows.AddRow(h)
	}
	mock.ExpectQuery("SELECT user_id FROM encrypted_secret_keys WHERE secret_id = \\? AND version = \\? LOCK IN SHARE MODE").
		WithArgs(secretID, version).
		WillReturnRows(rows)
}

// rekeyUpdateArgs are the arguments of the re-key UPDATE: the caller is bound once for the caller's
// own row and once for every branch of the recipient condition.
func rekeyUpdateArgs(dek, secretID, targetID, callerID string) []driver.Value {
	args := []driver.Value{dek, sqlmock.AnyArg(), secretID, targetID, targetID, callerID}
	for range strings.Count(database.SecretRecipientSQL("s", "?"), "?") {
		args = append(args, callerID)
	}
	return args
}

// placeholderInsertArgs are the arguments of the placeholder INSERT: the user and the group, then the
// user once for every branch of the recipient condition.
func placeholderInsertArgs(userID, groupID string) []driver.Value {
	args := []driver.Value{userID, groupID}
	for range strings.Count(database.SecretRecipientSQL("s", "?"), "?") {
		args = append(args, userID)
	}
	return args
}
