package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// createTrustedChat posts a trusted-tier chat for the owner group with the given recipient keys.
func createTrustedChat(t *testing.T, suite *GroupTestSuite, groupID string, user *models.User, recipientKeys map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	payload := "encrypted_payload_data"
	iv := "encryption_iv_data"
	body := models.CreateGroupSignalGroupRequest{
		GroupName:           "Trusted Chat",
		AccessTier:          "trusted",
		EncryptedPayload:    &payload,
		EncryptionIV:        &iv,
		WrappedKeys:         []models.WrappedKeyEntry{{UserID: user.ID, WrappedDEK: generateTestWrappedDEK()}},
		RecipientPublicKeys: recipientKeys,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(user)))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)
	return rec
}

func countOwnerGroupChats(t *testing.T, suite *GroupTestSuite, groupID string) (chats, secrets int) {
	t.Helper()
	ctx := context.Background()
	if err := suite.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM signal_groups WHERE owner_group_id = ?", groupID).Scan(&chats); err != nil {
		t.Fatalf("count chats: %v", err)
	}
	if err := suite.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secrets WHERE signal_group_id IN (SELECT id FROM signal_groups WHERE owner_group_id = ?)", groupID).Scan(&secrets); err != nil {
		t.Fatalf("count secrets: %v", err)
	}
	return chats, secrets
}

// If a recipient rotates between the key fetch and chat creation, creation returns 409 and stores
// nothing; resubmitting with the new key succeeds, and a later rotation flags the new row.
func TestGroupHandler_CreateSignalGroup_RecipientKeysChanged(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_keys_changed", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGKeysChangedRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)
	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	keyRepo := database.NewEncryptionKeyRepository(suite.db)
	fetchedKey := generateTestRSA2048PublicKey(t)
	if err := keyRepo.Create(ctx, &models.UserEncryptionKey{UserID: user.ID, PublicKey: fetchedKey, WrappedPrivateKey: "wrapped-1", KeySalt: "salt", KeyIV: "iv"}); err != nil {
		t.Fatalf("store key: %v", err)
	}

	// The recipient rotates after the client fetched the key.
	rotatedKey := generateTestRSA2048PublicKey(t)
	if err := keyRepo.Create(ctx, &models.UserEncryptionKey{UserID: user.ID, PublicKey: rotatedKey, WrappedPrivateKey: "wrapped-2", KeySalt: "salt", KeyIV: "iv"}); err != nil {
		t.Fatalf("rotate key: %v", err)
	}

	rec := createTrustedChat(t, suite, groupID, user, map[string]string{user.ID: fetchedKey})
	requireErrorCode(t, rec, http.StatusConflict, "recipient_keys_changed")
	if chats, secrets := countOwnerGroupChats(t, suite, groupID); chats != 0 || secrets != 0 {
		t.Fatalf("a refused creation stored rows: chats=%d secrets=%d", chats, secrets)
	}

	// No recipient_public_keys at all is the same refusal.
	rec = createTrustedChat(t, suite, groupID, user, nil)
	requireErrorCode(t, rec, http.StatusConflict, "recipient_keys_changed")
	if chats, secrets := countOwnerGroupChats(t, suite, groupID); chats != 0 || secrets != 0 {
		t.Fatalf("a refused creation stored rows: chats=%d secrets=%d", chats, secrets)
	}

	rec = createTrustedChat(t, suite, groupID, user, map[string]string{user.ID: rotatedKey})
	if rec.Code != http.StatusCreated {
		t.Fatalf("resubmit with the new key: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if chats, secrets := countOwnerGroupChats(t, suite, groupID); chats != 1 || secrets != 1 {
		t.Fatalf("expected one chat and one secret, got chats=%d secrets=%d", chats, secrets)
	}

	// A rotation after creation flags the new row.
	handler := keyWriteDBEncryptionHandler(suite.db)
	if _, err := suite.db.ExecContext(ctx, "UPDATE users SET password_hash = ? WHERE id = ?", testKeyPasswordHash, user.ID); err != nil {
		t.Fatalf("set password hash: %v", err)
	}
	body, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "wrapped-3", KeySalt: "salt", KeyIV: "iv",
		CurrentPassword: testKeyPassword, PreviousPublicKey: rotatedKey, PreviousWrappedPrivateKey: "wrapped-2",
	})
	rotateRec := httptest.NewRecorder()
	handler.RotateKeys(rotateRec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", body, suite.claimsForUser(user)))
	if rotateRec.Code != http.StatusOK {
		t.Fatalf("rotate: expected 200, got %d: %s", rotateRec.Code, rotateRec.Body.String())
	}
	var flagged int
	if err := suite.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ? AND rekey_needed = TRUE", user.ID).Scan(&flagged); err != nil {
		t.Fatalf("count flagged: %v", err)
	}
	if flagged != 1 {
		t.Errorf("expected the new chat's row to be flagged, got %d flagged rows", flagged)
	}
}
