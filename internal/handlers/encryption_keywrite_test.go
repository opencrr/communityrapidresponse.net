package handlers

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
	"github.com/golang-jwt/jwt/v5"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func jsonBody(t *testing.T, v interface{}) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func requireErrorCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("expected status %d, got %d: %s", status, rec.Code, rec.Body.String())
	}
	if got := parseResponseBody(t, rec)["error"]; got != code {
		t.Fatalf("expected error %q, got %v", code, got)
	}
}

func expectNoMoreDB(t *testing.T, suite *encryptionTestSuite) {
	t.Helper()
	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
	if suite.secretMock != nil {
		if err := suite.secretMock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet secret mock expectations: %v", err)
		}
	}
}

// A request prepared for another account is refused before any database call.
func TestEncryptionHandler_ExpectedUserMismatch_ChangesNothing(t *testing.T) {
	cases := []struct {
		name   string
		method string
		path   string
		body   interface{}
		call   func(h *EncryptionHandler) http.HandlerFunc
	}{
		{"get", http.MethodGet, "/api/v1/encryption/keys", nil, func(h *EncryptionHandler) http.HandlerFunc { return h.GetKeys }},
		{"upload", http.MethodPost, "/api/v1/encryption/keys", models.CreateEncryptionKeyRequest{
			PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i", CurrentPassword: testKeyPassword,
		}, func(h *EncryptionHandler) http.HandlerFunc { return h.UploadKeys }},
		{"update", http.MethodPut, "/api/v1/encryption/keys", models.UpdateEncryptionKeyRequest{
			WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i", CurrentPassword: testKeyPassword, PreviousWrappedPrivateKey: "p",
		}, func(h *EncryptionHandler) http.HandlerFunc { return h.UpdateKeys }},
		{"rotate", http.MethodPost, "/api/v1/encryption/keys/rotate", models.RotateEncryptionKeyRequest{
			PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i",
			CurrentPassword: testKeyPassword, PreviousPublicKey: "pk", PreviousWrappedPrivateKey: "p",
		}, func(h *EncryptionHandler) http.HandlerFunc { return h.RotateKeys }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			suite := setupEncryptionTestSuite(t)
			var body []byte
			if tc.body != nil {
				body = jsonBody(t, tc.body)
			}
			req := authenticatedRequest(tc.method, tc.path, body, testClaims())
			req.Header.Set("X-Expected-User-ID", "someone-else")
			rec := httptest.NewRecorder()

			tc.call(suite.handler)(rec, req)

			requireErrorCode(t, rec, http.StatusConflict, "account_changed")
			expectNoMoreDB(t, suite) // no expectations were set, so any query would have failed
		})
	}

	t.Run("matching header proceeds", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectQuery("SELECT .* FROM user_encryption_keys WHERE user_id = ?").
			WithArgs("user-123").
			WillReturnError(sql.ErrNoRows)
		req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/keys", nil, testClaims())
		req.Header.Set("X-Expected-User-ID", "user-123")
		rec := httptest.NewRecorder()
		suite.handler.GetKeys(rec, req)
		requireErrorCode(t, rec, http.StatusNotFound, "not_found")
	})
}

func uploadRequestBody(t *testing.T, password string) []byte {
	return jsonBody(t, models.CreateEncryptionKeyRequest{
		PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "wrapped", KeySalt: "salt", KeyIV: "iv", CurrentPassword: password,
	})
}

func expectNoGroups(suite *encryptionTestSuite) {
	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}))
}

// A first upload never replaces keys that already exist, including ones inserted concurrently.
func TestEncryptionHandler_UploadKeys_KeysExist(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	expectNoGroups(suite)
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"})
	suite.keyMock.ExpectRollback()

	rec := httptest.NewRecorder()
	suite.handler.UploadKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", uploadRequestBody(t, testKeyPassword), testClaims()))

	requireErrorCode(t, rec, http.StatusConflict, "keys_exist")
	expectNoMoreDB(t, suite)
}

