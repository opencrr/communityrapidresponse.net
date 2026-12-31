package database

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// --- Test helpers for encryption repo tests ---

// encGenerateTestRSA2048PublicKey generates a valid RSA-2048 public key in PKIX/SPKI format, base64-encoded
func encGenerateTestRSA2048PublicKey(t *testing.T) string {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate RSA key: %v", err)
	}
	publicKeyDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		t.Fatalf("failed to marshal public key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(publicKeyDER)
}

// encCreateUser creates a test user and returns it. Caller must cleanup.
func encCreateUser(t *testing.T, db *DB, suffix string) *models.User {
	t.Helper()
	repo := NewUserRepository(db)
	ctx := context.Background()

	user := &models.User{
		Username:         "enctest_" + suffix,
		Email:            "enctest_" + suffix + "@example.com",
		PasswordHash:     "hash",
		VerificationTier: models.TierPostcard,
	}
	if err := repo.Create(ctx, user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	return user
}

// encCreateRegion creates a test region and returns it. Caller must cleanup.
func encCreateRegion(t *testing.T, db *DB, createdBy string, name string) *models.GeographicRegion {
	t.Helper()
	repo := NewRegionRepository(db)
	ctx := context.Background()

	region := &models.GeographicRegion{
		Name:       name,
		RegionType: models.RegionTypeCity,
		CreatedBy:  strPtr(createdBy),
	}
	geoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.7],[-122.4,37.7],[-122.4,37.8],[-122.5,37.8],[-122.5,37.7]]]}`
	if err := repo.Create(ctx, region, geoJSON); err != nil {
		t.Fatalf("Failed to create test region: %v", err)
	}
	return region
}

// encCreateSignalGroup creates a member-tier signal group owned by a new group, whose only member
// is createdBy, an admin. The region is unused: chats owned by a region have no recipients.
// Other users that must hold keys are added with encAddMembers. Caller must cleanup the signal group.
func encCreateSignalGroup(t *testing.T, db *DB, _ string, createdBy string) *models.SignalGroup {
	t.Helper()
	repo := NewSignalGroupRepository(db)
	ctx := context.Background()

	ownerID := encCreateOwnerGroup(t, db, createdBy)

	group := &models.SignalGroup{
		OwnerGroupID: strPtr(ownerID),
		GroupName:    "Test Signal Group " + uuid.New().String()[:8],
		CreatedBy:    strPtr(createdBy),
		AccessTier:   models.AccessTierMember,
	}
	if err := repo.Create(ctx, group); err != nil {
		t.Fatalf("Failed to create test signal group: %v", err)
	}
	return group
}

// encCreateOwnerGroup creates a group whose only member is admin, an admin, and returns its ID.
func encCreateOwnerGroup(t *testing.T, db *DB, admin string) string {
	t.Helper()
	ctx := context.Background()
	ownerID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, ?)", ownerID, "enc_"+ownerID[:8]); err != nil {
		t.Fatalf("Failed to create owner group: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", ownerID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", ownerID)
	})
	encAddGroupMember(t, db, ownerID, admin, true)
	return ownerID
}

// encAddMembers adds non-admin members to the group that owns the signal group.
func encAddMembers(t *testing.T, db *DB, sg *models.SignalGroup, userIDs ...string) {
	t.Helper()
	for _, id := range userIDs {
		encAddGroupMember(t, db, *sg.OwnerGroupID, id, false)
	}
}

// encCreateSecret creates an encrypted secret for a signal group with wrapped keys.
func encCreateSecret(t *testing.T, db *DB, groupID, userID string) *models.EncryptedSecret {
	t.Helper()
	repo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(groupID),
		EncryptedPayload: "encrypted_payload_test",
		EncryptionIV:     "test_iv_12345678",
		UpdatedBy:        userID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: userID, WrappedDEK: "wrapped_dek_for_" + userID},
	}
	if err := repo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create test encrypted secret: %v", err)
	}
	return secret
}

// encCreateGroup creates a test group and returns it. Caller must cleanup.
func encCreateGroup(t *testing.T, db *DB, createdBy string) *models.Group {
	t.Helper()
	repo := NewGroupRepository(db)
	ctx := context.Background()

	req := &models.CreateGroupRequest{
		Name: "Test Group " + uuid.New().String()[:8],
	}
	group, err := repo.Create(ctx, req, createdBy)
	if err != nil {
		t.Fatalf("Failed to create test group: %v", err)
	}
	return group
}

// encAddGroupMember adds a user to a group and returns the membership ID. Caller must cleanup.
func encAddGroupMember(t *testing.T, db *DB, groupID, userID string, isAdmin bool) string {
	t.Helper()
	ctx := context.Background()
	memberID := uuid.New().String()
	now := time.Now().UTC()

	query := `
		INSERT INTO group_members (id, group_id, user_id, is_admin, joined_at)
		VALUES (?, ?, ?, ?, ?)
	`
	_, err := db.ExecContext(ctx, query, memberID, groupID, userID, isAdmin, now)
	if err != nil {
		t.Fatalf("Failed to add group member: %v", err)
	}
	return memberID
}

// --- EncryptionKeyRepository tests ---

func TestEncryptionKeyRepository_CreateAndGetByUserID(t *testing.T) {
	db := testDB(t)
	repo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "ek_create")
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", user.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	t.Run("creates and retrieves encryption key", func(t *testing.T) {
		key := &models.UserEncryptionKey{
			UserID:            user.ID,
			PublicKey:         "test_public_key",
			WrappedPrivateKey: "test_wrapped_private_key",
			KeySalt:           "test_salt_123456789012",
			KeyIV:             "test_iv_12345678",
		}

		if err := repo.Create(ctx, key); err != nil {
			t.Fatalf("Failed to create encryption key: %v", err)
		}
		if key.CreatedAt.IsZero() {
			t.Error("Expected CreatedAt to be set")
		}
		if key.RotatedAt.IsZero() {
			t.Error("Expected RotatedAt to be set")
		}

		retrieved, err := repo.GetByUserID(ctx, user.ID)
		if err != nil {
			t.Fatalf("Failed to get encryption key: %v", err)
		}
		if retrieved.PublicKey != "test_public_key" {
			t.Errorf("Expected public key 'test_public_key', got '%s'", retrieved.PublicKey)
		}
		if retrieved.WrappedPrivateKey != "test_wrapped_private_key" {
			t.Errorf("Expected wrapped private key 'test_wrapped_private_key', got '%s'", retrieved.WrappedPrivateKey)
		}
		if retrieved.KeySalt != "test_salt_123456789012" {
			t.Errorf("Expected key salt 'test_salt_123456789012', got '%s'", retrieved.KeySalt)
		}
	})

	t.Run("upserts on duplicate user_id", func(t *testing.T) {
		key := &models.UserEncryptionKey{
			UserID:            user.ID,
			PublicKey:         "updated_public_key",
			WrappedPrivateKey: "updated_wrapped_key",
			KeySalt:           "updated_salt_12345678",
			KeyIV:             "updated_iv_1234",
		}

		if err := repo.Create(ctx, key); err != nil {
			t.Fatalf("Failed to upsert encryption key: %v", err)
		}

		retrieved, err := repo.GetByUserID(ctx, user.ID)
		if err != nil {
			t.Fatalf("Failed to get upserted key: %v", err)
		}
		if retrieved.PublicKey != "updated_public_key" {
			t.Errorf("Expected upserted public key 'updated_public_key', got '%s'", retrieved.PublicKey)
		}
	})
}

func TestEncryptionKeyRepository_GetByUserID_NotFound(t *testing.T) {
	db := testDB(t)
	repo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	_, err := repo.GetByUserID(ctx, "nonexistent-user-id")
	if err != ErrEncryptionKeyNotFound {
		t.Errorf("Expected ErrEncryptionKeyNotFound, got %v", err)
	}
}

func TestEncryptionKeyRepository_GetPublicKeysByUserIDs(t *testing.T) {
	db := testDB(t)
	repo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "ek_pubkeys1")
	user2 := encCreateUser(t, db, "ek_pubkeys2")
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	_ = repo.Create(ctx, &models.UserEncryptionKey{
		UserID: user1.ID, PublicKey: "pub1", WrappedPrivateKey: "priv1", KeySalt: "salt1_12345678901234", KeyIV: "iv1_123456789012",
	})
	_ = repo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: "pub2", WrappedPrivateKey: "priv2", KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	t.Run("returns keys for multiple users", func(t *testing.T) {
		keys, err := repo.GetPublicKeysByUserIDs(ctx, []string{user1.ID, user2.ID})
		if err != nil {
			t.Fatalf("Failed to get public keys: %v", err)
		}
		if len(keys) != 2 {
			t.Fatalf("Expected 2 keys, got %d", len(keys))
		}
	})

	t.Run("returns empty slice for empty input", func(t *testing.T) {
		keys, err := repo.GetPublicKeysByUserIDs(ctx, []string{})
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if len(keys) != 0 {
			t.Errorf("Expected 0 keys, got %d", len(keys))
		}
	})

	t.Run("returns empty slice for nonexistent users", func(t *testing.T) {
		keys, err := repo.GetPublicKeysByUserIDs(ctx, []string{"nonexistent1", "nonexistent2"})
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if len(keys) != 0 {
			t.Errorf("Expected 0 keys, got %d", len(keys))
		}
	})
}

func TestEncryptionKeyRepository_Update(t *testing.T) {
	db := testDB(t)
	repo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "ek_update")
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", user.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	_ = repo.Create(ctx, &models.UserEncryptionKey{
		UserID: user.ID, PublicKey: "orig_pub", WrappedPrivateKey: "orig_priv",
		KeySalt: "orig_salt_1234567890", KeyIV: "orig_iv_12345678",
	})

	t.Run("updates wrapped private key", func(t *testing.T) {
		err := repo.Update(ctx, user.ID, "new_wrapped_key", "new_salt_12345678901", "new_iv_123456789")
		if err != nil {
			t.Fatalf("Failed to update: %v", err)
		}

		retrieved, err := repo.GetByUserID(ctx, user.ID)
		if err != nil {
			t.Fatalf("Failed to get updated key: %v", err)
		}
		if retrieved.WrappedPrivateKey != "new_wrapped_key" {
			t.Errorf("Expected 'new_wrapped_key', got '%s'", retrieved.WrappedPrivateKey)
		}
		// Public key should be unchanged
		if retrieved.PublicKey != "orig_pub" {
			t.Errorf("Public key should not change, got '%s'", retrieved.PublicKey)
		}
	})

	t.Run("returns error for nonexistent user", func(t *testing.T) {
		err := repo.Update(ctx, "nonexistent", "key", "salt", "iv")
		if err != ErrEncryptionKeyNotFound {
			t.Errorf("Expected ErrEncryptionKeyNotFound, got %v", err)
		}
	})
}

func TestEncryptionKeyRepository_GetPublicKeysForRegion(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	regionRepo := NewRegionRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "ek_region1")
	user2 := encCreateUser(t, db, "ek_region2")
	region := encCreateRegion(t, db, user1.ID, "Enc Key Region Test")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Add both users to region
	_ = regionRepo.AddUserToRegion(ctx, user1.ID, region.ID, true)
	_ = regionRepo.AddUserToRegion(ctx, user2.ID, region.ID, false)

	// Mark users as vouch-verified (required by GetPublicKeysForRegion filter)
	_, _ = db.ExecContext(ctx, "UPDATE users SET vouch_verified = TRUE WHERE id IN (?, ?)", user1.ID, user2.ID)

	// Create encryption keys for both
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user1.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv1",
		KeySalt: "salt1_12345678901234", KeyIV: "iv1_123456789012",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	keys, err := ekRepo.GetPublicKeysForRegion(ctx, region.ID)
	if err != nil {
		t.Fatalf("Failed to get keys for region: %v", err)
	}
	if len(keys) != 2 {
		t.Errorf("Expected 2 keys, got %d", len(keys))
	}
}

// TestEncryptionKeyRepository_GetPublicKeysForRegion_ExcludesSuperuser verifies
// superusers are never included in wrapped-DEK recipient lists (issue #8).
func TestEncryptionKeyRepository_GetPublicKeysForRegion_ExcludesSuperuser(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	regionRepo := NewRegionRepository(db)
	ctx := context.Background()

	regular := encCreateUser(t, db, "ek_su_regular")
	super := encCreateUser(t, db, "ek_su_super")
	region := encCreateRegion(t, db, regular.ID, "Enc Key Superuser Region")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", regular.ID, super.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", regular.ID, super.ID)
	}()

	_ = regionRepo.AddUserToRegion(ctx, regular.ID, region.ID, false)
	_ = regionRepo.AddUserToRegion(ctx, super.ID, region.ID, true)
	// Both vouch-verified; mark one as superuser.
	_, _ = db.ExecContext(ctx, "UPDATE users SET vouch_verified = TRUE WHERE id IN (?, ?)", regular.ID, super.ID)
	_, _ = db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", super.ID)

	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: regular.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
		KeySalt: "salt_123456789012345", KeyIV: "iv_1234567890123",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: super.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
		KeySalt: "salt_123456789012346", KeyIV: "iv_1234567890124",
	})

	keys, err := ekRepo.GetPublicKeysForRegion(ctx, region.ID)
	if err != nil {
		t.Fatalf("GetPublicKeysForRegion failed: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("expected 1 key (superuser excluded), got %d", len(keys))
	}
	if keys[0].UserID == super.ID {
		t.Error("superuser must be excluded from wrapped-DEK recipient list")
	}
}

func TestEncryptionKeyRepository_GetPublicKeysForGroup(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	creator := encCreateUser(t, db, "group_creator")
	member1 := encCreateUser(t, db, "group_member1")
	member2 := encCreateUser(t, db, "group_member2")
	group := encCreateGroup(t, db, creator.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", creator.ID, member1.ID, member2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", creator.ID, member1.ID, member2.ID)
	}()

	// creator is already a member (admin) via encCreateGroup; only add the non-creator members
	encAddGroupMember(t, db, group.ID, member1.ID, false)
	encAddGroupMember(t, db, group.ID, member2.ID, false)

	// Create encryption keys for all members
	creatorKey := encGenerateTestRSA2048PublicKey(t)
	member1Key := encGenerateTestRSA2048PublicKey(t)
	member2Key := encGenerateTestRSA2048PublicKey(t)

	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: creator.ID, PublicKey: creatorKey, WrappedPrivateKey: "priv_creator",
		KeySalt: "salt_creator_12345", KeyIV: "iv_creator_12345",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: member1.ID, PublicKey: member1Key, WrappedPrivateKey: "priv_member1",
		KeySalt: "salt_member1_12345", KeyIV: "iv_member1_12345",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: member2.ID, PublicKey: member2Key, WrappedPrivateKey: "priv_member2",
		KeySalt: "salt_member2_12345", KeyIV: "iv_member2_12345",
	})

	t.Run("returns keys for all members at tier=member", func(t *testing.T) {
		keys, err := ekRepo.GetPublicKeysForGroup(ctx, group.ID, models.AccessTierMember)
		if err != nil {
			t.Fatalf("GetPublicKeysForGroup failed: %v", err)
		}
		if len(keys) != 3 {
			t.Errorf("expected 3 keys, got %d", len(keys))
		}
		keysByID := make(map[string]string)
		for _, k := range keys {
			keysByID[k.UserID] = k.PublicKey
		}
		if keysByID[creator.ID] != creatorKey {
			t.Error("creator key not found")
		}
		if keysByID[member1.ID] != member1Key {
			t.Error("member1 key not found")
		}
		if keysByID[member2.ID] != member2Key {
			t.Error("member2 key not found")
		}
	})

	t.Run("excludes superusers", func(t *testing.T) {
		// Mark member2 as superuser
		_, _ = db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", member2.ID)

		keys, err := ekRepo.GetPublicKeysForGroup(ctx, group.ID, models.AccessTierMember)
		if err != nil {
			t.Fatalf("GetPublicKeysForGroup failed: %v", err)
		}
		if len(keys) != 2 {
			t.Errorf("expected 2 keys (superuser excluded), got %d", len(keys))
		}
		for _, k := range keys {
			if k.UserID == member2.ID {
				t.Error("superuser must be excluded from wrapped-DEK recipient list")
			}
		}
	})
}

func TestEncryptionKeyRepository_GetPublicKeysForGroup_TrustedTier(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	creator := encCreateUser(t, db, "trusted_creator")
	trusted := encCreateUser(t, db, "trusted_member")
	regular := encCreateUser(t, db, "regular_member")
	group := encCreateGroup(t, db, creator.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", creator.ID, trusted.ID, regular.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", creator.ID, trusted.ID, regular.ID)
	}()

	// creator is already an admin member via encCreateGroup; add trusted and regular members
	_, _ = db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin, trust_level, joined_at) VALUES (?, ?, ?, FALSE, 'trusted', ?)",
		uuid.New().String(), group.ID, trusted.ID, time.Now().UTC())
	encAddGroupMember(t, db, group.ID, regular.ID, false) // regular member

	// Create encryption keys
	creatorKey := encGenerateTestRSA2048PublicKey(t)
	trustedKey := encGenerateTestRSA2048PublicKey(t)
	regularKey := encGenerateTestRSA2048PublicKey(t)

	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: creator.ID, PublicKey: creatorKey, WrappedPrivateKey: "priv",
		KeySalt: "salt_c", KeyIV: "iv_c",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: trusted.ID, PublicKey: trustedKey, WrappedPrivateKey: "priv",
		KeySalt: "salt_t", KeyIV: "iv_t",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: regular.ID, PublicKey: regularKey, WrappedPrivateKey: "priv",
		KeySalt: "salt_r", KeyIV: "iv_r",
	})

	t.Run("trusted tier includes admins and trusted members", func(t *testing.T) {
		keys, err := ekRepo.GetPublicKeysForGroup(ctx, group.ID, models.AccessTierTrusted)
		if err != nil {
			t.Fatalf("GetPublicKeysForGroup failed: %v", err)
		}
		if len(keys) != 2 {
			t.Errorf("expected 2 keys (creator + trusted), got %d", len(keys))
		}
		keysByID := make(map[string]string)
		for _, k := range keys {
			keysByID[k.UserID] = k.PublicKey
		}
		if keysByID[creator.ID] != creatorKey {
			t.Error("creator (admin) key not found")
		}
		if keysByID[trusted.ID] != trustedKey {
			t.Error("trusted member key not found")
		}
		if _, exists := keysByID[regular.ID]; exists {
			t.Error("regular member should not be included at trusted tier")
		}
	})
}

// --- EncryptedSecretRepository tests ---

func TestEncryptedSecretRepository_CreateAndGetBySignalGroupID(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "es_create")
	region := encCreateRegion(t, db, user.ID, "Encrypted Secret Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	t.Run("creates secret and retrieves by signal group ID", func(t *testing.T) {
		secret := &models.EncryptedSecret{
			SecretType:       models.SecretTypeSignalInvite,
			SignalGroupID:    strPtr(group.ID),
			EncryptedPayload: "payload_test",
			EncryptionIV:     "iv_test_12345678",
			UpdatedBy:        user.ID,
		}
		wrappedKeys := []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "wrapped_dek_1"},
		}

		err := secretRepo.Create(ctx, secret, wrappedKeys)
		if err != nil {
			t.Fatalf("Failed to create secret: %v", err)
		}
		if secret.ID == "" {
			t.Error("Expected secret ID to be set")
		}

		retrieved, err := secretRepo.GetBySignalGroupID(ctx, group.ID)
		if err != nil {
			t.Fatalf("Failed to get secret: %v", err)
		}
		if retrieved.EncryptedPayload != "payload_test" {
			t.Errorf("Expected payload 'payload_test', got '%s'", retrieved.EncryptedPayload)
		}
		if string(retrieved.SecretType) != string(models.SecretTypeSignalInvite) {
			t.Errorf("Expected secret type '%s', got '%s'", models.SecretTypeSignalInvite, retrieved.SecretType)
		}
	})
}

func TestEncryptedSecretRepository_GetBySignalGroupID_NotFound(t *testing.T) {
	db := testDB(t)
	repo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	_, err := repo.GetBySignalGroupID(ctx, "nonexistent-group")
	if err != ErrEncryptedSecretNotFound {
		t.Errorf("Expected ErrEncryptedSecretNotFound, got %v", err)
	}
}

func TestEncryptedSecretRepository_GetWrappedDEK(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "es_dek")
	region := encCreateRegion(t, db, user.ID, "DEK Test Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	secret := encCreateSecret(t, db, group.ID, user.ID)

	t.Run("retrieves wrapped DEK for existing user", func(t *testing.T) {
		dek, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user.ID)
		if err != nil {
			t.Fatalf("Failed to get wrapped DEK: %v", err)
		}
		expectedDEK := "wrapped_dek_for_" + user.ID
		if dek != expectedDEK {
			t.Errorf("Expected DEK '%s', got '%s'", expectedDEK, dek)
		}
	})

	t.Run("returns error for nonexistent user", func(t *testing.T) {
		_, err := secretRepo.GetWrappedDEK(ctx, secret.ID, "nonexistent")
		if err != ErrEncryptedSecretNotFound {
			t.Errorf("Expected ErrEncryptedSecretNotFound, got %v", err)
		}
	})
}

func TestEncryptedSecretRepository_UpdatePayloadAndKeys(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_update1")
	user2 := encCreateUser(t, db, "es_update2")
	region := encCreateRegion(t, db, user1.ID, "Update Payload Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	secret := encCreateSecret(t, db, group.ID, user1.ID)

	t.Run("updates payload and replaces keys", func(t *testing.T) {
		newKeys := []models.WrappedKeyEntry{
			{UserID: user1.ID, WrappedDEK: "new_dek_user1"},
			{UserID: user2.ID, WrappedDEK: "new_dek_user2"},
		}

		err := secretRepo.UpdatePayloadAndKeys(ctx, secret.ID, "new_payload", "new_iv_12345678", user2.ID, newKeys)
		if err != nil {
			t.Fatalf("Failed to update: %v", err)
		}

		retrieved, err := secretRepo.GetBySignalGroupID(ctx, group.ID)
		if err != nil {
			t.Fatalf("Failed to get updated secret: %v", err)
		}
		if retrieved.EncryptedPayload != "new_payload" {
			t.Errorf("Expected 'new_payload', got '%s'", retrieved.EncryptedPayload)
		}
		if retrieved.UpdatedBy != user2.ID {
			t.Errorf("Expected updated_by '%s', got '%s'", user2.ID, retrieved.UpdatedBy)
		}

		// Verify new keys
		dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
		if err != nil {
			t.Fatalf("Failed to get user1 DEK: %v", err)
		}
		if dek1 != "new_dek_user1" {
			t.Errorf("Expected 'new_dek_user1', got '%s'", dek1)
		}

		dek2, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2.ID)
		if err != nil {
			t.Fatalf("Failed to get user2 DEK: %v", err)
		}
		if dek2 != "new_dek_user2" {
			t.Errorf("Expected 'new_dek_user2', got '%s'", dek2)
		}
	})
}

func TestEncryptedSecretRepository_FlagRekeyAndGetPendingRekeys(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_rekey1")
	user2 := encCreateUser(t, db, "es_rekey2")
	region := encCreateRegion(t, db, user1.ID, "Rekey Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	encAddMembers(t, db, group, user2.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Create encryption keys for user2 (needed for GetPendingRekeys target_public_key JOIN)
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: "user2_pub_key", WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	// Create secret with keys for both users
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "rekey_payload",
		EncryptionIV:     "rekey_iv_1234567",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_user1"},
		{UserID: user2.ID, WrappedDEK: "dek_user2"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	t.Run("flags rekey and retrieves pending rekeys", func(t *testing.T) {
		// Flag user2 as needing rekey
		err := secretRepo.FlagRekeyForUser(ctx, user2.ID)
		if err != nil {
			t.Fatalf("Failed to flag rekey: %v", err)
		}

		// user1 should see pending rekeys for user2
		rekeys, err := secretRepo.GetPendingRekeys(ctx, user1.ID)
		if err != nil {
			t.Fatalf("Failed to get pending rekeys: %v", err)
		}
		if len(rekeys) != 1 {
			t.Fatalf("Expected 1 pending rekey, got %d", len(rekeys))
		}
		if rekeys[0].TargetUserID != user2.ID {
			t.Errorf("Expected target user '%s', got '%s'", user2.ID, rekeys[0].TargetUserID)
		}
		if rekeys[0].TargetPublicKey != "user2_pub_key" {
			t.Errorf("Expected target public key 'user2_pub_key', got '%s'", rekeys[0].TargetPublicKey)
		}
		if rekeys[0].CallerWrappedDEK != "dek_user1" {
			t.Errorf("Expected caller DEK 'dek_user1', got '%s'", rekeys[0].CallerWrappedDEK)
		}
	})
}

func TestEncryptedSecretRepository_GetPendingRekeys_GroupAndConnectionOwned(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	groupRepo := NewSignalGroupRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_rekey_multi1")
	user2 := encCreateUser(t, db, "es_rekey_multi2")
	region := encCreateRegion(t, db, user1.ID, "Rekey Multi Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	encAddMembers(t, db, group, user2.ID)

	// Create a connection for the connection-owned signal group
	connID := uuid.New().String()
	now := time.Now().UTC()
	_, err := db.ExecContext(ctx, "INSERT INTO connections (id, name, created_at) VALUES (?, NULL, ?)", connID, now)
	if err != nil {
		t.Fatalf("Failed to create connection: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, *group.OwnerGroupID); err != nil {
		t.Fatalf("Failed to add the group to the connection: %v", err)
	}

	// Create a signal group owned by the connection
	connGroup := &models.SignalGroup{
		ConnectionID: strPtr(connID),
		GroupName:    "Test Connection Signal Group",
		CreatedBy:    strPtr(user1.ID),
	}
	if err := groupRepo.Create(ctx, connGroup); err != nil {
		t.Fatalf("Failed to create connection-owned signal group: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", connGroup.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", connGroup.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id IN (?, ?)", group.ID, connGroup.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Create encryption keys for user2 (needed for GetPendingRekeys target_public_key JOIN)
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: "user2_pub_key_multi", WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	// Create group-owned secret with keys for both users
	groupSecret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "group_payload",
		EncryptionIV:     "group_iv_1234567",
		UpdatedBy:        user1.ID,
	}
	groupWrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "group_dek_user1"},
		{UserID: user2.ID, WrappedDEK: "group_dek_user2"},
	}
	if err := secretRepo.Create(ctx, groupSecret, groupWrappedKeys); err != nil {
		t.Fatalf("Failed to create group secret: %v", err)
	}

	// Create connection-owned signal group secret with keys for both users
	connSecret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(connGroup.ID),
		EncryptedPayload: "conn_payload",
		EncryptionIV:     "conn_iv_1234567",
		UpdatedBy:        user1.ID,
	}
	connWrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "conn_dek_user1"},
		{UserID: user2.ID, WrappedDEK: "conn_dek_user2"},
	}
	if err := secretRepo.Create(ctx, connSecret, connWrappedKeys); err != nil {
		t.Fatalf("Failed to create connection secret: %v", err)
	}

	t.Run("GetPendingRekeys returns both group-owned and connection-owned secrets", func(t *testing.T) {
		// Flag user2 as needing rekey for both secrets
		_ = secretRepo.FlagRekeyForUser(ctx, user2.ID)

		// user1 should see pending rekeys for both group and connection secrets
		rekeys, err := secretRepo.GetPendingRekeys(ctx, user1.ID)
		if err != nil {
			t.Fatalf("Failed to get pending rekeys: %v", err)
		}
		if len(rekeys) != 2 {
			t.Fatalf("Expected 2 pending rekeys (1 group + 1 connection), got %d", len(rekeys))
		}

		// Verify we got both secrets
		secretIDs := make(map[string]bool)
		for _, rekey := range rekeys {
			secretIDs[rekey.SecretID] = true
			if rekey.TargetUserID != user2.ID {
				t.Errorf("Expected target user '%s', got '%s'", user2.ID, rekey.TargetUserID)
			}
			if rekey.TargetPublicKey != "user2_pub_key_multi" {
				t.Errorf("Expected target public key 'user2_pub_key_multi', got '%s'", rekey.TargetPublicKey)
			}
		}

		if !secretIDs[groupSecret.ID] {
			t.Error("Expected group-owned secret ID in pending rekeys")
		}
		if !secretIDs[connSecret.ID] {
			t.Error("Expected connection-owned secret ID in pending rekeys")
		}
	})
}

func TestEncryptedSecretRepository_CountPendingForUser(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	channelRepo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_count1")
	user2 := encCreateUser(t, db, "es_count2")
	region := encCreateRegion(t, db, user1.ID, "Count Pending Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	encAddMembers(t, db, group, user2.ID)
	channel := &models.MeshtasticChannel{
		OwnerGroupID: group.OwnerGroupID,
		ChannelName:  "Count Pending Mesh",
		CreatedBy:    strPtr(user1.ID),
	}
	if err := channelRepo.Create(ctx, channel); err != nil {
		t.Fatalf("Failed to create meshtastic channel: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ? OR meshtastic_channel_id = ?", group.ID, channel.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE id = ?", channel.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	signalSecret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "count_payload",
		EncryptionIV:     "count_iv_1234567",
		UpdatedBy:        user1.ID,
	}
	if err := secretRepo.Create(ctx, signalSecret, []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_user1"},
		{UserID: user2.ID, WrappedDEK: "dek_user2"},
	}); err != nil {
		t.Fatalf("Failed to create signal secret: %v", err)
	}
	// user2's Meshtastic row is a placeholder (empty wrapped_dek), as after joining.
	meshSecret := &models.EncryptedSecret{
		SecretType:          models.SecretTypeMeshtasticChannel,
		MeshtasticChannelID: strPtr(channel.ID),
		EncryptedPayload:    "count_mesh_payload",
		EncryptionIV:        "count_mesh_iv_123",
		UpdatedBy:           user1.ID,
	}
	if err := secretRepo.Create(ctx, meshSecret, []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "mesh_dek_user1"},
		{UserID: user2.ID, WrappedDEK: ""},
	}); err != nil {
		t.Fatalf("Failed to create meshtastic secret: %v", err)
	}

	count := func(userID string) int {
		t.Helper()
		n, err := secretRepo.CountPendingForUser(ctx, userID)
		if err != nil {
			t.Fatalf("CountPendingForUser failed: %v", err)
		}
		return n
	}

	if got := count(user1.ID); got != 0 {
		t.Errorf("user1 before rotation: expected 0 pending, got %d", got)
	}
	if got := count(user2.ID); got != 1 {
		t.Errorf("user2 with one placeholder: expected 1 pending, got %d", got)
	}

	// Key rotation flags every row for the user, Signal and Meshtastic alike.
	if err := secretRepo.FlagRekeyForUser(ctx, user1.ID); err != nil {
		t.Fatalf("FlagRekeyForUser failed: %v", err)
	}
	if got := count(user1.ID); got != 2 {
		t.Errorf("user1 after rotation: expected 2 pending, got %d", got)
	}

	// user2 re-wraps for user1. user2's Meshtastic row is a placeholder, so it first becomes usable.
	if _, err := db.ExecContext(ctx,
		"UPDATE encrypted_secret_keys SET wrapped_dek = 'mesh_dek_user2', rekey_needed = FALSE WHERE secret_id = ? AND user_id = ?",
		meshSecret.ID, user2.ID); err != nil {
		t.Fatalf("make user2's Meshtastic key usable: %v", err)
	}

	// Each completed rekey makes one link usable again; the count only reaches zero
	// once every row is re-wrapped.
	if err := secretRepo.SubmitRekey(ctx, signalSecret.ID, user2.ID, user1.ID, "dek_user1_new"); err != nil {
		t.Fatalf("SubmitRekey (signal) failed: %v", err)
	}
	if got := count(user1.ID); got != 1 {
		t.Errorf("user1 after signal rekey: expected 1 pending (meshtastic), got %d", got)
	}
	if err := secretRepo.SubmitRekey(ctx, meshSecret.ID, user2.ID, user1.ID, "mesh_dek_user1_new"); err != nil {
		t.Fatalf("SubmitRekey (meshtastic) failed: %v", err)
	}
	if got := count(user1.ID); got != 0 {
		t.Errorf("user1 after all rekeys: expected 0 pending, got %d", got)
	}
}

func TestEncryptedSecretRepository_GetPendingRekeys_MeshtasticSecrets(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	channelRepo := NewMeshtasticChannelRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_rekey_mesh1")
	user2 := encCreateUser(t, db, "es_rekey_mesh2")
	region := encCreateRegion(t, db, user1.ID, "Rekey Meshtastic Region")

	chanOwner := encCreateOwnerGroup(t, db, user1.ID)
	encAddGroupMember(t, db, chanOwner, user2.ID, false)

	// Create a meshtastic channel
	channel := &models.MeshtasticChannel{
		OwnerGroupID: strPtr(chanOwner),
		ChannelName:  "Test Mesh Channel",
		CreatedBy:    strPtr(user1.ID),
	}
	if err := channelRepo.Create(ctx, channel); err != nil {
		t.Fatalf("Failed to create meshtastic channel: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE meshtastic_channel_id = ?)", channel.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE meshtastic_channel_id = ?", channel.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE id = ?", channel.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Create encryption keys for user2
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: "user2_pub_key_mesh", WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	// Create meshtastic secret with keys for both users
	meshSecret := &models.EncryptedSecret{
		SecretType:          models.SecretTypeMeshtasticChannel,
		MeshtasticChannelID: strPtr(channel.ID),
		EncryptedPayload:    "mesh_payload",
		EncryptionIV:        "mesh_iv_1234567",
		UpdatedBy:           user1.ID,
	}
	meshWrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "mesh_dek_user1"},
		{UserID: user2.ID, WrappedDEK: "mesh_dek_user2"},
	}
	if err := secretRepo.Create(ctx, meshSecret, meshWrappedKeys); err != nil {
		t.Fatalf("Failed to create meshtastic secret: %v", err)
	}

	t.Run("GetPendingRekeys includes meshtastic-scoped secrets", func(t *testing.T) {
		// Flag user2 as needing rekey for the meshtastic secret
		_ = secretRepo.FlagRekeyForUser(ctx, user2.ID)

		// user1 should see the pending rekey for the meshtastic secret
		rekeys, err := secretRepo.GetPendingRekeys(ctx, user1.ID)
		if err != nil {
			t.Fatalf("Failed to get pending rekeys: %v", err)
		}
		if len(rekeys) != 1 {
			t.Fatalf("Expected 1 pending rekey (meshtastic), got %d", len(rekeys))
		}

		rekey := rekeys[0]
		if rekey.SecretID != meshSecret.ID {
			t.Errorf("Expected secret ID '%s', got '%s'", meshSecret.ID, rekey.SecretID)
		}
		if rekey.TargetUserID != user2.ID {
			t.Errorf("Expected target user '%s', got '%s'", user2.ID, rekey.TargetUserID)
		}
		if rekey.TargetPublicKey != "user2_pub_key_mesh" {
			t.Errorf("Expected target public key 'user2_pub_key_mesh', got '%s'", rekey.TargetPublicKey)
		}
		// For meshtastic secrets, group_id and group_name should be nil
		if rekey.GroupID != nil {
			t.Errorf("Expected group_id to be nil for meshtastic secret, got '%v'", rekey.GroupID)
		}
		if rekey.GroupName != nil {
			t.Errorf("Expected group_name to be nil for meshtastic secret, got '%v'", rekey.GroupName)
		}
	})
}

func TestEncryptedSecretRepository_SubmitRekey(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_submit1")
	user2 := encCreateUser(t, db, "es_submit2")
	region := encCreateRegion(t, db, user1.ID, "Submit Rekey Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	encAddMembers(t, db, group, user2.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: "pub2", WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test_12345678",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "old_dek_u2"},
	}
	_ = secretRepo.Create(ctx, secret, wrappedKeys)

	// Flag and submit rekey
	_ = secretRepo.FlagRekeyForUser(ctx, user2.ID)

	err := secretRepo.SubmitRekey(ctx, secret.ID, user1.ID, user2.ID, "rekeyed_dek_u2")
	if err != nil {
		t.Fatalf("Failed to submit rekey: %v", err)
	}

	// Verify rekey was applied
	dek, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2.ID)
	if err != nil {
		t.Fatalf("Failed to get DEK after rekey: %v", err)
	}
	if dek != "rekeyed_dek_u2" {
		t.Errorf("Expected 'rekeyed_dek_u2', got '%s'", dek)
	}

	// Verify no more pending rekeys
	rekeys, err := secretRepo.GetPendingRekeys(ctx, user1.ID)
	if err != nil {
		t.Fatalf("Failed to get pending rekeys: %v", err)
	}
	if len(rekeys) != 0 {
		t.Errorf("Expected 0 pending rekeys after submit, got %d", len(rekeys))
	}
}

func TestEncryptedSecretRepository_GetUsersWithSharedSecrets(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "es_shared1")
	user2 := encCreateUser(t, db, "es_shared2")
	user3 := encCreateUser(t, db, "es_shared3")
	region := encCreateRegion(t, db, user1.ID, "Shared Secrets Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", user1.ID, user2.ID, user3.ID)
	}()

	// Create secret shared between user1, user2, and user3
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "shared_payload",
		EncryptionIV:     "shared_iv_123456",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek1"},
		{UserID: user2.ID, WrappedDEK: "dek2"},
		{UserID: user3.ID, WrappedDEK: "dek3"},
	}
	_ = secretRepo.Create(ctx, secret, wrappedKeys)

	sharedUsers, err := secretRepo.GetUsersWithSharedSecrets(ctx, user1.ID)
	if err != nil {
		t.Fatalf("Failed to get shared users: %v", err)
	}
	if len(sharedUsers) != 2 {
		t.Errorf("Expected 2 shared users, got %d", len(sharedUsers))
	}

	// user1 should not be in the result
	for _, uid := range sharedUsers {
		if uid == user1.ID {
			t.Error("User should not be in their own shared users list")
		}
	}
}

func TestEncryptedSecretRepository_GetByMeshtasticChannelID(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	channelRepo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "es_mesh")
	region := encCreateRegion(t, db, user.ID, "Meshtastic Secret Region")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE meshtastic_channel_id IS NOT NULL)")
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE meshtastic_channel_id IS NOT NULL")
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	channel := &models.MeshtasticChannel{
		RegionID:    strPtr(region.ID),
		ChannelName: "Test Mesh Channel",
		CreatedBy:   strPtr(user.ID),
	}
	if err := channelRepo.Create(ctx, channel); err != nil {
		t.Fatalf("Failed to create channel: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:          models.SecretTypeMeshtasticChannel,
		MeshtasticChannelID: strPtr(channel.ID),
		EncryptedPayload:    "mesh_payload",
		EncryptionIV:        "mesh_iv_12345678",
		UpdatedBy:           user.ID,
	}
	_ = secretRepo.Create(ctx, secret, []models.WrappedKeyEntry{
		{UserID: user.ID, WrappedDEK: "mesh_dek"},
	})

	retrieved, err := secretRepo.GetByMeshtasticChannelID(ctx, channel.ID)
	if err != nil {
		t.Fatalf("Failed to get by meshtastic channel ID: %v", err)
	}
	if retrieved.EncryptedPayload != "mesh_payload" {
		t.Errorf("Expected 'mesh_payload', got '%s'", retrieved.EncryptedPayload)
	}
	if string(retrieved.SecretType) != string(models.SecretTypeMeshtasticChannel) {
		t.Errorf("Expected secret type '%s', got '%s'", models.SecretTypeMeshtasticChannel, retrieved.SecretType)
	}
}

// --- MeshtasticChannelRepository tests ---

func TestMeshtasticChannelRepository_CreateAndGetByID(t *testing.T) {
	db := testDB(t)
	repo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "mc_create")
	region := encCreateRegion(t, db, user.ID, "Meshtastic Channel Region")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	t.Run("creates channel and retrieves by ID", func(t *testing.T) {
		desc := "Test description"
		channel := &models.MeshtasticChannel{
			RegionID:    strPtr(region.ID),
			ChannelName: "Test Channel",
			Description: &desc,
			CreatedBy:   strPtr(user.ID),
		}

		err := repo.Create(ctx, channel)
		if err != nil {
			t.Fatalf("Failed to create channel: %v", err)
		}
		if channel.ID == "" {
			t.Error("Expected channel ID to be set")
		}
		if !channel.IsActive {
			t.Error("Expected IsActive to be true")
		}

		retrieved, err := repo.GetByID(ctx, channel.ID)
		if err != nil {
			t.Fatalf("Failed to get channel: %v", err)
		}
		if retrieved.ChannelName != "Test Channel" {
			t.Errorf("Expected 'Test Channel', got '%s'", retrieved.ChannelName)
		}
		if retrieved.Description == nil || *retrieved.Description != "Test description" {
			t.Error("Expected description to be 'Test description'")
		}
		if *retrieved.RegionID != region.ID {
			t.Errorf("Expected region ID '%s', got '%s'", region.ID, *retrieved.RegionID)
		}
	})
}

func TestMeshtasticChannelRepository_GetByID_NotFound(t *testing.T) {
	db := testDB(t)
	repo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	_, err := repo.GetByID(ctx, "nonexistent-channel")
	if err != ErrMeshtasticChannelNotFound {
		t.Errorf("Expected ErrMeshtasticChannelNotFound, got %v", err)
	}
}

func TestMeshtasticChannelRepository_Update(t *testing.T) {
	db := testDB(t)
	repo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "mc_update")
	region := encCreateRegion(t, db, user.ID, "Meshtastic Update Region")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	channel := &models.MeshtasticChannel{
		RegionID: strPtr(region.ID), ChannelName: "Original Name", CreatedBy: strPtr(user.ID),
	}
	_ = repo.Create(ctx, channel)

	t.Run("updates name only", func(t *testing.T) {
		newName := "Updated Name"
		err := repo.Update(ctx, channel.ID, &newName, nil)
		if err != nil {
			t.Fatalf("Failed to update name: %v", err)
		}

		retrieved, _ := repo.GetByID(ctx, channel.ID)
		if retrieved.ChannelName != "Updated Name" {
			t.Errorf("Expected 'Updated Name', got '%s'", retrieved.ChannelName)
		}
	})

	t.Run("updates description only", func(t *testing.T) {
		newDesc := "New description"
		err := repo.Update(ctx, channel.ID, nil, &newDesc)
		if err != nil {
			t.Fatalf("Failed to update description: %v", err)
		}

		retrieved, _ := repo.GetByID(ctx, channel.ID)
		if retrieved.Description == nil || *retrieved.Description != "New description" {
			t.Error("Expected description to be 'New description'")
		}
	})

	t.Run("no-op when no fields provided", func(t *testing.T) {
		err := repo.Update(ctx, channel.ID, nil, nil)
		if err != nil {
			t.Fatalf("No-op update should succeed: %v", err)
		}
	})
}

func TestMeshtasticChannelRepository_Deactivate(t *testing.T) {
	db := testDB(t)
	repo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "mc_deact")
	region := encCreateRegion(t, db, user.ID, "Meshtastic Deactivate Region")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	channel := &models.MeshtasticChannel{
		RegionID: strPtr(region.ID), ChannelName: "To Deactivate", CreatedBy: strPtr(user.ID),
	}
	_ = repo.Create(ctx, channel)

	err := repo.Deactivate(ctx, channel.ID)
	if err != nil {
		t.Fatalf("Failed to deactivate: %v", err)
	}

	retrieved, err := repo.GetByID(ctx, channel.ID)
	if err != nil {
		t.Fatalf("Failed to get deactivated channel: %v", err)
	}
	if retrieved.IsActive {
		t.Error("Expected channel to be inactive")
	}
}

// --- SecretUpdateProposalRepository tests ---

func TestSecretUpdateProposalRepository_CreateAndGetByID(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_create")
	region := encCreateRegion(t, db, user.ID, "Proposal Create Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_votes WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	t.Run("creates proposal within transaction and retrieves by ID", func(t *testing.T) {
		reason := "rotating keys"
		proposal := &models.SecretUpdateProposal{
			EncryptedSecretID: secret.ID,
			RegionID:          strPtr(region.ID),
			ProposedBy:        user.ID,
			EncryptedPayload:  "new_encrypted_payload",
			EncryptionIV:      "new_iv_12345678901",
			Reason:            &reason,
		}
		wrappedKeys := []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "proposal_dek"},
		}

		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			return proposalRepo.CreateTx(ctx, tx, proposal, wrappedKeys)
		})
		if err != nil {
			t.Fatalf("Failed to create proposal: %v", err)
		}

		if proposal.ID == "" {
			t.Error("Expected proposal ID to be set")
		}
		if proposal.Status != models.ProposalStatusPending {
			t.Errorf("Expected status 'pending', got '%s'", proposal.Status)
		}
		if proposal.ExpiresAt.Before(time.Now()) {
			t.Error("Expected expires_at to be in the future")
		}

		retrieved, err := proposalRepo.GetByID(ctx, proposal.ID)
		if err != nil {
			t.Fatalf("Failed to get proposal: %v", err)
		}
		if retrieved.EncryptedSecretID != secret.ID {
			t.Errorf("Expected secret ID '%s', got '%s'", secret.ID, retrieved.EncryptedSecretID)
		}
		if retrieved.EncryptedPayload != "new_encrypted_payload" {
			t.Errorf("Expected 'new_encrypted_payload', got '%s'", retrieved.EncryptedPayload)
		}
	})
}

func TestSecretUpdateProposalRepository_VoteAndCount(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "sup_vote1")
	user2 := encCreateUser(t, db, "sup_vote2")
	region := encCreateRegion(t, db, user1.ID, "Proposal Vote Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	secret := encCreateSecret(t, db, group.ID, user1.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_votes WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Create proposal
	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user1.ID,
		EncryptedPayload:  "vote_payload",
		EncryptionIV:      "vote_iv_12345678",
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user1.ID, WrappedDEK: "dek1"},
		})
	})

	t.Run("adds vote and counts correctly", func(t *testing.T) {
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			return proposalRepo.AddVoteTx(ctx, tx, proposal.ID, user1.ID, true)
		})
		if err != nil {
			t.Fatalf("Failed to add vote: %v", err)
		}

		var approvalCount int
		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			var txErr error
			approvalCount, txErr = proposalRepo.CountApprovalVotesTx(ctx, tx, proposal.ID)
			return txErr
		})
		if err != nil {
			t.Fatalf("Failed to count votes: %v", err)
		}
		if approvalCount != 1 {
			t.Errorf("Expected 1 approval vote, got %d", approvalCount)
		}
	})

	t.Run("HasVotedTx returns true for voter", func(t *testing.T) {
		var hasVoted bool
		_ = db.Transaction(ctx, func(tx *sql.Tx) error {
			var txErr error
			hasVoted, txErr = proposalRepo.HasVotedTx(ctx, tx, proposal.ID, user1.ID)
			return txErr
		})
		if !hasVoted {
			t.Error("Expected HasVotedTx to return true for user who voted")
		}
	})

	t.Run("HasVotedTx returns false for non-voter", func(t *testing.T) {
		var hasVoted bool
		_ = db.Transaction(ctx, func(tx *sql.Tx) error {
			var txErr error
			hasVoted, txErr = proposalRepo.HasVotedTx(ctx, tx, proposal.ID, user2.ID)
			return txErr
		})
		if hasVoted {
			t.Error("Expected HasVotedTx to return false for user who has not voted")
		}
	})
}

func TestSecretUpdateProposalRepository_UpdateStatus(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_status")
	region := encCreateRegion(t, db, user.ID, "Proposal Status Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user.ID,
		EncryptedPayload:  "status_payload",
		EncryptionIV:      "status_iv_123456",
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "dek"},
		})
	})

	t.Run("updates status to approved_pending_finalization", func(t *testing.T) {
		err := proposalRepo.UpdateStatus(ctx, proposal.ID, models.ProposalStatusApprovedPendingFinalization)
		if err != nil {
			t.Fatalf("Failed to update status: %v", err)
		}

		retrieved, err := proposalRepo.GetByID(ctx, proposal.ID)
		if err != nil {
			t.Fatalf("Failed to get proposal: %v", err)
		}
		if retrieved.Status != models.ProposalStatusApprovedPendingFinalization {
			t.Errorf("Expected status '%s', got '%s'", models.ProposalStatusApprovedPendingFinalization, retrieved.Status)
		}
		if retrieved.ResolvedAt != nil {
			t.Error("Expected ResolvedAt to be nil for intermediate status")
		}
	})
}

func TestSecretUpdateProposalRepository_MarkFinalized(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_final")
	region := encCreateRegion(t, db, user.ID, "Proposal Finalize Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user.ID,
		EncryptedPayload:  "final_payload",
		EncryptionIV:      "final_iv_1234567",
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "dek"},
		})
	})

	err := proposalRepo.MarkFinalized(ctx, proposal.ID)
	if err != nil {
		t.Fatalf("Failed to mark finalized: %v", err)
	}

	retrieved, err := proposalRepo.GetByID(ctx, proposal.ID)
	if err != nil {
		t.Fatalf("Failed to get finalized proposal: %v", err)
	}
	if retrieved.FinalizedAt == nil {
		t.Error("Expected FinalizedAt to be set")
	}
	if string(retrieved.Status) != "approved" {
		t.Errorf("Expected status 'approved', got '%s'", retrieved.Status)
	}
}

func TestSecretUpdateProposalRepository_GetWrappedDEK(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_dek")
	region := encCreateRegion(t, db, user.ID, "Proposal DEK Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user.ID,
		EncryptedPayload:  "dek_payload",
		EncryptionIV:      "dek_iv_123456789",
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "admin_wrapped_dek"},
		})
	})

	t.Run("retrieves admin wrapped DEK", func(t *testing.T) {
		dek, err := proposalRepo.GetWrappedDEK(ctx, proposal.ID, user.ID)
		if err != nil {
			t.Fatalf("Failed to get wrapped DEK: %v", err)
		}
		if dek != "admin_wrapped_dek" {
			t.Errorf("Expected 'admin_wrapped_dek', got '%s'", dek)
		}
	})

	t.Run("returns error for nonexistent user", func(t *testing.T) {
		_, err := proposalRepo.GetWrappedDEK(ctx, proposal.ID, "nonexistent")
		if err == nil {
			t.Error("Expected error for nonexistent user")
		}
	})
}

func TestSecretUpdateProposalRepository_GetPendingBySecretForUpdate(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_pending")
	region := encCreateRegion(t, db, user.ID, "Proposal Pending Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	t.Run("returns nil when no pending proposal", func(t *testing.T) {
		var pending *models.SecretUpdateProposal
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			var txErr error
			pending, txErr = proposalRepo.GetPendingBySecretForUpdate(ctx, tx, secret.ID)
			return txErr
		})
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if pending != nil {
			t.Error("Expected nil when no pending proposals exist")
		}
	})

	t.Run("returns pending proposal", func(t *testing.T) {
		proposal := &models.SecretUpdateProposal{
			EncryptedSecretID: secret.ID,
			RegionID:          strPtr(region.ID),
			ProposedBy:        user.ID,
			EncryptedPayload:  "pending_payload",
			EncryptionIV:      "pending_iv_12345",
		}
		_ = db.Transaction(ctx, func(tx *sql.Tx) error {
			return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
				{UserID: user.ID, WrappedDEK: "dek"},
			})
		})

		var pending *models.SecretUpdateProposal
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			var txErr error
			pending, txErr = proposalRepo.GetPendingBySecretForUpdate(ctx, tx, secret.ID)
			return txErr
		})
		if err != nil {
			t.Fatalf("Unexpected error: %v", err)
		}
		if pending == nil {
			t.Fatal("Expected to find pending proposal")
		}
		if pending.ID != proposal.ID {
			t.Errorf("Expected proposal ID '%s', got '%s'", proposal.ID, pending.ID)
		}
	})
}

func TestSecretUpdateProposalRepository_ExpirePendingProposals(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_expire")
	region := encCreateRegion(t, db, user.ID, "Proposal Expire Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	// Create an already-expired proposal by inserting directly with past expires_at
	proposalID := uuid.New().String()
	now := time.Now().UTC()
	pastExpiry := now.Add(-24 * time.Hour)
	_, err := db.ExecContext(ctx,
		`INSERT INTO secret_update_proposals
		(id, encrypted_secret_id, region_id, proposed_by, encrypted_payload, encryption_iv, status, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
		proposalID, secret.ID, region.ID, user.ID, "payload", "iv_expire_12345", now, pastExpiry,
	)
	if err != nil {
		t.Fatalf("Failed to insert expired proposal: %v", err)
	}

	expired, err := proposalRepo.ExpirePendingProposals(ctx)
	if err != nil {
		t.Fatalf("Failed to expire proposals: %v", err)
	}
	if expired < 1 {
		t.Errorf("Expected at least 1 expired proposal, got %d", expired)
	}

	retrieved, err := proposalRepo.GetByID(ctx, proposalID)
	if err != nil {
		t.Fatalf("Failed to get expired proposal: %v", err)
	}
	if string(retrieved.Status) != "expired" {
		t.Errorf("Expected status 'expired', got '%s'", retrieved.Status)
	}
}

