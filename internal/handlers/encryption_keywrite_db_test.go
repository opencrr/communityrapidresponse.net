package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// keyWriteDBUser creates a user whose password is testKeyPassword.
func keyWriteDBUser(t *testing.T, db *database.DB, suffix string) *models.User {
	t.Helper()
	user := &models.User{
		Username:         "kwtest_" + suffix,
		Email:            "kwtest_" + suffix + "@example.com",
		PasswordHash:     testKeyPasswordHash,
		VerificationTier: models.TierPostcard,
	}
	if err := database.NewUserRepository(db).Create(context.Background(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE user_id = ?", user.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", user.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE user_id = ?", user.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	})
	return user
}

func keyWriteDBEncryptionHandler(db *database.DB) *EncryptionHandler {
	return NewEncryptionHandler(
		db,
		database.NewEncryptionKeyRepository(db),
		database.NewEncryptedSecretRepository(db),
		database.NewRegionRepository(db),
		database.NewSchoolRepository(db),
		database.NewUserRepository(db),
		database.NewGroupRepository(db),
		database.NewSignalGroupRepository(db),
		database.NewConnectionRepository(db),
		database.NewAuditRepository(db),
	)
}

func claimsFor(userID string) *middleware.Claims {
	return &middleware.Claims{UserID: userID, Username: "kw", TokenType: middleware.TokenTypeFull}
}

func storedKey(t *testing.T, db *database.DB, userID string) *models.UserEncryptionKey {
	t.Helper()
	key, err := database.NewEncryptionKeyRepository(db).GetByUserID(context.Background(), userID)
	if err != nil {
		t.Fatalf("get stored key: %v", err)
	}
	return key
}

// Concurrent first uploads leave exactly one intact key: one request wins, the rest get 409.
func TestEncryptionHandler_UploadKeys_ConcurrentFirstUploads_OneKeySurvives(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "concurrent_upload")
	handler := keyWriteDBEncryptionHandler(db)

	const attempts = 6
	publicKeys := make([]string, attempts)
	for i := range publicKeys {
		publicKeys[i] = generateTestRSA2048PublicKey(t)
	}

	statuses := make([]int, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := jsonBody(t, models.CreateEncryptionKeyRequest{
				PublicKey: publicKeys[i], WrappedPrivateKey: "wrapped-" + publicKeys[i][:8], KeySalt: "salt", KeyIV: "iv", CurrentPassword: testKeyPassword,
			})
			rec := httptest.NewRecorder()
			handler.UploadKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", body, claimsFor(user.ID)))
			statuses[i] = rec.Code
		}(i)
	}
	wg.Wait()

	winner := -1
	for i, code := range statuses {
		switch code {
		case http.StatusCreated:
			if winner != -1 {
				t.Fatalf("more than one upload succeeded: %v", statuses)
			}
			winner = i
		case http.StatusConflict:
		default:
			t.Fatalf("unexpected status %d: %v", code, statuses)
		}
	}
	if winner == -1 {
		t.Fatalf("no upload succeeded: %v", statuses)
	}

	key := storedKey(t, db, user.ID)
	if key.PublicKey != publicKeys[winner] || key.WrappedPrivateKey != "wrapped-"+publicKeys[winner][:8] {
		t.Errorf("stored key does not belong to the winning upload %d", winner)
	}
}