func TestEncryptionHandler_UploadKeys_InsertHasNoUpsert(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	expectNoGroups(suite)
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	// Fails to match if the statement contains ON DUPLICATE KEY UPDATE.
	suite.keyMock.ExpectExec(`INSERT INTO user_encryption_keys \([^)]*\)\s+VALUES \(\?, \?, \?, \?, \?, \?, \?\)\s*$`).
		WillReturnResult(sqlmock.NewResult(1, 1))
	suite.keyMock.ExpectCommit()

	rec := httptest.NewRecorder()
	suite.handler.UploadKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", uploadRequestBody(t, testKeyPassword), testClaims()))

	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	expectNoMoreDB(t, suite)
}

// A first-upload POST (or recovery PUT) prepared with the old password, sent after a password reset
// with a fresh token for the same account, is refused and changes nothing.
func TestEncryptionHandler_KeyWrites_OldPasswordAfterReset_Forbidden(t *testing.T) {
	t.Run("upload", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		expectNoGroups(suite)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock) // the stored hash now belongs to the new password
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.UploadKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", uploadRequestBody(t, "old-password-before-reset"), testClaims()))

		requireErrorCode(t, rec, http.StatusForbidden, "invalid_password")
		expectNoMoreDB(t, suite)
	})
	t.Run("recovery update", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		suite.keyMock.ExpectRollback()

		body := jsonBody(t, models.UpdateEncryptionKeyRequest{
			WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i", CurrentPassword: "old-password-before-reset", PreviousWrappedPrivateKey: "p",
		})
		rec := httptest.NewRecorder()
		suite.handler.UpdateKeys(rec, authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", body, testClaims()))

		requireErrorCode(t, rec, http.StatusForbidden, "invalid_password")
		expectNoMoreDB(t, suite)
	})
	t.Run("missing password", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		expectNoGroups(suite)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.UploadKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", uploadRequestBody(t, ""), testClaims()))

		requireErrorCode(t, rec, http.StatusForbidden, "invalid_password")
		expectNoMoreDB(t, suite)
	})
}