func TestSecretUpdateProposalRepository_GetByIDWithVotes(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "sup_detail1")
	user2 := encCreateUser(t, db, "sup_detail2")
	region := encCreateRegion(t, db, user1.ID, "Proposal Detail Region")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	secret := encCreateSecret(t, db, group.ID, user1.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_votes WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	reason := "test reason"
	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user1.ID,
		EncryptedPayload:  "detail_payload",
		EncryptionIV:      "detail_iv_12345",
		Reason:            &reason,
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user1.ID, WrappedDEK: "dek1"},
		})
	})

	// Add votes
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.AddVoteTx(ctx, tx, proposal.ID, user1.ID, true)
	})
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.AddVoteTx(ctx, tx, proposal.ID, user2.ID, false)
	})

	detail, err := proposalRepo.GetByIDWithVotes(ctx, proposal.ID)
	if err != nil {
		t.Fatalf("Failed to get proposal with votes: %v", err)
	}

	if detail.ID != proposal.ID {
		t.Errorf("Expected ID '%s', got '%s'", proposal.ID, detail.ID)
	}
	if detail.Reason != "test reason" {
		t.Errorf("Expected reason 'test reason', got '%s'", detail.Reason)
	}
	if detail.ProposedBy.ID != user1.ID {
		t.Errorf("Expected proposer ID '%s', got '%s'", user1.ID, detail.ProposedBy.ID)
	}
	if len(detail.Votes) != 2 {
		t.Errorf("Expected 2 votes, got %d", len(detail.Votes))
	}
	if detail.CurrentVotes != 1 {
		t.Errorf("Expected 1 approval vote count, got %d", detail.CurrentVotes)
	}
	if string(detail.SecretType) != string(models.SecretTypeSignalInvite) {
		t.Errorf("Expected secret type '%s', got '%s'", models.SecretTypeSignalInvite, detail.SecretType)
	}
}