// Of two concurrent password changes, one succeeds, and its password opens the stored backup.
func TestAuthHandler_ChangePassword_Concurrent_OneWinsAndMatchesBackup(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "concurrent_pw")
	keyRepo := database.NewEncryptionKeyRepository(db)
	original := &models.UserEncryptionKey{
		UserID: user.ID, PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "wrapped-original", KeySalt: "salt0", KeyIV: "iv0",
	}
	if err := keyRepo.Create(context.Background(), original); err != nil {
		t.Fatalf("create key: %v", err)
	}
	handler := NewAuthHandlerWithEmailService(
		db, database.NewUserRepository(db), nil, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", keyRepo,
	)

	passwords := []string{"first-new-password-1", "second-new-password-2"}
	statuses := make([]int, len(passwords))
	var wg sync.WaitGroup
	for i, pw := range passwords {
		wg.Add(1)
		go func(i int, pw string) {
			defer wg.Done()
			body := jsonBody(t, map[string]interface{}{
				"current_password": testKeyPassword,
				"new_password":     pw,
				"key_backup": map[string]string{
					"wrapped_private_key": "wrapped-for-" + pw, "key_salt": "salt-" + pw[:6], "key_iv": "iv-" + pw[:6],
					"previous_wrapped_private_key": "wrapped-original",
				},
			})
			rec := httptest.NewRecorder()
			handler.ChangePassword(rec, authenticatedRequest(http.MethodPost, "/api/v1/auth/change-password", body, claimsFor(user.ID)))
			statuses[i] = rec.Code
		}(i, pw)
	}
	wg.Wait()

	winner := -1
	for i, code := range statuses {
		if code == http.StatusOK {
			if winner != -1 {
				t.Fatalf("both changes succeeded: %v", statuses)
			}
			winner = i
		} else if code != http.StatusUnauthorized && code != http.StatusConflict {
			t.Fatalf("unexpected status %d: %v", code, statuses)
		}
	}
	if winner == -1 {
		t.Fatalf("no change succeeded: %v", statuses)
	}

	var hash string
	if err := db.QueryRowContext(context.Background(), "SELECT password_hash FROM users WHERE id = ?", user.ID).Scan(&hash); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(passwords[winner])) != nil {
		t.Errorf("stored password is not the winner's")
	}
	key := storedKey(t, db, user.ID)
	if key.WrappedPrivateKey != "wrapped-for-"+passwords[winner] {
		t.Errorf("stored backup %q is not wrapped with the winner's password", key.WrappedPrivateKey)
	}
	if key.PublicKey != original.PublicKey {
		t.Errorf("public key changed during a password change")
	}
}

// After a lost success response the new password is the stored one and the backup was re-wrapped
// with it; a retry with the old password is refused.
func TestAuthHandler_ChangePassword_LostResponse_NewPasswordOpensBackup(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	user := keyWriteDBUser(t, db, "lost_response")
	keyRepo := database.NewEncryptionKeyRepository(db)
	publicKey := generateTestRSA2048PublicKey(t)
	if err := keyRepo.Create(context.Background(), &models.UserEncryptionKey{
		UserID: user.ID, PublicKey: publicKey, WrappedPrivateKey: "wrapped-old", KeySalt: "salt-old", KeyIV: "iv-old",
	}); err != nil {
		t.Fatalf("create key: %v", err)
	}
	handler := NewAuthHandlerWithEmailService(
		db, database.NewUserRepository(db), nil, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", keyRepo,
	)

	send := func(current string) int {
		body := jsonBody(t, map[string]interface{}{
			"current_password": current,
			"new_password":     "lost-response-new-pw-1",
			"key_backup": map[string]string{
				"wrapped_private_key": "wrapped-new", "key_salt": "salt-new", "key_iv": "iv-new", "previous_wrapped_private_key": "wrapped-old",
			},
		})
		rec := httptest.NewRecorder()
		handler.ChangePassword(rec, authenticatedRequest(http.MethodPost, "/api/v1/auth/change-password", body, claimsFor(user.ID)))
		return rec.Code
	}

	if code := send(testKeyPassword); code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	// The client never saw the response and retries with what it still believes is the password.
	if code := send(testKeyPassword); code != http.StatusUnauthorized {
		t.Errorf("retry with the old password: expected 401, got %d", code)
	}

	var hash string
	if err := db.QueryRowContext(context.Background(), "SELECT password_hash FROM users WHERE id = ?", user.ID).Scan(&hash); err != nil {
		t.Fatalf("read hash: %v", err)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("lost-response-new-pw-1")) != nil {
		t.Errorf("new password does not match the stored hash")
	}
	key := storedKey(t, db, user.ID)
	if key.WrappedPrivateKey != "wrapped-new" || key.KeySalt != "salt-new" || key.KeyIV != "iv-new" {
		t.Errorf("backup was not re-wrapped with the new password: %+v", key)
	}
	if key.PublicKey != publicKey {
		t.Errorf("public key changed during a password change")
	}
}