// A token that a password change invalidated cannot write keys, even if it passed the middleware
// before the change.
func TestEncryptionHandler_KeyWrites_InvalidatedToken_Rejected(t *testing.T) {
	issuedAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	invalidatedAt := issuedAt.Add(30 * time.Second)
	claims := testClaims()
	claims.RegisteredClaims = jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(issuedAt)}

	t.Run("upload", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		expectNoGroups(suite)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLockWith(suite.keyMock, testKeyPasswordHash, &invalidatedAt)
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.UploadKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", uploadRequestBody(t, testKeyPassword), claims))

		requireErrorCode(t, rec, http.StatusUnauthorized, "token_revoked")
		expectNoMoreDB(t, suite)
	})
	t.Run("rotate", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLockWith(suite.keyMock, testKeyPasswordHash, &invalidatedAt)
		suite.keyMock.ExpectRollback()

		body := jsonBody(t, models.RotateEncryptionKeyRequest{
			PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i",
			CurrentPassword: testKeyPassword, PreviousPublicKey: "pk", PreviousWrappedPrivateKey: "p",
		})
		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", body, claims))

		requireErrorCode(t, rec, http.StatusUnauthorized, "token_revoked")
		expectNoMoreDB(t, suite)
	})
	t.Run("token issued after invalidation is accepted", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		fresh := testClaims()
		fresh.RegisteredClaims = jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(invalidatedAt.Add(time.Second))}
		suite.keyMock.ExpectBegin()
		expectKeyWriteLockWith(suite.keyMock, testKeyPasswordHash, &invalidatedAt)
		expectKeyRowLock(suite.keyMock, "pub", "old")
		suite.keyMock.ExpectExec("UPDATE user_encryption_keys").WillReturnResult(sqlmock.NewResult(0, 1))
		suite.keyMock.ExpectCommit()

		body := jsonBody(t, models.UpdateEncryptionKeyRequest{
			WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i", CurrentPassword: testKeyPassword, PreviousWrappedPrivateKey: "old",
		})
		rec := httptest.NewRecorder()
		suite.handler.UpdateKeys(rec, authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", body, fresh))

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// A PUT whose previous_wrapped_private_key is not the stored backup changes nothing.
func TestEncryptionHandler_UpdateKeys_StaleBackup_ChangesNothing(t *testing.T) {
	for _, previous := range []string{"stale-backup", ""} {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		expectKeyRowLock(suite.keyMock, "pub", "current-backup")
		suite.keyMock.ExpectRollback() // no UPDATE expected

		body := jsonBody(t, models.UpdateEncryptionKeyRequest{
			WrappedPrivateKey: "w", KeySalt: "s", KeyIV: "i", CurrentPassword: testKeyPassword, PreviousWrappedPrivateKey: previous,
		})
		rec := httptest.NewRecorder()
		suite.handler.UpdateKeys(rec, authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", body, testClaims()))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		expectNoMoreDB(t, suite)
	}
}

func rotateBody(t *testing.T, password, prevPub, prevWrapped string) []byte {
	return jsonBody(t, models.RotateEncryptionKeyRequest{
		PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "new-wrapped", KeySalt: "s", KeyIV: "i",
		CurrentPassword: password, PreviousPublicKey: prevPub, PreviousWrappedPrivateKey: prevWrapped,
	})
}

func TestEncryptionHandler_RotateKeys_Refusals_ChangeNothing(t *testing.T) {
	t.Run("wrong password", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, "wrong", "pub", "old"), testClaims()))

		requireErrorCode(t, rec, http.StatusForbidden, "invalid_password")
		expectNoMoreDB(t, suite)
	})
	t.Run("missing password", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, "", "pub", "old"), testClaims()))

		requireErrorCode(t, rec, http.StatusForbidden, "invalid_password")
		expectNoMoreDB(t, suite)
	})
	// Another device re-wrapped the backup before a rotate based on the old one arrived: no key
	// change and no rekey flags.
	t.Run("backup re-wrapped elsewhere", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		expectKeyRowLock(suite.keyMock, "pub", "rewrapped-on-other-device")
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, testKeyPassword, "pub", "old"), testClaims()))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		expectNoMoreDB(t, suite)
	})
	t.Run("public key differs", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		expectKeyRowLock(suite.keyMock, "other-pub", "old")
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, testKeyPassword, "pub", "old"), testClaims()))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		expectNoMoreDB(t, suite)
	})
	// Repeating a rotate that committed: the stored values are now the new ones.
	t.Run("repeat of committed rotate", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		expectKeyRowLock(suite.keyMock, "new-pub", "new-wrapped")
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, testKeyPassword, "pub", "old"), testClaims()))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		expectNoMoreDB(t, suite)
	})
	t.Run("no key row", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		suite.keyMock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at\\s+FROM user_encryption_keys\\s+WHERE user_id = \\?\\s+FOR UPDATE").
			WithArgs("user-123").
			WillReturnError(sql.ErrNoRows)
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, testKeyPassword, "pub", "old"), testClaims()))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		expectNoMoreDB(t, suite)
	})
	t.Run("missing previous values", func(t *testing.T) {
		suite := setupEncryptionTestSuite(t)
		suite.keyMock.ExpectBegin()
		expectKeyWriteLock(suite.keyMock)
		expectKeyRowLock(suite.keyMock, "pub", "old")
		suite.keyMock.ExpectRollback()

		rec := httptest.NewRecorder()
		suite.handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", rotateBody(t, testKeyPassword, "", ""), testClaims()))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		expectNoMoreDB(t, suite)
	})
}