func TestSecretUpdateProposalRepository_List(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	regionRepo := NewRegionRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_list")
	region := encCreateRegion(t, db, user.ID, "Proposal List Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	// Make user admin of region
	_ = regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_votes WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	// Create 2 proposals
	for i := 0; i < 2; i++ {
		p := &models.SecretUpdateProposal{
			EncryptedSecretID: secret.ID,
			RegionID:          strPtr(region.ID),
			ProposedBy:        user.ID,
			EncryptedPayload:  "list_payload",
			EncryptionIV:      "list_iv_12345678",
		}
		_ = db.Transaction(ctx, func(tx *sql.Tx) error {
			return proposalRepo.CreateTx(ctx, tx, p, []models.WrappedKeyEntry{
				{UserID: user.ID, WrappedDEK: "dek"},
			})
		})
		// Expire the first one so only 1 is pending
		if i == 0 {
			_ = proposalRepo.UpdateStatus(ctx, p.ID, "expired")
		}
	}

	t.Run("superuser sees all proposals", func(t *testing.T) {
		proposals, err := proposalRepo.List(ctx, user.ID, true, models.SecretProposalListFilter{})
		if err != nil {
			t.Fatalf("Failed to list: %v", err)
		}
		if len(proposals) < 2 {
			t.Errorf("Expected at least 2 proposals, got %d", len(proposals))
		}
	})

	t.Run("superuser filters by status", func(t *testing.T) {
		proposals, err := proposalRepo.List(ctx, user.ID, true, models.SecretProposalListFilter{
			Status: "pending",
		})
		if err != nil {
			t.Fatalf("Failed to list with filter: %v", err)
		}
		for _, p := range proposals {
			if p.Status != "pending" {
				t.Errorf("Expected status 'pending', got '%s'", p.Status)
			}
		}
	})

	t.Run("non-superuser admin sees scoped proposals", func(t *testing.T) {
		proposals, err := proposalRepo.List(ctx, user.ID, false, models.SecretProposalListFilter{})
		if err != nil {
			t.Fatalf("Failed to list as admin: %v", err)
		}
		if len(proposals) < 2 {
			t.Errorf("Expected at least 2 proposals for admin, got %d", len(proposals))
		}
	})
}

func TestSecretUpdateProposalRepository_UpdateStatusTx(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_statustx")
	region := encCreateRegion(t, db, user.ID, "StatusTx Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user.ID,
		EncryptedPayload:  "tx_payload",
		EncryptionIV:      "tx_iv_1234567890",
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "dek"},
		})
	})

	err := db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.UpdateStatusTx(ctx, tx, proposal.ID, "rejected")
	})
	if err != nil {
		t.Fatalf("Failed to update status in tx: %v", err)
	}

	retrieved, err := proposalRepo.GetByID(ctx, proposal.ID)
	if err != nil {
		t.Fatalf("Failed to get: %v", err)
	}
	if string(retrieved.Status) != "rejected" {
		t.Errorf("Expected status 'rejected', got '%s'", retrieved.Status)
	}
}