// A rotation replaces the rotating user's key and flags their rows only; other members' wrapped
// DEKs and flags are untouched.
func TestEncryptionHandler_RotateKeys_OtherMembersUnchanged(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	ctx := context.Background()
	rotating := keyWriteDBUser(t, db, "rot_self")
	other := keyWriteDBUser(t, db, "rot_other")
	region := encCreateRegion(t, db, rotating.ID, "Rotate Others Region")
	group := encCreateSignalGroup(t, db, region.ID, rotating.ID)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
	})

	keyRepo := database.NewEncryptionKeyRepository(db)
	oldPublic := generateTestRSA2048PublicKey(t)
	for id, pub := range map[string]string{rotating.ID: oldPublic, other.ID: generateTestRSA2048PublicKey(t)} {
		if err := keyRepo.Create(ctx, &models.UserEncryptionKey{UserID: id, PublicKey: pub, WrappedPrivateKey: "wrapped-" + id[:6], KeySalt: "salt", KeyIV: "iv"}); err != nil {
			t.Fatalf("create key: %v", err)
		}
	}
	secret := &models.EncryptedSecret{
		SecretType: models.SecretTypeSignalInvite, SignalGroupID: strPtr(group.ID),
		EncryptedPayload: "payload", EncryptionIV: "iv_test", UpdatedBy: rotating.ID,
	}
	if err := database.NewEncryptedSecretRepository(db).Create(ctx, secret, []models.WrappedKeyEntry{
		{UserID: rotating.ID, WrappedDEK: "dek_rotating"}, {UserID: other.ID, WrappedDEK: "dek_other"},
	}); err != nil {
		t.Fatalf("create secret: %v", err)
	}

	newPublic := generateTestRSA2048PublicKey(t)
	body := jsonBody(t, models.RotateEncryptionKeyRequest{
		PublicKey: newPublic, WrappedPrivateKey: "rotated-wrapped", KeySalt: "salt2", KeyIV: "iv2",
		CurrentPassword: testKeyPassword, PreviousPublicKey: oldPublic, PreviousWrappedPrivateKey: "wrapped-" + rotating.ID[:6],
	})
	handler := keyWriteDBEncryptionHandler(db)
	rec := httptest.NewRecorder()
	handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", body, claimsFor(rotating.ID)))
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	if got := storedKey(t, db, rotating.ID).PublicKey; got != newPublic {
		t.Errorf("rotating user's public key was not replaced")
	}
	flags := map[string]bool{}
	deks := map[string]string{}
	rows, err := db.QueryContext(ctx, "SELECT user_id, rekey_needed, wrapped_dek FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
	if err != nil {
		t.Fatalf("read rows: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var uid, dek string
		var flagged bool
		if err := rows.Scan(&uid, &flagged, &dek); err != nil {
			t.Fatalf("scan: %v", err)
		}
		flags[uid], deks[uid] = flagged, dek
	}
	if !flags[rotating.ID] {
		t.Errorf("rotating user's row was not flagged")
	}
	if flags[other.ID] || deks[other.ID] != "dek_other" {
		t.Errorf("other member's row changed: flagged=%v dek=%q", flags[other.ID], deks[other.ID])
	}

	// Repeating the same rotate (its previous values are now stale) changes nothing further.
	rec = httptest.NewRecorder()
	handler.RotateKeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", body, claimsFor(rotating.ID)))
	if rec.Code != http.StatusConflict {
		t.Errorf("repeat rotate: expected 409, got %d", rec.Code)
	}
	if got := storedKey(t, db, rotating.ID).PublicKey; got != newPublic {
		t.Errorf("repeat rotate replaced the new key")
	}
}