// A re-key wrapped for a public key that has since been replaced is skipped and its row stays flagged.
func TestEncryptionHandler_SubmitRekeys_ReplacedPublicKey_Refused(t *testing.T) {
	// The client wrapped for the key it fetched earlier ("pub-old"); the user has since rotated.
	cases := map[string]string{
		"different key": "pub-old",
		"no key sent":   "",
	}
	for name, sent := range cases {
		t.Run(name, func(t *testing.T) {
			suite := setupEncryptionTestSuite(t)
			suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
				WithArgs("user-123").
				WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}).
					AddRow("secret-1", "rotated-user", "pub-old", "caller-dek", "group-1", "Group 1", nil))
			expectSecretScopeLookup(suite.secretMock, []string{"secret-1"}, []string{"group-1"})
			suite.keyMock.ExpectBegin()
			expectGroupLocks(suite.keyMock, "group-1")
			expectRecipientLocks(suite.keyMock, []string{"rotated-user", "user-123"}, map[string]string{"rotated-user": "pub-new"})
			suite.keyMock.ExpectCommit() // no UPDATE: the row stays flagged

			body := jsonBody(t, models.SubmitRekeysRequest{Rekeys: []models.RekeyEntry{
				{SecretID: "secret-1", TargetUserID: "rotated-user", WrappedDEK: generateTestWrappedDEK(), TargetPublicKey: sent},
			}})
			rec := httptest.NewRecorder()
			suite.handler.SubmitRekeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", body, testClaims()))

			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if n, _ := parseResponseBody(t, rec)["rekeyed"].(float64); n != 0 {
				t.Errorf("expected rekeyed=0, got %v", n)
			}
			expectNoMoreDB(t, suite)
		})
	}
}

func TestEncryptionHandler_SubmitGroupRotation_ReplacedPublicKey_Refused(t *testing.T) {
	cases := map[string]map[string]string{
		"different key": {"user-123": "pub-user-123", "other-user": "pub-old"},
		"key missing":   {"user-123": "pub-user-123"},
		"no keys sent":  nil,
	}
	for name, sent := range cases {
		t.Run(name, func(t *testing.T) {
			suite := setupEncryptionTestSuite(t)
			expectRotationLookup(suite.secretMock, "secret-1", "group-1", 1, []string{"other-user", "user-123"})
			suite.secretMock.ExpectBegin()
			expectRotationLocks(suite.secretMock, "secret-1", "group-1", 1, []string{"other-user", "user-123"}, map[string]string{"user-123": "pub-user-123", "other-user": "pub-new"}, []string{"other-user", "user-123"})
			suite.secretMock.ExpectRollback() // nothing is written

			body := jsonBody(t, models.SubmitGroupRotationRequest{
				SecretID: "secret-1", EncryptedPayload: "p", EncryptionIV: "iv",
				WrappedKeys: []models.WrappedKeyEntry{
					{UserID: "user-123", WrappedDEK: generateTestWrappedDEK()},
					{UserID: "other-user", WrappedDEK: generateTestWrappedDEK()},
				},
				RecipientPublicKeys: sent,
			})
			rec := httptest.NewRecorder()
			suite.handler.SubmitGroupRotation(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", body, testClaims()))

			requireErrorCode(t, rec, http.StatusConflict, "recipient_keys_changed")
			expectNoMoreDB(t, suite)
		})
	}
}

// --- change-password ---

func setupChangePasswordHandler(t *testing.T) (*AuthHandler, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db := &database.DB{DB: sqlDB}
	handler := NewAuthHandlerWithEmailService(
		db, database.NewUserRepository(db), nil, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", database.NewEncryptionKeyRepository(db),
	)
	return handler, mock
}

func changePasswordRequest(t *testing.T, current string, backup interface{}) *http.Request {
	body := map[string]interface{}{"current_password": current, "new_password": "brand-new-password-1"}
	if backup != nil {
		body["key_backup"] = backup
	}
	return authenticatedRequest(http.MethodPost, "/api/v1/auth/change-password", jsonBody(t, body), testClaims())
}

func keyBackupBody(previous string) map[string]string {
	return map[string]string{
		"wrapped_private_key": "new-wrapped", "key_salt": "new-salt", "key_iv": "new-iv", "previous_wrapped_private_key": previous,
	}
}

func TestAuthHandler_ChangePassword_Atomic_Success(t *testing.T) {
	handler, mock := setupChangePasswordHandler(t)
	mock.ExpectBegin()
	expectKeyWriteLock(mock)
	expectKeyRowLock(mock, "pub", "old-wrapped")
	mock.ExpectExec("UPDATE users SET password_hash").WillReturnResult(sqlmock.NewResult(0, 1))
	// Only the backup columns change; the public key is never written.
	mock.ExpectExec(`UPDATE user_encryption_keys\s+SET wrapped_private_key = \?, key_salt = \?, key_iv = \?\s+WHERE user_id = \?`).
		WithArgs("new-wrapped", "new-salt", "new-iv", "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE users SET token_invalidated_at").WithArgs("user-123").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	rec := httptest.NewRecorder()
	handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, keyBackupBody("old-wrapped")))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet expectations: %v", err)
	}
}