func TestSecretUpdateProposalRepository_GetByIDForUpdate(t *testing.T) {
	db := testDB(t)
	proposalRepo := NewSecretUpdateProposalRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "sup_forupd")
	region := encCreateRegion(t, db, user.ID, "ForUpdate Region")
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM proposal_wrapped_keys WHERE proposal_id IN (SELECT id FROM secret_update_proposals WHERE encrypted_secret_id = ?)", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE encrypted_secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	}()

	proposal := &models.SecretUpdateProposal{
		EncryptedSecretID: secret.ID,
		RegionID:          strPtr(region.ID),
		ProposedBy:        user.ID,
		EncryptedPayload:  "forupd_payload",
		EncryptionIV:      "forupd_iv_12345",
	}
	_ = db.Transaction(ctx, func(tx *sql.Tx) error {
		return proposalRepo.CreateTx(ctx, tx, proposal, []models.WrappedKeyEntry{
			{UserID: user.ID, WrappedDEK: "dek"},
		})
	})

	var retrieved *models.SecretUpdateProposal
	err := db.Transaction(ctx, func(tx *sql.Tx) error {
		var txErr error
		retrieved, txErr = proposalRepo.GetByIDForUpdate(ctx, tx, proposal.ID)
		return txErr
	})
	if err != nil {
		t.Fatalf("Failed to get for update: %v", err)
	}
	if retrieved.ID != proposal.ID {
		t.Errorf("Expected ID '%s', got '%s'", proposal.ID, retrieved.ID)
	}
}

func TestEncryptedSecretRepository_RevokeConnectionSecretKeysForGroup(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "revoke_u1")
	user2 := encCreateUser(t, db, "revoke_u2")
	user3 := encCreateUser(t, db, "revoke_u3")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE connection_id IS NOT NULL")
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id IN (SELECT id FROM `groups` WHERE name LIKE 'test_group_%')")
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE name LIKE 'test_group_%'")
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_members")
		_, _ = db.ExecContext(ctx, "DELETE FROM connections")
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", user1.ID, user2.ID, user3.ID)
	}()

	connID := uuid.New().String()
	_, _ = db.ExecContext(ctx, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "test_connection")

	group1ID := uuid.New().String()
	group2ID := uuid.New().String()
	_, _ = db.ExecContext(ctx, `INSERT INTO `+"`groups`"+` (id, name, status) VALUES (?, ?, 'active')`, group1ID, "test_group_1")
	_, _ = db.ExecContext(ctx, `INSERT INTO `+"`groups`"+` (id, name, status) VALUES (?, ?, 'active')`, group2ID, "test_group_2")

	_, _ = db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, group1ID)
	_, _ = db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, group2ID)

	_, _ = db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id) VALUES (?, ?, ?)", uuid.New().String(), group1ID, user1.ID)
	_, _ = db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id) VALUES (?, ?, ?)", uuid.New().String(), group2ID, user2.ID)
	_, _ = db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id) VALUES (?, ?, ?)", uuid.New().String(), group2ID, user3.ID)

	sigGroupID := uuid.New().String()
	_, _ = db.ExecContext(ctx, `INSERT INTO signal_groups (id, connection_id, group_name, created_by, created_at, is_active)
		VALUES (?, ?, 'test_sig_group', ?, NOW(), TRUE)`, sigGroupID, connID, user1.ID)

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sigGroupID),
		EncryptedPayload: "revoke_payload",
		EncryptionIV:     "revoke_iv_123456",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "dek_u2"},
		{UserID: user3.ID, WrappedDEK: "dek_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	err := db.Transaction(ctx, func(tx *sql.Tx) error {
		return secretRepo.RevokeConnectionSecretKeysForGroup(ctx, tx, connID, group2ID)
	})
	if err != nil {
		t.Fatalf("Failed to revoke keys: %v", err)
	}

	dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
	if err != nil {
		t.Fatalf("Failed to get user1 DEK: %v", err)
	}
	if dek1 != "dek_u1" {
		t.Errorf("user1 (survivor) key should be unchanged, got '%s'", dek1)
	}

	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user2.ID)
	if err == nil {
		t.Error("user2 (leaving) key should be deleted")
	}

	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user3.ID)
	if err == nil {
		t.Error("user3 (leaving) key should be deleted")
	}

	var groupRotationPending bool
	err = db.QueryRowContext(ctx, `
		SELECT group_rotation_pending FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user1.ID).Scan(&groupRotationPending)
	if err != nil {
		t.Fatalf("Failed to query group_rotation_pending for user1: %v", err)
	}
	if !groupRotationPending {
		t.Error("user1 (survivor) should have group_rotation_pending=true")
	}
}

func TestEncryptedSecretRepository_RevokeGroupSecretKeysForUser(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	user1ID := createConnectionTestUser(t, db, "rg_u1")
	user2ID := createConnectionTestUser(t, db, "rg_u2")
	user3ID := createConnectionTestUser(t, db, "rg_u3")

	regionID := createConnectionTestRegion(t, db, "RevokeGroupKeys Region")
	groupID := createConnectionTestGroup(t, db, "RevokeGroupKeys Group", user1ID, regionID)

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		cleanupConnectionTest(t, db, []string{groupID}, []string{user1ID, user2ID, user3ID}, []string{regionID}, nil)
	})

	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Revoke Group Keys Signal Group",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &user1ID,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Failed to create signal group: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "rg_revoke_payload",
		EncryptionIV:     "rg_revoke_iv_1234",
		UpdatedBy:        user1ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1ID, WrappedDEK: "dek_rg_u1"},
		{UserID: user2ID, WrappedDEK: "dek_rg_u2"},
		{UserID: user3ID, WrappedDEK: "dek_rg_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	err := db.Transaction(ctx, func(tx *sql.Tx) error {
		return secretRepo.RevokeGroupSecretKeysForUser(ctx, tx, groupID, user1ID)
	})
	if err != nil {
		t.Fatalf("RevokeGroupSecretKeysForUser failed: %v", err)
	}

	// Revoked user's row must be gone.
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user1ID)
	if err == nil {
		t.Error("user1 (revoked) key should be deleted")
	}

	// Survivors must still have their keys.
	dek2, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2ID)
	if err != nil {
		t.Fatalf("Failed to get user2 DEK: %v", err)
	}
	if dek2 != "dek_rg_u2" {
		t.Errorf("user2 (survivor) key should be unchanged, got '%s'", dek2)
	}
	dek3, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user3ID)
	if err != nil {
		t.Fatalf("Failed to get user3 DEK: %v", err)
	}
	if dek3 != "dek_rg_u3" {
		t.Errorf("user3 (survivor) key should be unchanged, got '%s'", dek3)
	}

	// Survivors must have group_rotation_pending=TRUE.
	for _, uid := range []string{user2ID, user3ID} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to query group_rotation_pending for %s: %v", uid, err)
		}
		if !groupRotationPending {
			t.Errorf("survivor %s should have group_rotation_pending=true", uid)
		}
	}
}

func TestEncryptedSecretRepository_GetPendingGroupRotationsAndSubmit(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	user1ID := createConnectionTestUser(t, db, "pgr_u1")
	user2ID := createConnectionTestUser(t, db, "pgr_u2")
	user3ID := createConnectionTestUser(t, db, "pgr_u3")
	regionID := createConnectionTestRegion(t, db, "PGR Region")
	groupID := createConnectionTestGroup(t, db, "PGR Group", user1ID, regionID)
	encAddGroupMember(t, db, groupID, user2ID, false)
	encAddGroupMember(t, db, groupID, user3ID, false)

	// Upload encryption keys for all users so GetPendingGroupRotations can join them
	for _, u := range []struct{ id, pub string }{
		{user1ID, "pub_pgr_u1"},
		{user2ID, "pub_pgr_u2"},
		{user3ID, "pub_pgr_u3"},
	} {
		_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u.id, PublicKey: u.pub,
			WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
		})
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", user1ID, user2ID, user3ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		cleanupConnectionTest(t, db, []string{groupID}, []string{user1ID, user2ID, user3ID}, []string{regionID}, nil)
	})

	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "PGR Signal Group",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &user1ID,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Failed to create signal group: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "pgr_old_payload",
		EncryptionIV:     "pgr_old_iv_12345",
		UpdatedBy:        user1ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1ID, WrappedDEK: "dek_pgr_u1"},
		{UserID: user2ID, WrappedDEK: "dek_pgr_u2"},
		{UserID: user3ID, WrappedDEK: "dek_pgr_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Simulate user3 being removed: delete their key and flag survivors
	if err := db.Transaction(ctx, func(tx *sql.Tx) error {
		return secretRepo.RevokeGroupSecretKeysForUser(ctx, tx, groupID, user3ID)
	}); err != nil {
		t.Fatalf("RevokeGroupSecretKeysForUser failed: %v", err)
	}

	t.Run("survivors discover pending rotation", func(t *testing.T) {
		// user1 (survivor) should see the pending group rotation
		rotations, err := secretRepo.GetPendingGroupRotations(ctx, user1ID)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations failed: %v", err)
		}
		if len(rotations) != 1 {
			t.Fatalf("expected 1 pending group rotation for user1, got %d", len(rotations))
		}
		r := rotations[0]
		if r.SecretID != secret.ID {
			t.Errorf("expected secret_id %s, got %s", secret.ID, r.SecretID)
		}
		if r.CallerWrappedDEK != "dek_pgr_u1" {
			t.Errorf("expected caller_wrapped_dek 'dek_pgr_u1', got %s", r.CallerWrappedDEK)
		}
		if r.EncryptedPayload != "pgr_old_payload" {
			t.Errorf("expected encrypted_payload 'pgr_old_payload', got %s", r.EncryptedPayload)
		}
		// Recipients should be user1 and user2 (user3 was removed)
		recipientIDs := make(map[string]string)
		for _, rec := range r.Recipients {
			recipientIDs[rec.UserID] = rec.PublicKey
		}
		if _, ok := recipientIDs[user1ID]; !ok {
			t.Error("caller (user1) must be in recipients for self-re-wrap")
		}
		if _, ok := recipientIDs[user2ID]; !ok {
			t.Error("user2 (survivor) must be in recipients")
		}
		if _, ok := recipientIDs[user3ID]; ok {
			t.Error("user3 (removed) must NOT be in recipients")
		}
	})

	t.Run("submit rejects dropping a surviving recipient", func(t *testing.T) {
		// user1 submits a rotation that omits user2 (a survivor). Must be rejected so user2 keeps access.
		badKeys := []models.WrappedKeyEntry{
			{UserID: user1ID, WrappedDEK: "bad_dek_pgr_u1"},
		}
		err := secretRepo.SubmitGroupRotation(ctx, secret.ID, user1ID, "should_not_apply", "should_not_iv", badKeys)
		if err == nil {
			t.Fatal("expected error when dropping a surviving recipient, got nil")
		}

		// State must be unchanged: payload still old, user2 still has original key.
		s, err := secretRepo.GetByID(ctx, secret.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if s.EncryptedPayload != "pgr_old_payload" {
			t.Errorf("payload must be unchanged after rejected rotation, got %s", s.EncryptedPayload)
		}
		dek2, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2ID)
		if err != nil || dek2 != "dek_pgr_u2" {
			t.Errorf("user2 must retain original key after rejected rotation, got %s err %v", dek2, err)
		}
	})

	t.Run("submit rejects re-granting a removed/arbitrary user", func(t *testing.T) {
		// user1 submits a rotation that re-adds user3 (removed). Must be rejected.
		badKeys := []models.WrappedKeyEntry{
			{UserID: user1ID, WrappedDEK: "bad_dek_pgr_u1"},
			{UserID: user2ID, WrappedDEK: "bad_dek_pgr_u2"},
			{UserID: user3ID, WrappedDEK: "regrant_dek_pgr_u3"},
		}
		err := secretRepo.SubmitGroupRotation(ctx, secret.ID, user1ID, "should_not_apply", "should_not_iv", badKeys)
		if err == nil {
			t.Fatal("expected error when re-granting a removed user, got nil")
		}

		// user3 must still have no key.
		if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user3ID); err == nil {
			t.Error("user3 (removed) must not be re-granted a key by a rejected rotation")
		}
	})

	t.Run("submit group rotation clears flag and all survivors can still decrypt", func(t *testing.T) {
		newKeys := []models.WrappedKeyEntry{
			{UserID: user1ID, WrappedDEK: "new_dek_pgr_u1"},
			{UserID: user2ID, WrappedDEK: "new_dek_pgr_u2"},
		}
		if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, user1ID, "pgr_new_payload", "pgr_new_iv_1234", newKeys); err != nil {
			t.Fatalf("SubmitGroupRotation failed: %v", err)
		}

		// Payload must be updated
		updated, err := secretRepo.GetByID(ctx, secret.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if updated.EncryptedPayload != "pgr_new_payload" {
			t.Errorf("expected new payload, got %s", updated.EncryptedPayload)
		}

		// Survivors retain their keys
		dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1ID)
		if err != nil || dek1 != "new_dek_pgr_u1" {
			t.Errorf("user1 should have new DEK, got %s err %v", dek1, err)
		}
		dek2, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2ID)
		if err != nil || dek2 != "new_dek_pgr_u2" {
			t.Errorf("user2 should have new DEK, got %s err %v", dek2, err)
		}

		// group_rotation_pending must be cleared for survivors after UpdatePayloadAndKeys re-inserts
		var pending bool
		if err := db.QueryRowContext(ctx, `SELECT group_rotation_pending FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?`, secret.ID, user1ID).Scan(&pending); err != nil {
			t.Fatalf("query group_rotation_pending: %v", err)
		}
		if pending {
			t.Error("group_rotation_pending should be FALSE after rotation")
		}

		// No pending group rotations remain
		rotations, err := secretRepo.GetPendingGroupRotations(ctx, user1ID)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations after submit: %v", err)
		}
		if len(rotations) != 0 {
			t.Errorf("expected 0 pending group rotations after submit, got %d", len(rotations))
		}

		// Removed user must have no key
		_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user3ID)
		if err == nil {
			t.Error("user3 (removed) must not have a key after rotation")
		}
	})
}

func TestEncryptionKeyRepository_GetPublicKeysForConnection_AllMembers(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	connRepo := NewConnectionRepository(db)
	ctx := context.Background()

	user1ID := createConnectionTestUser(t, db, "pk_conn_all1")
	user2ID := createConnectionTestUser(t, db, "pk_conn_all2")
	regionID := createConnectionTestRegion(t, db, "PK Conn AllMembers Region")
	groupAID := createConnectionTestGroup(t, db, "PK Conn AllMembers A", user1ID, regionID)
	groupBID := createConnectionTestGroup(t, db, "PK Conn AllMembers B", user2ID, regionID)

	proposal, err := connRepo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	formResult, err := connRepo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal failed: %v", err)
	}
	connID := *formResult.ConnectionID

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1ID, user2ID)
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{user1ID, user2ID}, []string{regionID}, []string{connID})
	})

	user1Key := encGenerateTestRSA2048PublicKey(t)
	user2Key := encGenerateTestRSA2048PublicKey(t)

	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user1ID, PublicKey: user1Key, WrappedPrivateKey: "priv1",
		KeySalt: "salt_pk_conn_all_001", KeyIV: "iv_conn_all_0001",
	}); err != nil {
		t.Fatalf("Create key for user1 failed: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2ID, PublicKey: user2Key, WrappedPrivateKey: "priv2",
		KeySalt: "salt_pk_conn_all_002", KeyIV: "iv_conn_all_0002",
	}); err != nil {
		t.Fatalf("Create key for user2 failed: %v", err)
	}

	keys, err := ekRepo.GetPublicKeysForConnection(ctx, connID, string(models.ConnectionAccessLevelAllMembers))
	if err != nil {
		t.Fatalf("GetPublicKeysForConnection failed: %v", err)
	}
	if len(keys) != 2 {
		t.Errorf("Expected 2 keys for all_members, got %d", len(keys))
	}
}

func TestEncryptionKeyRepository_GetPublicKeysForConnection_AdminOnly(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	connRepo := NewConnectionRepository(db)
	ctx := context.Background()

	adminUserID := createConnectionTestUser(t, db, "pk_conn_adm_admin")
	memberUserID := createConnectionTestUser(t, db, "pk_conn_adm_member")
	regionID := createConnectionTestRegion(t, db, "PK Conn AdminOnly Region")
	groupAID := createConnectionTestGroup(t, db, "PK Conn AdminOnly A", adminUserID, regionID)

	// Group B with memberUser as non-admin
	groupBID := uuid.New().String()
	_, _ = db.ExecContext(ctx,
		"INSERT INTO `groups` (id, name, status, visibility, created_at, updated_at) VALUES (?, ?, 'active', 'listed', NOW(), NOW())",
		groupBID, "PK Conn AdminOnly B",
	)
	_, _ = db.ExecContext(ctx,
		"INSERT INTO group_regions (id, group_id, region_id) VALUES (?, ?, ?)",
		uuid.New().String(), groupBID, regionID,
	)
	_, _ = db.ExecContext(ctx,
		"INSERT INTO group_members (id, group_id, user_id, is_admin, joined_at) VALUES (?, ?, ?, FALSE, NOW())",
		uuid.New().String(), groupBID, memberUserID,
	)

	proposal, err := connRepo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	formResult, err := connRepo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal failed: %v", err)
	}
	connID := *formResult.ConnectionID

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", adminUserID, memberUserID)
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{adminUserID, memberUserID}, []string{regionID}, []string{connID})
	})

	adminKey := encGenerateTestRSA2048PublicKey(t)
	memberKey := encGenerateTestRSA2048PublicKey(t)

	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: adminUserID, PublicKey: adminKey, WrappedPrivateKey: "priv_adm",
		KeySalt: "salt_pk_conn_adm_001", KeyIV: "iv_conn_adm_0001",
	}); err != nil {
		t.Fatalf("Create key for admin failed: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: memberUserID, PublicKey: memberKey, WrappedPrivateKey: "priv_mem",
		KeySalt: "salt_pk_conn_adm_002", KeyIV: "iv_conn_adm_0002",
	}); err != nil {
		t.Fatalf("Create key for member failed: %v", err)
	}

	keys, err := ekRepo.GetPublicKeysForConnection(ctx, connID, string(models.ConnectionAccessLevelAdminOnly))
	if err != nil {
		t.Fatalf("GetPublicKeysForConnection failed: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("Expected 1 admin key, got %d", len(keys))
	}
	if keys[0].UserID != adminUserID {
		t.Errorf("Expected admin user's key, got user %s", keys[0].UserID)
	}
}

func TestEncryptionKeyRepository_GetPublicKeysForConnection_ExcludesSuperuser(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	connRepo := NewConnectionRepository(db)
	ctx := context.Background()

	regularUserID := createConnectionTestUser(t, db, "pk_conn_su_regular")
	superUserID := createConnectionTestUser(t, db, "pk_conn_su_super")
	regionID := createConnectionTestRegion(t, db, "PK Conn Superuser Region")
	groupAID := createConnectionTestGroup(t, db, "PK Conn Superuser A", regularUserID, regionID)
	groupBID := createConnectionTestGroup(t, db, "PK Conn Superuser B", superUserID, regionID)

	// Mark superUserID as superuser
	_, _ = db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superUserID)

	proposal, err := connRepo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	formResult, err := connRepo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal failed: %v", err)
	}
	connID := *formResult.ConnectionID

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "UPDATE users SET is_superuser = FALSE WHERE id = ?", superUserID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", regularUserID, superUserID)
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{regularUserID, superUserID}, []string{regionID}, []string{connID})
	})

	regularKey := encGenerateTestRSA2048PublicKey(t)
	superKey := encGenerateTestRSA2048PublicKey(t)

	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: regularUserID, PublicKey: regularKey, WrappedPrivateKey: "priv_reg",
		KeySalt: "salt_pk_conn_su_001", KeyIV: "iv_conn_su_00001",
	}); err != nil {
		t.Fatalf("Create key for regular user failed: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: superUserID, PublicKey: superKey, WrappedPrivateKey: "priv_sup",
		KeySalt: "salt_pk_conn_su_002", KeyIV: "iv_conn_su_00002",
	}); err != nil {
		t.Fatalf("Create key for superuser failed: %v", err)
	}

	keys, err := ekRepo.GetPublicKeysForConnection(ctx, connID, string(models.ConnectionAccessLevelAllMembers))
	if err != nil {
		t.Fatalf("GetPublicKeysForConnection failed: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("Expected 1 key (superuser excluded), got %d", len(keys))
	}
	if keys[0].UserID != regularUserID {
		t.Errorf("Expected regular user's key, got user %s", keys[0].UserID)
	}
}

// TestEncryptionKeyRepository_GetPublicKeysForRegion_SkipsInvalidKeys verifies that unparseable keys
// stored in the database are skipped by the GetPublicKeysForRegion listing.
func TestEncryptionKeyRepository_GetPublicKeysForRegion_SkipsInvalidKeys(t *testing.T) {
	db := testDB(t)
	ekRepo := NewEncryptionKeyRepository(db)
	regionRepo := NewRegionRepository(db)
	ctx := context.Background()

	validUser := encCreateUser(t, db, "ek_skip_valid")
	invalidUser := encCreateUser(t, db, "ek_skip_invalid")
	region := encCreateRegion(t, db, validUser.ID, "Enc Key Skip Invalid Region")

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", validUser.ID, invalidUser.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", validUser.ID, invalidUser.ID)
	}()

	// Add both users to region and mark them as vouch-verified
	_ = regionRepo.AddUserToRegion(ctx, validUser.ID, region.ID, true)
	_ = regionRepo.AddUserToRegion(ctx, invalidUser.ID, region.ID, false)
	_, _ = db.ExecContext(ctx, "UPDATE users SET vouch_verified = TRUE WHERE id IN (?, ?)", validUser.ID, invalidUser.ID)

	// Create a valid key for the valid user
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: validUser.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_valid",
		KeySalt: "salt_valid_123456789", KeyIV: "iv_valid_12345",
	})

	// Create an invalid key for the invalid user (malformed base64)
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: invalidUser.ID, PublicKey: "not-valid-base64!!!", WrappedPrivateKey: "priv_invalid",
		KeySalt: "salt_invalid_12345678", KeyIV: "iv_invalid_1234",
	})

	// GetPublicKeysForRegion should skip the invalid key and return only the valid one
	keys, err := ekRepo.GetPublicKeysForRegion(ctx, region.ID)
	if err != nil {
		t.Fatalf("Failed to get keys for region: %v", err)
	}
	if len(keys) != 1 {
		t.Errorf("Expected 1 valid key (invalid one skipped), got %d", len(keys))
	}
	if len(keys) > 0 && keys[0].UserID != validUser.ID {
		t.Errorf("Expected valid user's key, got user %s", keys[0].UserID)
	}
}

func TestRevokeGroupSecretKeysForUser_ConnectionChat(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "conn_revoke_u1")
	user2 := encCreateUser(t, db, "conn_revoke_u2")
	user3 := encCreateUser(t, db, "conn_revoke_u3")

	connID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "test_connection"); err != nil {
		t.Fatalf("Failed to insert connection: %v", err)
	}

	groupAID := uuid.New().String()
	groupBID := uuid.New().String()
	if _, err := db.ExecContext(ctx, `INSERT INTO `+"`groups`"+` (id, name, status) VALUES (?, ?, 'active')`, groupAID, "conn_revoke_group_a"); err != nil {
		t.Fatalf("Failed to insert group A: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO `+"`groups`"+` (id, name, status) VALUES (?, ?, 'active')`, groupBID, "conn_revoke_group_b"); err != nil {
		t.Fatalf("Failed to insert group B: %v", err)
	}

	connMemberAID := uuid.New().String()
	connMemberBID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", connMemberAID, connID, groupAID); err != nil {
		t.Fatalf("Failed to insert connection member A: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", connMemberBID, connID, groupBID); err != nil {
		t.Fatalf("Failed to insert connection member B: %v", err)
	}

	// user1 is admin of group A (and will be removed)
	gmUser1AID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, TRUE)", gmUser1AID, groupAID, user1.ID); err != nil {
		t.Fatalf("Failed to insert group member user1: %v", err)
	}
	// user2 is admin of group B (survivor in connection)
	gmUser2BID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, TRUE)", gmUser2BID, groupBID, user2.ID); err != nil {
		t.Fatalf("Failed to insert group member user2: %v", err)
	}
	// user3 is member of group B (survivor in connection)
	gmUser3BID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, FALSE)", gmUser3BID, groupBID, user3.ID); err != nil {
		t.Fatalf("Failed to insert group member user3: %v", err)
	}

	// Create connection chat signal group
	sigGroupID := uuid.New().String()
	if _, err := db.ExecContext(ctx, `INSERT INTO signal_groups (id, connection_id, group_name, created_by, created_at, is_active)
		VALUES (?, ?, 'test_conn_chat', ?, NOW(), TRUE)`, sigGroupID, connID, user1.ID); err != nil {
		t.Fatalf("Failed to insert signal group: %v", err)
	}

	defer func() {
		if _, err := db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", sigGroupID); err != nil {
			t.Logf("Failed to cleanup signal group: %v", err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id IN (?, ?)", groupAID, groupBID); err != nil {
			t.Logf("Failed to cleanup group members: %v", err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM `groups` WHERE id IN (?, ?)", groupAID, groupBID); err != nil {
			t.Logf("Failed to cleanup groups: %v", err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM connection_members WHERE id IN (?, ?)", connMemberAID, connMemberBID); err != nil {
			t.Logf("Failed to cleanup connection members: %v", err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID); err != nil {
			t.Logf("Failed to cleanup connection: %v", err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", user1.ID, user2.ID, user3.ID); err != nil {
			t.Logf("Failed to cleanup users: %v", err)
		}
	}()

	// Create secret for connection chat with all three users having keys
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sigGroupID),
		EncryptedPayload: "conn_revoke_payload",
		EncryptionIV:     "conn_revoke_iv_123456",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "dek_u2"},
		{UserID: user3.ID, WrappedDEK: "dek_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Test case 1: Remove user1 from group A → user1's key should be deleted
	err := db.Transaction(ctx, func(tx *sql.Tx) error {
		return secretRepo.RevokeGroupSecretKeysForUser(ctx, tx, groupAID, user1.ID)
	})
	if err != nil {
		t.Fatalf("RevokeGroupSecretKeysForUser failed: %v", err)
	}

	// Verify user1's key is deleted (no longer entitled through any other group)
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
	if err == nil {
		t.Error("user1 (removed from group A) key should be deleted")
	}

	// Verify user2's key is still present (entitled through group B as admin)
	dek2, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2.ID)
	if err != nil {
		t.Fatalf("Failed to get user2 DEK: %v", err)
	}
	if dek2 != "dek_u2" {
		t.Errorf("user2 (survivor) key should be unchanged, got '%s'", dek2)
	}

	// Verify user3's key is still present (member of group B)
	dek3, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user3.ID)
	if err != nil {
		t.Fatalf("Failed to get user3 DEK: %v", err)
	}
	if dek3 != "dek_u3" {
		t.Errorf("user3 (survivor) key should be unchanged, got '%s'", dek3)
	}

	// Verify survivors are flagged for rotation
	for _, uid := range []string{user2.ID, user3.ID} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to query group_rotation_pending for %s: %v", uid, err)
		}
		if !groupRotationPending {
			t.Errorf("user %s (survivor) should have group_rotation_pending=true", uid)
		}
	}

	// Test case 2: User1 also admin of group B → should keep key
	// Add user1 as admin to group B
	if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, TRUE)", uuid.New().String(), groupBID, user1.ID); err != nil {
		t.Fatalf("Failed to add user1 as admin of group B: %v", err)
	}

	// Create new secret for another connection chat
	secret2 := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sigGroupID),
		EncryptedPayload: "conn_revoke_payload_2",
		EncryptionIV:     "conn_revoke_iv_123457",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys2 := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1_v2"},
		{UserID: user2.ID, WrappedDEK: "dek_u2_v2"},
		{UserID: user3.ID, WrappedDEK: "dek_u3_v2"},
	}
	if err := secretRepo.Create(ctx, secret2, wrappedKeys2); err != nil {
		t.Fatalf("Failed to create second secret: %v", err)
	}

	// Remove user1 from group A again
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		return secretRepo.RevokeGroupSecretKeysForUser(ctx, tx, groupAID, user1.ID)
	})
	if err != nil {
		t.Fatalf("RevokeGroupSecretKeysForUser failed on second call: %v", err)
	}

	// Verify user1's key is NOT deleted (still entitled through group B as admin)
	dek1_v2, err := secretRepo.GetWrappedDEK(ctx, secret2.ID, user1.ID)
	if err != nil {
		t.Fatalf("user1 (still admin of group B) key should be present: %v", err)
	}
	if dek1_v2 != "dek_u1_v2" {
		t.Errorf("user1 (survivor) key should be unchanged, got '%s'", dek1_v2)
	}

	// Verify no survivors are flagged in case 2 (no keys were deleted for user1)
	for _, uid := range []string{user2.ID, user3.ID} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret2.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to query group_rotation_pending for case 2, user %s: %v", uid, err)
		}
		if groupRotationPending {
			t.Errorf("case 2: user %s should NOT have group_rotation_pending=true (no keys deleted)", uid)
		}
	}
}

// TestFlagRekeyForCaller tests that FlagRekeyForCaller sets rekey_needed=TRUE only for the caller's row
func TestFlagRekeyForCaller(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)

	user1 := encCreateUser(t, db, "flagrekey_u1")
	user2 := encCreateUser(t, db, "flagrekey_u2")
	region := encCreateRegion(t, db, user1.ID, "test region for flag rekey")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Create a secret with a signal group owner
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "dek_u2"},
	}
	if err := repo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
	}()

	// Flag rekey for user1 only
	if err := repo.FlagRekeyForCaller(ctx, secret.ID, user1.ID); err != nil {
		t.Fatalf("FlagRekeyForCaller failed: %v", err)
	}

	// Verify user1's flag is set
	var user1Flag bool
	if err := db.QueryRowContext(ctx, `
		SELECT rekey_needed FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user1.ID).Scan(&user1Flag); err != nil {
		t.Fatalf("Failed to check user1 rekey_needed: %v", err)
	}
	if !user1Flag {
		t.Errorf("expected user1 rekey_needed=TRUE, got FALSE")
	}

	// Verify user2's flag is NOT set
	var user2Flag bool
	if err := db.QueryRowContext(ctx, `
		SELECT rekey_needed FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user2.ID).Scan(&user2Flag); err != nil {
		t.Fatalf("Failed to check user2 rekey_needed: %v", err)
	}
	if user2Flag {
		t.Errorf("expected user2 rekey_needed=FALSE, got TRUE")
	}
}

// TestFlagRekeyForCaller_NotFound tests that FlagRekeyForCaller returns error when secret/user pair doesn't exist
func TestFlagRekeyForCaller_NotFound(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)

	// Try to flag rekey for a non-existent secret/user pair
	err := repo.FlagRekeyForCaller(ctx, "nonexistent-secret", "nonexistent-user")
	if err != ErrEncryptedSecretNotFound {
		t.Errorf("expected ErrEncryptedSecretNotFound, got %v", err)
	}
}