func TestAuthHandler_ChangePassword_Atomic_NoKeysNoBackup(t *testing.T) {
	handler, mock := setupChangePasswordHandler(t)
	mock.ExpectBegin()
	expectKeyWriteLock(mock)
	mock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at\\s+FROM user_encryption_keys\\s+WHERE user_id = \\?\\s+FOR UPDATE").
		WithArgs("user-123").
		WillReturnError(sql.ErrNoRows)
	mock.ExpectExec("UPDATE users SET password_hash").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE users SET token_invalidated_at").WithArgs("user-123").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	rec := httptest.NewRecorder()
	handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet expectations: %v", err)
	}
}

// Every refusal rolls back before the password or the backup is written.
func TestAuthHandler_ChangePassword_Atomic_Refusals_ChangeNothing(t *testing.T) {
	keyRowQuery := "SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at\\s+FROM user_encryption_keys\\s+WHERE user_id = \\?\\s+FOR UPDATE"

	t.Run("wrong password", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		mock.ExpectBegin()
		expectKeyWriteLock(mock)
		mock.ExpectRollback()

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, changePasswordRequest(t, "not-the-password", keyBackupBody("old-wrapped")))

		requireErrorCode(t, rec, http.StatusUnauthorized, "invalid_password")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
	t.Run("stale backup", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		mock.ExpectBegin()
		expectKeyWriteLock(mock)
		expectKeyRowLock(mock, "pub", "current-wrapped")
		mock.ExpectRollback()

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, keyBackupBody("stale-wrapped")))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
	t.Run("keys exist but no backup sent", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		mock.ExpectBegin()
		expectKeyWriteLock(mock)
		expectKeyRowLock(mock, "pub", "current-wrapped")
		mock.ExpectRollback()

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, nil))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_required")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
	t.Run("backup sent but no keys", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		mock.ExpectBegin()
		expectKeyWriteLock(mock)
		mock.ExpectQuery(keyRowQuery).WithArgs("user-123").WillReturnError(sql.ErrNoRows)
		mock.ExpectRollback()

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, keyBackupBody("old-wrapped")))

		requireErrorCode(t, rec, http.StatusConflict, "key_backup_changed")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
	t.Run("backup write fails", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		mock.ExpectBegin()
		expectKeyWriteLock(mock)
		expectKeyRowLock(mock, "pub", "old-wrapped")
		mock.ExpectExec("UPDATE users SET password_hash").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("UPDATE user_encryption_keys").WillReturnError(sql.ErrConnDone)
		mock.ExpectRollback() // the password update is rolled back with it

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, keyBackupBody("old-wrapped")))

		requireErrorCode(t, rec, http.StatusInternalServerError, "internal_error")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
	t.Run("token invalidation fails", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		mock.ExpectBegin()
		expectKeyWriteLock(mock)
		expectKeyRowLock(mock, "pub", "old-wrapped")
		mock.ExpectExec("UPDATE users SET password_hash").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("UPDATE user_encryption_keys").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec("UPDATE users SET token_invalidated_at").WillReturnError(sql.ErrConnDone)
		mock.ExpectRollback()

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, changePasswordRequest(t, testKeyPassword, keyBackupBody("old-wrapped")))

		requireErrorCode(t, rec, http.StatusInternalServerError, "internal_error")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
	t.Run("mismatched account header", func(t *testing.T) {
		handler, mock := setupChangePasswordHandler(t)
		req := changePasswordRequest(t, testKeyPassword, keyBackupBody("old-wrapped"))
		req.Header.Set("X-Expected-User-ID", "someone-else")

		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, req)

		requireErrorCode(t, rec, http.StatusConflict, "account_changed")
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet expectations: %v", err)
		}
	})
}