// TestFlagRekeyForCaller_Idempotent tests that FlagRekeyForCaller is idempotent
func TestFlagRekeyForCaller_Idempotent(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)

	user1 := encCreateUser(t, db, "flagrekey_idem")
	region := encCreateRegion(t, db, user1.ID, "test region for flag rekey idem")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user1.ID)
	}()

	// Create a secret with a signal group owner
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
	}
	if err := repo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
	}()

	// Flag rekey twice
	if err := repo.FlagRekeyForCaller(ctx, secret.ID, user1.ID); err != nil {
		t.Fatalf("First FlagRekeyForCaller failed: %v", err)
	}
	if err := repo.FlagRekeyForCaller(ctx, secret.ID, user1.ID); err != nil {
		t.Fatalf("Second FlagRekeyForCaller (idempotent) failed: %v", err)
	}

	// Verify flag is still set
	var flag bool
	if err := db.QueryRowContext(ctx, `
		SELECT rekey_needed FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user1.ID).Scan(&flag); err != nil {
		t.Fatalf("Failed to check rekey_needed: %v", err)
	}
	if !flag {
		t.Errorf("expected rekey_needed=TRUE after idempotent calls, got FALSE")
	}
}

// TestFlagRekeyForCaller_AppearsInPendingRekeys tests that a flagged row appears in another recipient's pending rekeys
func TestFlagRekeyForCaller_AppearsInPendingRekeys(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)

	user1 := encCreateUser(t, db, "pending_u1")
	user2 := encCreateUser(t, db, "pending_u2")
	region := encCreateRegion(t, db, user1.ID, "test region for pending rekeys")
	group := encCreateSignalGroup(t, db, region.ID, user1.ID)
	encAddMembers(t, db, group, user2.ID)

	// Create encryption keys for both users (required for GetPendingRekeys INNER JOIN)
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user1.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv1",
		KeySalt: "salt1_12345678901234", KeyIV: "iv1_123456789012",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})

	// Create a secret with both users having keys
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "dek_u2"},
	}
	if err := repo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", user1.ID, user2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", user1.ID, user2.ID)
	}()

	// Flag rekey for user1
	if err := repo.FlagRekeyForCaller(ctx, secret.ID, user1.ID); err != nil {
		t.Fatalf("FlagRekeyForCaller failed: %v", err)
	}

	// Get pending rekeys for user2 - should show user1 needing a rekey
	pendingRekeys, err := repo.GetPendingRekeys(ctx, user2.ID)
	if err != nil {
		t.Fatalf("GetPendingRekeys failed: %v", err)
	}

	// Find the rekey entry we just flagged
	found := false
	for _, pr := range pendingRekeys {
		if pr.SecretID == secret.ID && pr.TargetUserID == user1.ID {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected flagged rekey (secret=%s, user=%s) to appear in user2's pending rekeys, but it did not", secret.ID, user1.ID)
	}
}

// TestInsertMembershipPlaceholders tests that placeholder encrypted_secret_keys rows
// are inserted for users gaining access to a membership tier
func TestInsertMembershipPlaceholders(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)

	// Create test users
	user1 := encCreateUser(t, db, "member_u1")
	user2 := encCreateUser(t, db, "member_u2")
	userNoKeys := encCreateUser(t, db, "member_no_keys")

	// Create encryption keys for user1 and user2
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user1.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv1",
		KeySalt: "salt1_12345678901234", KeyIV: "iv1_123456789012",
	})
	_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	})
	// userNoKeys intentionally has no encryption keys

	// Create a group and region
	region := encCreateRegion(t, db, user1.ID, "test region for membership placeholders")
	groupReq := &models.CreateGroupRequest{
		Name:        "Test Group",
		Description: "Test group for membership placeholders",
		Visibility:  "listed",
		RegionIDs:   []string{region.ID},
		TopicTags:   []string{},
	}
	group, err := groupRepo.Create(ctx, groupReq, user1.ID)
	if err != nil {
		t.Fatalf("Failed to create test group: %v", err)
	}

	// Create signal groups with different access tiers
	sgMember := &models.SignalGroup{
		OwnerGroupID: strPtr(group.ID),
		GroupName:    "Test SG Member",
		CreatedBy:    strPtr(user1.ID),
		AccessTier:   models.AccessTierMember,
	}
	if err := sgRepo.Create(ctx, sgMember); err != nil {
		t.Fatalf("Failed to create member-tier signal group: %v", err)
	}

	sgTrusted := &models.SignalGroup{
		OwnerGroupID: strPtr(group.ID),
		GroupName:    "Test SG Trusted",
		CreatedBy:    strPtr(user1.ID),
		AccessTier:   models.AccessTierTrusted,
	}
	if err := sgRepo.Create(ctx, sgTrusted); err != nil {
		t.Fatalf("Failed to create trusted-tier signal group: %v", err)
	}

	// Create encrypted secrets for each signal group
	secretMember := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sgMember.ID),
		EncryptedPayload: "member_payload",
		EncryptionIV:     "member_iv",
		UpdatedBy:        user1.ID,
	}
	if err := secretRepo.Create(ctx, secretMember, []models.WrappedKeyEntry{{UserID: user1.ID, WrappedDEK: "dek_u1"}}); err != nil {
		t.Fatalf("Failed to create member secret: %v", err)
	}

	secretTrusted := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sgTrusted.ID),
		EncryptedPayload: "trusted_payload",
		EncryptionIV:     "trusted_iv",
		UpdatedBy:        user1.ID,
	}
	if err := secretRepo.Create(ctx, secretTrusted, []models.WrappedKeyEntry{{UserID: user1.ID, WrappedDEK: "dek_u1"}}); err != nil {
		t.Fatalf("Failed to create trusted secret: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (?, ?)", secretMember.ID, secretTrusted.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id IN (?, ?)", secretMember.ID, secretTrusted.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", user1.ID, user2.ID, userNoKeys.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", user1.ID, user2.ID, userNoKeys.ID)
	}()

	t.Run("inserts placeholder for member-tier access", func(t *testing.T) {
		// Add user2 as a non-admin, non-postcard-verified member
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at) VALUES (?, ?, ?, ?, ?, ?)",
				uuid.New().String(), group.ID, user2.ID, false, false, time.Now().UTC(),
			); err != nil {
				return fmt.Errorf("insert member: %w", err)
			}
			return secretRepo.InsertMembershipPlaceholders(ctx, tx, user2.ID, group.ID)
		})
		if err != nil {
			t.Fatalf("InsertMembershipPlaceholders failed: %v", err)
		}

		// Verify placeholder row was inserted for the member-tier secret
		var wrappedDEK, rekey string
		err = db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, user2.ID).Scan(&wrappedDEK, &rekey)
		if err != nil {
			t.Fatalf("Failed to check placeholder row: %v", err)
		}
		if wrappedDEK != "" {
			t.Errorf("expected empty wrapped_dek for placeholder, got %q", wrappedDEK)
		}
		if rekey != "1" {
			t.Errorf("expected rekey_needed=TRUE for placeholder, got %q", rekey)
		}

		// Verify no placeholder for trusted-tier secret (user doesn't have access yet)
		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretTrusted.ID, user2.ID).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count trusted-tier rows: %v", err)
		}
		if count != 0 {
			t.Errorf("expected no row for trusted-tier secret, but found %d rows", count)
		}
	})

	t.Run("skips user with no encryption keys", func(t *testing.T) {
		// Add userNoKeys as a member
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at) VALUES (?, ?, ?, ?, ?, ?)",
				uuid.New().String(), group.ID, userNoKeys.ID, false, false, time.Now().UTC(),
			); err != nil {
				return fmt.Errorf("insert member: %w", err)
			}
			return secretRepo.InsertMembershipPlaceholders(ctx, tx, userNoKeys.ID, group.ID)
		})
		if err != nil {
			t.Fatalf("InsertMembershipPlaceholders failed: %v", err)
		}

		// Verify no rows were inserted for the keyless user
		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?",
			userNoKeys.ID).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count rows for keyless user: %v", err)
		}
		if count != 0 {
			t.Errorf("expected no rows for user with no encryption keys, but found %d rows", count)
		}
	})

	t.Run("inserts multiple tier placeholders based on membership", func(t *testing.T) {
		// Create a new user with encryption keys
		user3 := encCreateUser(t, db, "member_u3")
		_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: user3.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv3",
			KeySalt: "salt3_12345678901234", KeyIV: "iv3_123456789012",
		})
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", user3.ID)
			_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group.ID, user3.ID)
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user3.ID)
		}()

		// Add user3 as admin (meets all tiers: member, trusted, admin_only)
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at) VALUES (?, ?, ?, ?, ?, ?)",
				uuid.New().String(), group.ID, user3.ID, true, false, time.Now().UTC(),
			); err != nil {
				return fmt.Errorf("insert admin member: %w", err)
			}
			return secretRepo.InsertMembershipPlaceholders(ctx, tx, user3.ID, group.ID)
		})
		if err != nil {
			t.Fatalf("InsertMembershipPlaceholders for admin failed: %v", err)
		}

		// Verify placeholder for both member-tier and trusted-tier secrets exist
		var countMember, countTrusted int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = '' AND rekey_needed = TRUE",
			secretMember.ID, user3.ID).Scan(&countMember)
		if err != nil {
			t.Fatalf("Failed to count member-tier placeholder: %v", err)
		}
		if countMember != 1 {
			t.Errorf("expected 1 placeholder for member-tier secret, found %d", countMember)
		}

		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = '' AND rekey_needed = TRUE",
			secretTrusted.ID, user3.ID).Scan(&countTrusted)
		if err != nil {
			t.Fatalf("Failed to count trusted-tier placeholder: %v", err)
		}
		if countTrusted != 1 {
			t.Errorf("expected 1 placeholder for trusted-tier secret, found %d", countTrusted)
		}
	})
}

// TestInsertMembershipPlaceholders_SuperuserExclusion verifies that superusers
// are excluded from membership placeholder creation
func TestInsertMembershipPlaceholders_SuperuserExclusion(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)

	// Create ordinary user and superuser
	ordinaryUser := encCreateUser(t, db, "superuser_test_ordinary")
	superuserUser := encCreateUser(t, db, "superuser_test_su")

	// Mark one as superuser
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuserUser.ID); err != nil {
		t.Fatalf("Failed to mark superuser: %v", err)
	}

	// Create encryption keys for both users
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: ordinaryUser.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv1",
		KeySalt: "salt_ord1234567", KeyIV: "iv_ord1234567",
	}); err != nil {
		t.Fatalf("Failed to create encryption key for ordinary user: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: superuserUser.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_su",
		KeySalt: "salt_su1234567", KeyIV: "iv_su1234567",
	}); err != nil {
		t.Fatalf("Failed to create encryption key for superuser: %v", err)
	}

	// Create a group and region
	region := encCreateRegion(t, db, ordinaryUser.ID, "test region for superuser exclusion")
	groupReq := &models.CreateGroupRequest{
		Name:        "Test Group for Superuser",
		Description: "Test group for superuser exclusion",
		Visibility:  "listed",
		RegionIDs:   []string{region.ID},
		TopicTags:   []string{},
	}
	group, err := groupRepo.Create(ctx, groupReq, ordinaryUser.ID)
	if err != nil {
		t.Fatalf("Failed to create test group: %v", err)
	}

	// Create a signal group
	sgMember := &models.SignalGroup{
		OwnerGroupID: strPtr(group.ID),
		GroupName:    "Test SG for Superuser",
		CreatedBy:    strPtr(ordinaryUser.ID),
		AccessTier:   models.AccessTierMember,
	}
	if err := sgRepo.Create(ctx, sgMember); err != nil {
		t.Fatalf("Failed to create signal group: %v", err)
	}

	// Create encrypted secret
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sgMember.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test",
		UpdatedBy:        ordinaryUser.ID,
	}
	if err := secretRepo.Create(ctx, secret, []models.WrappedKeyEntry{{UserID: ordinaryUser.ID, WrappedDEK: "dek_u1"}}); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", ordinaryUser.ID, superuserUser.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", ordinaryUser.ID, superuserUser.ID)
	}()

	t.Run("ordinary member gets placeholder", func(t *testing.T) {
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			return secretRepo.InsertMembershipPlaceholders(ctx, tx, ordinaryUser.ID, group.ID)
		})
		if err != nil {
			t.Fatalf("InsertMembershipPlaceholders failed: %v", err)
		}

		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secret.ID, ordinaryUser.ID).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count placeholders for ordinary user: %v", err)
		}
		if count != 1 {
			t.Errorf("expected 1 placeholder for ordinary user, got %d", count)
		}
	})

	t.Run("superuser gets no placeholder", func(t *testing.T) {
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at) VALUES (?, ?, ?, ?, ?, ?)",
				uuid.New().String(), group.ID, superuserUser.ID, false, false, time.Now().UTC(),
			); err != nil {
				return fmt.Errorf("insert member: %w", err)
			}
			return secretRepo.InsertMembershipPlaceholders(ctx, tx, superuserUser.ID, group.ID)
		})
		if err != nil {
			t.Fatalf("InsertMembershipPlaceholders failed: %v", err)
		}

		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secret.ID, superuserUser.ID).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count placeholders for superuser: %v", err)
		}
		if count != 0 {
			t.Errorf("expected 0 placeholders for superuser, got %d", count)
		}
	})
}

// TestGetPendingRekeys_SuperuserExclusion verifies that superusers are excluded
// from GetPendingRekeys results
func TestGetPendingRekeys_SuperuserExclusion(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	// Create users: ordinary1, ordinary2, and superuser
	ordinary1 := encCreateUser(t, db, "rekey_su_ord1")
	ordinary2 := encCreateUser(t, db, "rekey_su_ord2")
	superuser := encCreateUser(t, db, "rekey_su_super")

	// Mark one as superuser
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuser.ID); err != nil {
		t.Fatalf("Failed to mark superuser: %v", err)
	}

	region := encCreateRegion(t, db, ordinary1.ID, "Rekey Superuser Region")
	group := encCreateSignalGroup(t, db, region.ID, ordinary1.ID)
	encAddMembers(t, db, group, ordinary2.ID, superuser.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", ordinary1.ID, ordinary2.ID, superuser.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", ordinary1.ID, ordinary2.ID, superuser.ID)
	}()

	// Create encryption keys for all three users
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: ordinary1.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
		KeySalt: "salt_ord1234567", KeyIV: "iv_ord1234567",
	}); err != nil {
		t.Fatalf("Failed to create key for ordinary1: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: ordinary2.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
		KeySalt: "salt_ord2234567", KeyIV: "iv_ord2234567",
	}); err != nil {
		t.Fatalf("Failed to create key for ordinary2: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: superuser.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
		KeySalt: "salt_su1234567", KeyIV: "iv_su1234567",
	}); err != nil {
		t.Fatalf("Failed to create key for superuser: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test",
		UpdatedBy:        ordinary1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: ordinary1.ID, WrappedDEK: "dek_u1"},
		{UserID: ordinary2.ID, WrappedDEK: "dek_u2"},
		{UserID: superuser.ID, WrappedDEK: "dek_su"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Flag all three for rekey
	if err := secretRepo.FlagRekeyForUser(ctx, ordinary2.ID); err != nil {
		t.Fatalf("Failed to flag ordinary2 for rekey: %v", err)
	}
	if err := secretRepo.FlagRekeyForUser(ctx, superuser.ID); err != nil {
		t.Fatalf("Failed to flag superuser for rekey: %v", err)
	}

	// Get pending rekeys from ordinary1's perspective
	rekeys, err := secretRepo.GetPendingRekeys(ctx, ordinary1.ID)
	if err != nil {
		t.Fatalf("Failed to get pending rekeys: %v", err)
	}

	// Should have exactly 1 rekey (ordinary2), not superuser
	if len(rekeys) != 1 {
		t.Fatalf("expected 1 pending rekey (ordinary2 only), got %d", len(rekeys))
	}
	if rekeys[0].TargetUserID != ordinary2.ID {
		t.Errorf("expected target user %s, got %s", ordinary2.ID, rekeys[0].TargetUserID)
	}

	// Verify superuser is NOT in the results
	for _, rekey := range rekeys {
		if rekey.TargetUserID == superuser.ID {
			t.Errorf("superuser should not be in pending rekeys, but was found")
		}
	}
}

// TestSubmitRekey_SuperuserExclusion verifies that SubmitRekey prevents updates
// for superusers, blocking forged/stale submissions
func TestSubmitRekey_SuperuserExclusion(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	ordinary := encCreateUser(t, db, "submit_rekey_ordinary")
	superuser := encCreateUser(t, db, "submit_rekey_super")

	// Mark one as superuser
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuser.ID); err != nil {
		t.Fatalf("Failed to mark superuser: %v", err)
	}

	region := encCreateRegion(t, db, ordinary.ID, "Submit Rekey Superuser Region")
	group := encCreateSignalGroup(t, db, region.ID, ordinary.ID)
	helper := encCreateUser(t, db, "submit_rekey_helper")
	encAddMembers(t, db, group, superuser.ID, helper.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", ordinary.ID, superuser.ID, helper.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", ordinary.ID, superuser.ID, helper.ID)
	}()

	// Create encryption keys for both users
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: ordinary.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_ord",
		KeySalt: "salt_ord1234567", KeyIV: "iv_ord1234567",
	}); err != nil {
		t.Fatalf("Failed to create key for ordinary: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: superuser.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_su",
		KeySalt: "salt_su1234567", KeyIV: "iv_su1234567",
	}); err != nil {
		t.Fatalf("Failed to create key for superuser: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: helper.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_helper",
		KeySalt: "salt_helper1234", KeyIV: "iv_helper1234",
	}); err != nil {
		t.Fatalf("Failed to create key for helper: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test",
		UpdatedBy:        ordinary.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: ordinary.ID, WrappedDEK: "dek_ord"},
		{UserID: superuser.ID, WrappedDEK: "dek_su_old"},
		{UserID: helper.ID, WrappedDEK: "dek_helper"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Flag superuser for rekey
	if err := secretRepo.FlagRekeyForUser(ctx, superuser.ID); err != nil {
		t.Fatalf("Failed to flag superuser for rekey: %v", err)
	}

	t.Run("ordinary user rekey succeeds", func(t *testing.T) {
		if err := secretRepo.FlagRekeyForUser(ctx, ordinary.ID); err != nil {
			t.Fatalf("Failed to flag ordinary user for rekey: %v", err)
		}
		err := secretRepo.SubmitRekey(ctx, secret.ID, helper.ID, ordinary.ID, "dek_ord_new")
		if err != nil {
			t.Errorf("SubmitRekey for ordinary user failed: %v", err)
		}

		// Verify the rekey was applied
		dek, err := secretRepo.GetWrappedDEK(ctx, secret.ID, ordinary.ID)
		if err != nil {
			t.Fatalf("Failed to get DEK: %v", err)
		}
		if dek != "dek_ord_new" {
			t.Errorf("expected 'dek_ord_new', got '%s'", dek)
		}
	})

	t.Run("superuser rekey fails and preserves old key", func(t *testing.T) {
		// Attempt to submit rekey for superuser (simulating forged/stale submission)
		err := secretRepo.SubmitRekey(ctx, secret.ID, helper.ID, superuser.ID, "dek_su_forged")
		if err == nil {
			t.Error("SubmitRekey for superuser should have failed, but succeeded")
		}

		// Verify the old key is still there, not overwritten
		dek, err := secretRepo.GetWrappedDEK(ctx, secret.ID, superuser.ID)
		if err != nil {
			t.Fatalf("Failed to get DEK: %v", err)
		}
		if dek != "dek_su_old" {
			t.Errorf("superuser's old key should be preserved, expected 'dek_su_old', got '%s'", dek)
		}
	})
}

// TestSubmitRekey_PromotionRace verifies that a user promoted to superuser between
// discovery (GetPendingRekeys) and submission (SubmitRekey) cannot receive a wrapped key.
func TestSubmitRekey_PromotionRace(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	caller := encCreateUser(t, db, "promotion_race_caller")
	target := encCreateUser(t, db, "promotion_race_target")

	region := encCreateRegion(t, db, caller.ID, "Promotion Race Region")
	group := encCreateSignalGroup(t, db, region.ID, caller.ID)
	encAddMembers(t, db, group, target.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", caller.ID, target.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", caller.ID, target.ID)
	}()

	// Create encryption keys for both users
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: caller.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_caller",
		KeySalt: "salt_caller123", KeyIV: "iv_caller12",
	}); err != nil {
		t.Fatalf("Failed to create caller key: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: target.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv_target",
		KeySalt: "salt_target123", KeyIV: "iv_target12",
	}); err != nil {
		t.Fatalf("Failed to create target key: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test_123456789",
		UpdatedBy:        caller.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: caller.ID, WrappedDEK: "dek_caller"},
		{UserID: target.ID, WrappedDEK: "dek_target_old"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Flag target for rekey
	if err := secretRepo.FlagRekeyForUser(ctx, target.ID); err != nil {
		t.Fatalf("Failed to flag rekey: %v", err)
	}

	// Discover pending rekeys (target is still ordinary at this point)
	pendings, err := secretRepo.GetPendingRekeys(ctx, caller.ID)
	if err != nil {
		t.Fatalf("Failed to get pending rekeys: %v", err)
	}

	// Verify the target is in the pending list
	found := false
	for _, p := range pendings {
		if p.TargetUserID == target.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("Target not found in pending rekeys before promotion")
	}

	// NOW promote target to superuser (simulating race condition)
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", target.ID); err != nil {
		t.Fatalf("Failed to promote target to superuser: %v", err)
	}

	// Try to submit rekey for the now-superuser target
	// The write boundary should reject this submission
	err = secretRepo.SubmitRekey(ctx, secret.ID, caller.ID, target.ID, "dek_target_forged")
	if err == nil {
		t.Error("SubmitRekey for promoted-to-superuser should have failed, but succeeded")
	}

	// Verify the old key is still there, not overwritten
	dek, err := secretRepo.GetWrappedDEK(ctx, secret.ID, target.ID)
	if err != nil {
		t.Fatalf("Failed to get DEK: %v", err)
	}
	if dek != "dek_target_old" {
		t.Errorf("target's old key should be preserved after race, expected 'dek_target_old', got '%s'", dek)
	}

	// Verify rekey_needed is still TRUE (submission didn't take effect)
	var stillNeeded bool
	if err := db.QueryRowContext(ctx,
		"SELECT rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
		secret.ID, target.ID).Scan(&stillNeeded); err != nil {
		t.Fatalf("Failed to check rekey_needed: %v", err)
	}
	if !stillNeeded {
		t.Error("rekey_needed should remain TRUE after rejected submission")
	}
}

// TestInsertMembershipPlaceholders_RealCallPath verifies that InsertMembershipPlaceholders
// correctly excludes superusers when called through real code paths like GroupRepository.AddMember.
// This exercises the actual use case where group members with encryption keys get placeholders,
// but superusers are excluded from placeholder creation.
func TestInsertMembershipPlaceholders_RealCallPath(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	groupRepo := NewGroupRepository(db)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	sgRepo := NewSignalGroupRepository(db)

	// Create users: creator, ordinary, and superuser
	creator := encCreateUser(t, db, "callpath_creator")
	ordinaryMember := encCreateUser(t, db, "callpath_ordinary")
	superuserMember := encCreateUser(t, db, "callpath_superuser")

	// Mark one as superuser
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuserMember.ID); err != nil {
		t.Fatalf("Failed to mark superuser: %v", err)
	}

	// Create encryption keys for users (before they join groups)
	for _, user := range []*models.User{creator, ordinaryMember, superuserMember} {
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: user.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
			KeySalt: "salt_callpath_" + user.ID[:6], KeyIV: "iv_cp_" + user.ID[:6],
		}); err != nil {
			t.Fatalf("Failed to create encryption key: %v", err)
		}
	}

	// Create a region and group
	region := encCreateRegion(t, db, creator.ID, "CallPath Region")
	groupReq := &models.CreateGroupRequest{
		Name:        "CallPath Test Group",
		Description: "Test group for call path verification",
		Visibility:  "listed",
		RegionIDs:   []string{region.ID},
		TopicTags:   []string{},
	}
	group, err := groupRepo.Create(ctx, groupReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Create a signal group with a secret
	sg := &models.SignalGroup{
		OwnerGroupID: strPtr(group.ID),
		GroupName:    "CallPath SG",
		CreatedBy:    strPtr(creator.ID),
		AccessTier:   models.AccessTierMember,
	}
	if err := sgRepo.Create(ctx, sg); err != nil {
		t.Fatalf("Failed to create signal group: %v", err)
	}

	// Create encrypted secret with only creator's key (ordinary and superuser don't have keys yet)
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(sg.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test",
		UpdatedBy:        creator.ID,
	}
	if err := secretRepo.Create(ctx, secret, []models.WrappedKeyEntry{{UserID: creator.ID, WrappedDEK: "dek_creator"}}); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", creator.ID, ordinaryMember.ID, superuserMember.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id IN (SELECT id FROM signal_groups WHERE owner_group_id = ?))", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id IN (SELECT id FROM signal_groups WHERE owner_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_regions WHERE group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", creator.ID, ordinaryMember.ID, superuserMember.ID)
	}()

	// Use AddMember (real code path) to add ordinary member - should get placeholder
	if err := groupRepo.AddMember(ctx, group.ID, ordinaryMember.ID, false, false); err != nil {
		t.Fatalf("Failed to add ordinary member: %v", err)
	}

	var ordinaryCount int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
		secret.ID, ordinaryMember.ID).Scan(&ordinaryCount); err != nil {
		t.Fatalf("Failed to count placeholders for ordinary member: %v", err)
	}
	if ordinaryCount != 1 {
		t.Errorf("expected 1 placeholder for ordinary member added via AddMember, got %d", ordinaryCount)
	}

	// Use AddMember (real code path) to add superuser - should NOT get placeholder
	if err := groupRepo.AddMember(ctx, group.ID, superuserMember.ID, false, false); err != nil {
		t.Fatalf("Failed to add superuser: %v", err)
	}

	var superCount int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
		secret.ID, superuserMember.ID).Scan(&superCount); err != nil {
		t.Fatalf("Failed to count placeholders for superuser: %v", err)
	}
	if superCount != 0 {
		t.Errorf("expected 0 placeholders for superuser added via AddMember, got %d", superCount)
	}
}

func TestEncryptedSecretRepository_GroupRotation_ExcludesSuperusers(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	ordinaryUser := createConnectionTestUser(t, db, "grot_ord")
	superuserID := createConnectionTestUser(t, db, "grot_super")
	regionID := createConnectionTestRegion(t, db, "GroupRotation Region")
	groupID := createConnectionTestGroup(t, db, "GroupRotation Group", ordinaryUser, regionID)
	encAddGroupMember(t, db, groupID, superuserID, false)

	// Create encryption keys for both users
	for _, u := range []struct{ id, pub string }{
		{ordinaryUser, "pub_grot_ord"},
		{superuserID, "pub_grot_super"},
	} {
		_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u.id, PublicKey: u.pub,
			WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
		})
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", ordinaryUser, superuserID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		cleanupConnectionTest(t, db, []string{groupID}, []string{ordinaryUser, superuserID}, []string{regionID}, nil)
	})

	// Create signal group and secret with both users as recipients
	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "GroupRotation SG",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &ordinaryUser,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("CreateForOwnerGroup failed: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "grot_old_payload",
		EncryptionIV:     "grot_old_iv_12345",
		UpdatedBy:        ordinaryUser,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "dek_grot_ord"},
		{UserID: superuserID, WrappedDEK: "dek_grot_super"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	t.Run("recipient promotion between list and submit", func(t *testing.T) {
		// First, flag ordinaryUser for rotation with superuserID still ordinary
		if err := db.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
				UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE
				WHERE secret_id = ? AND user_id = ?`, secret.ID, ordinaryUser)
			return err
		}); err != nil {
			t.Fatalf("flag rotation failed: %v", err)
		}

		// ordinaryUser discovers the rotation with superuserID still ordinary
		rotations, err := secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations failed: %v", err)
		}
		if len(rotations) != 1 {
			t.Fatalf("expected 1 pending rotation, got %d", len(rotations))
		}

		r := rotations[0]
		recipientIDs := make(map[string]bool)
		for _, rec := range r.Recipients {
			recipientIDs[rec.UserID] = true
		}
		if !recipientIDs[ordinaryUser] {
			t.Error("ordinaryUser must be in recipients before promotion")
		}
		if !recipientIDs[superuserID] {
			t.Error("superuserID must be in recipients before promotion")
		}

		// Now promote superuserID to superuser BETWEEN list and submit
		if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuserID); err != nil {
			t.Fatalf("promote to superuser failed: %v", err)
		}

		// Submission INCLUDING the now-superuser must fail without changing the payload/keys
		badKeys := []models.WrappedKeyEntry{
			{UserID: ordinaryUser, WrappedDEK: "dek_grot_ord"},
			{UserID: superuserID, WrappedDEK: "dek_grot_super"},
		}
		err = secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "grot_stale_payload", "grot_stale_iv", badKeys)
		if err == nil {
			t.Fatal("expected submission to fail when including a promoted superuser")
		}

		// Verify payload and keys are unchanged after failed submission
		s, err := secretRepo.GetByID(ctx, secret.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if s.EncryptedPayload != "grot_old_payload" {
			t.Error("payload must be unchanged after failed submission with promoted superuser")
		}

		// Verify both keys still exist
		if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, ordinaryUser); err != nil {
			t.Error("ordinaryUser key must still exist after failed submission")
		}
		if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, superuserID); err != nil {
			t.Error("superuserID key must still exist after failed submission")
		}

		// Submission WITHOUT the superuser must succeed
		goodKeys := []models.WrappedKeyEntry{
			{UserID: ordinaryUser, WrappedDEK: "new_dek_grot_ord"},
		}
		if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "grot_new_payload", "grot_new_iv_1234", goodKeys); err != nil {
			t.Fatalf("SubmitGroupRotation failed: %v", err)
		}

		// Superuser must have no key after successful rotation
		if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, superuserID); err == nil {
			t.Error("superuser must not have a key after rotation")
		}
	})

	t.Run("caller promotion during rotation is rejected", func(t *testing.T) {
		// Reset the secret for this test
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)

		// Demote superuserID back to normal
		if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = FALSE WHERE id = ?", superuserID); err != nil {
			t.Fatalf("demote from superuser failed: %v", err)
		}

		// Demote ordinaryUser if it was promoted in previous subtest
		if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = FALSE WHERE id = ?", ordinaryUser); err != nil {
			t.Fatalf("demote ordinaryUser failed: %v", err)
		}

		// Create fresh secret with ordinary caller
		secret2 := &models.EncryptedSecret{
			SecretType:       models.SecretTypeSignalInvite,
			SignalGroupID:    &sg.ID,
			EncryptedPayload: "grot_payload2",
			EncryptionIV:     "grot_iv2_123456",
			UpdatedBy:        ordinaryUser,
		}
		wrappedKeys2 := []models.WrappedKeyEntry{
			{UserID: ordinaryUser, WrappedDEK: "dek_grot_ord2"},
		}
		if err := secretRepo.Create(ctx, secret2, wrappedKeys2); err != nil {
			t.Fatalf("Create failed: %v", err)
		}

		// Flag ordinaryUser for rotation
		if err := db.Transaction(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `
				UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE
				WHERE secret_id = ? AND user_id = ?`, secret2.ID, ordinaryUser)
			return err
		}); err != nil {
			t.Fatalf("flag rotation failed: %v", err)
		}

		// ordinaryUser should see pending rotation
		rotations, err := secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations failed: %v", err)
		}
		if len(rotations) == 0 {
			t.Fatal("expected pending rotation for ordinaryUser")
		}

		// Now promote ordinaryUser to superuser
		if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", ordinaryUser); err != nil {
			t.Fatalf("promote to superuser failed: %v", err)
		}

		// Submit must fail: caller is now a superuser (checked with locking read)
		badKeys := []models.WrappedKeyEntry{
			{UserID: ordinaryUser, WrappedDEK: "bad_dek"},
		}
		err = secretRepo.SubmitGroupRotation(ctx, secret2.ID, ordinaryUser, "grot_payload_new", "grot_iv_new", badKeys)
		if err == nil || !strings.Contains(err.Error(), "no pending group rotation") {
			t.Fatalf("expected not-pending error when caller becomes superuser, got %v", err)
		}

		// Discovery must agree: a superuser caller is offered no rotations
		rotations, err = secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations failed: %v", err)
		}
		if len(rotations) != 0 {
			t.Errorf("superuser caller must see 0 pending rotations, got %d", len(rotations))
		}

		// Secret state must be unchanged
		s, err := secretRepo.GetByID(ctx, secret2.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if s.EncryptedPayload != "grot_payload2" {
			t.Error("secret payload must be unchanged after rejected submission")
		}
	})
}

func TestEncryptedSecretRepository_GroupRotation_LegacySuperuserRows(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	ordinaryUser := createConnectionTestUser(t, db, "legacy_ord")
	legacySuperuser := createConnectionTestUser(t, db, "legacy_super")
	regionID := createConnectionTestRegion(t, db, "Legacy Region")
	groupID := createConnectionTestGroup(t, db, "Legacy Group", ordinaryUser, regionID)

	// Create encryption keys
	for _, u := range []struct{ id, pub string }{
		{ordinaryUser, "pub_legacy_ord"},
		{legacySuperuser, "pub_legacy_super"},
	} {
		_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u.id, PublicKey: u.pub,
			WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
		})
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", ordinaryUser, legacySuperuser)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		cleanupConnectionTest(t, db, []string{groupID}, []string{ordinaryUser, legacySuperuser}, []string{regionID}, nil)
	})

	// Create signal group and secret with both users
	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Legacy SG",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &ordinaryUser,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("CreateForOwnerGroup failed: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "legacy_payload",
		EncryptionIV:     "legacy_iv_123456",
		UpdatedBy:        ordinaryUser,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "dek_legacy_ord"},
		{UserID: legacySuperuser, WrappedDEK: "dek_legacy_super"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// legacySuperuser becomes a superuser AFTER the secret was created
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", legacySuperuser); err != nil {
		t.Fatalf("promote to superuser failed: %v", err)
	}

	// Flag ordinaryUser for rotation
	if _, err := db.ExecContext(ctx, `
		UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE
		WHERE secret_id = ? AND user_id = ?`, secret.ID, ordinaryUser); err != nil {
		t.Fatalf("flag rotation failed: %v", err)
	}

	// ordinaryUser discovers the rotation but does NOT see the superuser in recipients
	rotations, err := secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
	if err != nil {
		t.Fatalf("GetPendingGroupRotations failed: %v", err)
	}
	if len(rotations) != 1 {
		t.Fatalf("expected 1 pending rotation, got %d", len(rotations))
	}

	r := rotations[0]
	recipientIDs := make(map[string]bool)
	for _, rec := range r.Recipients {
		recipientIDs[rec.UserID] = true
	}
	if !recipientIDs[ordinaryUser] {
		t.Error("ordinaryUser must be in recipients")
	}
	if recipientIDs[legacySuperuser] {
		t.Error("legacy superuser must be excluded from recipients")
	}

	// Submission including the legacy superuser must fail
	badKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "dek_legacy_ord"},
		{UserID: legacySuperuser, WrappedDEK: "dek_legacy_super"},
	}
	err = secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "legacy_bad_payload", "legacy_bad_iv", badKeys)
	if err == nil {
		t.Fatal("expected submission to fail when including legacy superuser")
	}

	// Verify payload and keys are unchanged after failed submission
	s, err := secretRepo.GetByID(ctx, secret.ID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if s.EncryptedPayload != "legacy_payload" {
		t.Error("payload must be unchanged after failed submission with legacy superuser")
	}

	// Verify both keys still exist
	if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, ordinaryUser); err != nil {
		t.Error("ordinaryUser key must still exist after failed submission")
	}
	if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, legacySuperuser); err != nil {
		t.Error("legacySuperuser key must still exist after failed submission")
	}

	// Submit with only ordinaryUser must succeed
	newKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "new_dek_legacy_ord"},
	}
	if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "legacy_new_payload", "legacy_new_iv_12", newKeys); err != nil {
		t.Fatalf("SubmitGroupRotation failed: %v", err)
	}

	// Legacy superuser must have no key after rotation
	if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, legacySuperuser); err == nil {
		t.Error("legacy superuser must not have a key after rotation")
	}
}

func TestEncryptedSecretRepository_GroupRotation_NoEmptyRecipientGuarantee(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	ordinaryUser := createConnectionTestUser(t, db, "noep_ord")
	superuserID := createConnectionTestUser(t, db, "noep_super")
	regionID := createConnectionTestRegion(t, db, "NoEmptyRecipient Region")
	groupID := createConnectionTestGroup(t, db, "NoEmptyRecipient Group", ordinaryUser, regionID)

	// Create encryption keys
	for _, u := range []struct{ id, pub string }{
		{ordinaryUser, "pub_noep_ord"},
		{superuserID, "pub_noep_super"},
	} {
		_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u.id, PublicKey: u.pub,
			WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
		})
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", ordinaryUser, superuserID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		cleanupConnectionTest(t, db, []string{groupID}, []string{ordinaryUser, superuserID}, []string{regionID}, nil)
	})

	// Create signal group with only one ordinary user
	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "NoEmptyRecipient SG",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &ordinaryUser,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("CreateForOwnerGroup failed: %v", err)
	}

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "noep_payload",
		EncryptionIV:     "noep_iv_123456",
		UpdatedBy:        ordinaryUser,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "dek_noep_ord"},
		{UserID: superuserID, WrappedDEK: "dek_noep_super"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// The only other key holder is a legacy superuser row
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuserID); err != nil {
		t.Fatalf("promote to superuser failed: %v", err)
	}

	// Flag for rotation (single ordinary survivor)
	if _, err := db.ExecContext(ctx, `
		UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE
		WHERE secret_id = ? AND user_id = ?`, secret.ID, ordinaryUser); err != nil {
		t.Fatalf("flag rotation failed: %v", err)
	}

	// ordinaryUser sees pending rotation with themselves as the only recipient
	rotations, err := secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
	if err != nil {
		t.Fatalf("GetPendingGroupRotations failed: %v", err)
	}
	if len(rotations) != 1 {
		t.Fatalf("expected 1 pending rotation, got %d", len(rotations))
	}

	if len(rotations[0].Recipients) != 1 || rotations[0].Recipients[0].UserID != ordinaryUser {
		t.Fatalf("recipients must be only the ordinary survivor, got %+v", rotations[0].Recipients)
	}

	assertIntact := func(label string) {
		t.Helper()
		s, err := secretRepo.GetByID(ctx, secret.ID)
		if err != nil {
			t.Fatalf("%s: GetByID failed: %v", label, err)
		}
		if s.EncryptedPayload != "noep_payload" {
			t.Errorf("%s: payload must be unchanged, got %q", label, s.EncryptedPayload)
		}
		for _, uid := range []string{ordinaryUser, superuserID} {
			if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, uid); err != nil {
				t.Errorf("%s: key for %s must still exist: %v", label, uid, err)
			}
		}
	}

	// Empty wrapped_keys must be rejected and must not delete the only usable payload
	if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "noep_empty_payload", "noep_empty_iv_12", nil); err == nil {
		t.Fatal("expected empty wrapped_keys submission to fail")
	}
	assertIntact("empty submission")

	// Caller promoted before submit: rejected, and discovery offers nothing
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", ordinaryUser); err != nil {
		t.Fatalf("promote caller failed: %v", err)
	}
	err = secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "noep_promoted_payload", "noep_promoted_iv_", []models.WrappedKeyEntry{})
	if err == nil || !strings.Contains(err.Error(), "no pending group rotation") {
		t.Fatalf("expected not-pending error for promoted caller, got %v", err)
	}
	assertIntact("promoted caller")
	if rotations, err = secretRepo.GetPendingGroupRotations(ctx, ordinaryUser); err != nil || len(rotations) != 0 {
		t.Fatalf("promoted caller must see 0 rotations, got %d (err %v)", len(rotations), err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = FALSE WHERE id = ?", ordinaryUser); err != nil {
		t.Fatalf("demote caller failed: %v", err)
	}

	// Submit with correct recipient must succeed
	newKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "new_dek_noep_ord"},
	}
	if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "noep_new_payload", "noep_new_iv_12", newKeys); err != nil {
		t.Fatalf("SubmitGroupRotation failed: %v", err)
	}

	// Verify payload updated (only usable encrypted version is available)
	s, err := secretRepo.GetByID(ctx, secret.ID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if s.EncryptedPayload != "noep_new_payload" {
		t.Errorf("expected new payload, got %s", s.EncryptedPayload)
	}
}

func TestEncryptedSecretRepository_GroupRotation_ConnectionScoped(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	ordinaryUser := createConnectionTestUser(t, db, "connscope_ord")
	legacySuperuser := createConnectionTestUser(t, db, "connscope_super")
	promotedRecipient := createConnectionTestUser(t, db, "connscope_promo")
	regionID := createConnectionTestRegion(t, db, "ConnScope Region")
	groupID := createConnectionTestGroup(t, db, "ConnScope Group", ordinaryUser, regionID)
	encAddGroupMember(t, db, groupID, legacySuperuser, false)
	encAddGroupMember(t, db, groupID, promotedRecipient, false)
	connID := uuid.New().String()

	// Create encryption keys
	for _, u := range []struct{ id, pub string }{
		{ordinaryUser, "pub_connscope_ord"},
		{legacySuperuser, "pub_connscope_super"},
		{promotedRecipient, "pub_connscope_promo"},
	} {
		_ = ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u.id, PublicKey: u.pub,
			WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
		})
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", ordinaryUser, legacySuperuser, promotedRecipient)
		cleanupConnectionTest(t, db, []string{groupID}, []string{ordinaryUser, legacySuperuser, promotedRecipient}, []string{regionID}, []string{connID})
	})

	// Create a connection in the database
	if _, err := db.ExecContext(ctx, `
		INSERT INTO connections (id, name, created_at)
		VALUES (?, ?, NOW())
	`, connID, "Test Connection"); err != nil {
		t.Fatalf("Failed to create connection: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, groupID); err != nil {
		t.Fatalf("Failed to add the group to the connection: %v", err)
	}

	// Create a signal group scoped to the connection
	sg := &models.SignalGroup{
		ConnectionID: &connID,
		GroupName:    "ConnScope SG",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &ordinaryUser,
	}
	if err := sgRepo.Create(ctx, sg); err != nil {
		t.Fatalf("Create signal group failed: %v", err)
	}

	// Create an encrypted secret for the connection signal group
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "connscope_payload",
		EncryptionIV:     "connscope_iv_1234",
		UpdatedBy:        ordinaryUser,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "dek_connscope_ord"},
		{UserID: legacySuperuser, WrappedDEK: "dek_connscope_super"},
		{UserID: promotedRecipient, WrappedDEK: "dek_connscope_promo"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// legacySuperuser becomes a superuser AFTER the secret was created
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", legacySuperuser); err != nil {
		t.Fatalf("promote to superuser failed: %v", err)
	}

	// Flag ordinaryUser for rotation
	if _, err := db.ExecContext(ctx, `
		UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE
		WHERE secret_id = ? AND user_id = ?`, secret.ID, ordinaryUser); err != nil {
		t.Fatalf("flag rotation failed: %v", err)
	}

	// ordinaryUser discovers the rotation but does NOT see the superuser in recipients
	rotations, err := secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
	if err != nil {
		t.Fatalf("GetPendingGroupRotations failed: %v", err)
	}
	if len(rotations) != 1 {
		t.Fatalf("expected 1 pending rotation, got %d", len(rotations))
	}

	r := rotations[0]
	// Verify this is a connection-scoped rotation (has connection_id, not group_id)
	if r.ConnectionID == nil {
		t.Error("connection_id must be set for connection-scoped secret")
	}

	recipientIDs := make(map[string]bool)
	for _, rec := range r.Recipients {
		recipientIDs[rec.UserID] = true
	}
	if !recipientIDs[ordinaryUser] {
		t.Error("ordinaryUser must be in recipients")
	}
	if recipientIDs[legacySuperuser] {
		t.Error("legacy superuser must be excluded from recipients in connection-scoped rotation")
	}

	if !recipientIDs[promotedRecipient] {
		t.Error("promotedRecipient is still ordinary at list time and must be a recipient")
	}

	// promotedRecipient is promoted AFTER discovery but BEFORE submit
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", promotedRecipient); err != nil {
		t.Fatalf("promote recipient failed: %v", err)
	}

	// Stale submission that still includes the now-superuser must be rejected
	staleKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "stale_dek_connscope_ord"},
		{UserID: promotedRecipient, WrappedDEK: "stale_dek_connscope_promo"},
	}
	if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "connscope_stale_payload", "connscope_stale_iv", staleKeys); err == nil {
		t.Fatal("expected stale submission including promoted recipient to fail")
	}

	// Payload and all keys must be unchanged
	s, err := secretRepo.GetByID(ctx, secret.ID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if s.EncryptedPayload != "connscope_payload" {
		t.Errorf("payload must be unchanged after rejected submission, got %q", s.EncryptedPayload)
	}
	for uid, want := range map[string]string{
		ordinaryUser:      "dek_connscope_ord",
		legacySuperuser:   "dek_connscope_super",
		promotedRecipient: "dek_connscope_promo",
	} {
		got, err := secretRepo.GetWrappedDEK(ctx, secret.ID, uid)
		if err != nil {
			t.Fatalf("key for %s must still exist after rejected submission: %v", uid, err)
		}
		if got != want {
			t.Errorf("key for %s changed after rejected submission: got %q want %q", uid, got, want)
		}
	}

	// Refreshed discovery now lists only ordinaryUser
	rotations, err = secretRepo.GetPendingGroupRotations(ctx, ordinaryUser)
	if err != nil {
		t.Fatalf("GetPendingGroupRotations (refresh) failed: %v", err)
	}
	if len(rotations) != 1 {
		t.Fatalf("expected 1 pending rotation after refresh, got %d", len(rotations))
	}
	if len(rotations[0].Recipients) != 1 || rotations[0].Recipients[0].UserID != ordinaryUser {
		t.Fatalf("refreshed recipients must be only ordinaryUser, got %+v", rotations[0].Recipients)
	}

	// Refreshed submission with only the remaining ordinary recipient succeeds
	newKeys := []models.WrappedKeyEntry{
		{UserID: ordinaryUser, WrappedDEK: "new_dek_connscope_ord"},
	}
	if err := secretRepo.SubmitGroupRotation(ctx, secret.ID, ordinaryUser, "connscope_new_payload", "connscope_new_iv", newKeys); err != nil {
		t.Fatalf("SubmitGroupRotation failed: %v", err)
	}

	// Neither operator may hold a key after rotation
	for _, uid := range []string{legacySuperuser, promotedRecipient} {
		if _, err := secretRepo.GetWrappedDEK(ctx, secret.ID, uid); err == nil {
			t.Errorf("superuser %s must not have a key after connection-scoped rotation", uid)
		}
	}

	s, err = secretRepo.GetByID(ctx, secret.ID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if s.EncryptedPayload != "connscope_new_payload" {
		t.Errorf("expected new payload 'connscope_new_payload', got '%s'", s.EncryptedPayload)
	}
}

func TestEncryptedSecretRepository_DeleteSuperuserKeys(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	promoted := encCreateUser(t, db, "delsu_promoted")
	other := encCreateUser(t, db, "delsu_other")
	region := encCreateRegion(t, db, other.ID, "DelSu Region")
	group := encCreateSignalGroup(t, db, region.ID, other.ID)

	var secretIDs []string
	defer func() {
		for _, id := range secretIDs {
			_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", id)
			_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", id)
		}
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", promoted.ID, other.ID)
	}()

	// A region group secret (wrapped row) and a real connection-scoped secret (placeholder row)
	connID := uuid.New().String()
	if _, err := db.ExecContext(ctx, `INSERT INTO connections (id, name, created_at) VALUES (?, ?, NOW())`, connID, "DelSu Connection"); err != nil {
		t.Fatalf("Failed to create connection: %v", err)
	}
	connGroup := &models.SignalGroup{
		ConnectionID: &connID,
		GroupName:    "DelSu Conn SG",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &other.ID,
	}
	if err := NewSignalGroupRepository(db).Create(ctx, connGroup); err != nil {
		t.Fatalf("Failed to create connection signal group: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", connGroup.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
	}()
	for i, gid := range []string{group.ID, connGroup.ID} {
		secret := &models.EncryptedSecret{
			SecretType:       models.SecretTypeSignalInvite,
			SignalGroupID:    strPtr(gid),
			EncryptedPayload: "payload",
			EncryptionIV:     "iv_test",
			UpdatedBy:        other.ID,
		}
		keys := []models.WrappedKeyEntry{
			{UserID: other.ID, WrappedDEK: "dek_other"},
			{UserID: promoted.ID, WrappedDEK: fmt.Sprintf("dek_promoted_%d", i)},
		}
		if i == 1 {
			keys[1].WrappedDEK = "" // placeholder row
		}
		if err := secretRepo.Create(ctx, secret, keys); err != nil {
			t.Fatalf("Failed to create secret: %v", err)
		}
		secretIDs = append(secretIDs, secret.ID)
	}

	// Nothing deleted while the user is ordinary
	// Drain any superuser rows left by other tests so counts below are exact
	if _, err := secretRepo.DeleteSuperuserKeys(ctx); err != nil {
		t.Fatalf("DeleteSuperuserKeys failed: %v", err)
	}
	var before int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?", promoted.ID).Scan(&before)
	if before != 2 {
		t.Fatalf("expected 2 rows for ordinary member, got %d", before)
	}

	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", promoted.ID); err != nil {
		t.Fatalf("Failed to promote: %v", err)
	}

	n, err := secretRepo.DeleteSuperuserKeys(ctx)
	if err != nil {
		t.Fatalf("DeleteSuperuserKeys failed: %v", err)
	}
	if n < 2 {
		t.Errorf("expected at least 2 deleted rows, got %d", n)
	}

	var promotedRows, otherRows int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?", promoted.ID).Scan(&promotedRows)
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?", other.ID).Scan(&otherRows)
	if promotedRows != 0 {
		t.Errorf("expected promoted user's rows gone, got %d", promotedRows)
	}
	if otherRows != 2 {
		t.Errorf("expected other member's 2 rows untouched, got %d", otherRows)
	}

	// Deleted rows are not re-advertised as pending rekeys
	pending, err := secretRepo.GetPendingRekeys(ctx, other.ID)
	if err != nil {
		t.Fatalf("GetPendingRekeys failed: %v", err)
	}
	for _, p := range pending {
		if p.TargetUserID == promoted.ID {
			t.Errorf("deleted superuser row re-advertised as pending rekey")
		}
	}

	// Deleted rows are not re-advertised as pending group rotations
	rotations, err := secretRepo.GetPendingGroupRotations(ctx, other.ID)
	if err != nil {
		t.Fatalf("GetPendingGroupRotations failed: %v", err)
	}
	for _, rot := range rotations {
		for _, rec := range rot.Recipients {
			if rec.UserID == promoted.ID {
				t.Errorf("deleted superuser row re-advertised as group rotation recipient")
			}
		}
	}

	// Second run is a no-op for this user and deletes nothing. The count is
	// asserted globally: a concurrent test promoting a user with key rows
	// between the two runs could in theory flake it, which is accepted.
	n, err = secretRepo.DeleteSuperuserKeys(ctx)
	if err != nil {
		t.Fatalf("second DeleteSuperuserKeys failed: %v", err)
	}
	var again int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?", promoted.ID).Scan(&again)
	if again != 0 {
		t.Errorf("rows reappeared: %d", again)
	}
	if n != 0 {
		t.Errorf("expected second run to delete 0 rows, got %d", n)
	}
}

func TestEncryptedSecretRepository_SuperuserKeyRevocationWorker_StartsAndStops(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	su := encCreateUser(t, db, "revworker_su")
	other := encCreateUser(t, db, "revworker_other")
	region := encCreateRegion(t, db, other.ID, "RevWorker Region")
	group := encCreateSignalGroup(t, db, region.ID, other.ID)
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test",
		UpdatedBy:        other.ID,
	}
	keys := []models.WrappedKeyEntry{
		{UserID: other.ID, WrappedDEK: "dek_other"},
		{UserID: su.ID, WrappedDEK: "dek_su"},
	}
	if err := secretRepo.Create(ctx, secret, keys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}
	defer func() {
		bg := context.Background()
		_, _ = db.ExecContext(bg, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(bg, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(bg, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(bg, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(bg, "DELETE FROM audit_log WHERE action = ? AND user_id IS NULL AND created_at > NOW() - INTERVAL 1 MINUTE", models.AuditActionSuperuserKeysRevoked)
		_, _ = db.ExecContext(bg, "DELETE FROM users WHERE id IN (?, ?)", su.ID, other.ID)
	}()
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", su.ID); err != nil {
		t.Fatalf("Failed to promote: %v", err)
	}

	done := secretRepo.StartSuperuserKeyRevocationWorker(ctx, time.Hour, NewAuditRepository(db))

	// The startup run must delete the superuser's row
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?", su.ID).Scan(&n)
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker startup run did not revoke superuser key (rows=%d)", n)
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop after context cancellation")
	}
}
