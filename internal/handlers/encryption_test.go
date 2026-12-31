package handlers

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// generateTestRSA2048PublicKey generates a valid RSA-2048 public key in PKIX/SPKI format, base64-encoded
func generateTestRSA2048PublicKey(t *testing.T) string {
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

// generateTestRSA1024PublicKey generates an RSA-1024 public key in PKIX/SPKI format, base64-encoded
func generateTestRSA1024PublicKey(t *testing.T) string {
	t.Helper()
	privateKey, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatalf("failed to generate RSA key: %v", err)
	}
	publicKeyDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		t.Fatalf("failed to marshal public key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(publicKeyDER)
}

// generateTestWrappedDEK generates a valid base64-encoded 256-byte wrapped DEK
func generateTestWrappedDEK() string {
	return base64.StdEncoding.EncodeToString(make([]byte, 256))
}

// generateTestECPublicKey generates an EC (P-256) public key in PKIX/SPKI format, base64-encoded
func generateTestECPublicKey(t *testing.T) string {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate EC key: %v", err)
	}
	publicKeyDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		t.Fatalf("failed to marshal public key: %v", err)
	}
	return base64.StdEncoding.EncodeToString(publicKeyDER)
}

// testRSA2048Keys holds pre-generated valid RSA-2048 test keys for use in handler tests
var testRSA2048Keys = [...]string{
	generateStaticRSA2048Key(), // testKey1
	generateStaticRSA2048Key(), // testKey2
	generateStaticRSA2048Key(), // testKey3
	generateStaticRSA2048Key(), // testKey4
	generateStaticRSA2048Key(), // testKey5
	generateStaticRSA2048Key(), // testKey6
}

func generateStaticRSA2048Key() string {
	privateKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	publicKeyDER, _ := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	return base64.StdEncoding.EncodeToString(publicKeyDER)
}

// encryptionTestSuite holds shared test dependencies for encryption handler tests.
type encryptionTestSuite struct {
	handler    *EncryptionHandler
	keyMock    sqlmock.Sqlmock
	secretMock sqlmock.Sqlmock
	keyRepo    *database.EncryptionKeyRepository
	secretRepo *database.EncryptedSecretRepository
}

// setupEncryptionTestSuite creates an EncryptionHandler backed by sqlmock databases.
func setupEncryptionTestSuite(t *testing.T) *encryptionTestSuite {
	t.Helper()

	keyDB, keyMock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("failed to create sqlmock for encryption keys: %v", err)
	}
	t.Cleanup(func() { _ = keyDB.Close() })

	secretDB, secretMock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("failed to create sqlmock for encrypted secrets: %v", err)
	}
	t.Cleanup(func() { _ = secretDB.Close() })

	keyRepo := database.NewEncryptionKeyRepository(&database.DB{DB: keyDB})
	secretRepo := database.NewEncryptedSecretRepository(&database.DB{DB: secretDB})

	regionRepo := database.NewRegionRepository(&database.DB{DB: keyDB})
	schoolRepo := database.NewSchoolRepository(&database.DB{DB: keyDB})
	groupRepo := database.NewGroupRepository(&database.DB{DB: keyDB})
	signalGroupRepo := database.NewSignalGroupRepository(&database.DB{DB: keyDB})
	connectionRepo := database.NewConnectionRepository(&database.DB{DB: keyDB})

	userRepo := database.NewUserRepository(&database.DB{DB: keyDB})
	auditRepo := database.NewAuditRepository(&database.DB{DB: keyDB})
	dbInstance := &database.DB{DB: keyDB}
	handler := NewEncryptionHandler(dbInstance, keyRepo, secretRepo, regionRepo, schoolRepo, userRepo, groupRepo, signalGroupRepo, connectionRepo, auditRepo)

	return &encryptionTestSuite{
		handler:    handler,
		keyMock:    keyMock,
		secretMock: secretMock,
		keyRepo:    keyRepo,
		secretRepo: secretRepo,
	}
}

// setupEncryptionTestSuiteNoSecretRepo creates an EncryptionHandler with a nil
// encryptedSecretRepo, simulating deployments where the secret repo is unavailable.
func setupEncryptionTestSuiteNoSecretRepo(t *testing.T) *encryptionTestSuite {
	t.Helper()

	keyDB, keyMock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("failed to create sqlmock for encryption keys: %v", err)
	}
	t.Cleanup(func() { _ = keyDB.Close() })

	keyRepo := database.NewEncryptionKeyRepository(&database.DB{DB: keyDB})
	dbInstance := &database.DB{DB: keyDB}
	handler := NewEncryptionHandler(dbInstance, keyRepo, nil, nil, nil, nil, nil, nil, nil, nil)

	return &encryptionTestSuite{
		handler: handler,
		keyMock: keyMock,
		keyRepo: keyRepo,
	}
}

// authenticatedRequest creates an HTTP request with user claims injected into the context.
func authenticatedRequest(method, target string, body []byte, claims *middleware.Claims) *http.Request {
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, target, bytes.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	req.Header.Set("Content-Type", "application/json")

	if claims != nil {
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)
	}
	return req
}

// testClaims returns standard test user claims.
func testClaims() *middleware.Claims {
	return &middleware.Claims{
		UserID:           "user-123",
		Username:         "testuser",
		Email:            "test@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      false,
		TokenType:        middleware.TokenTypeFull,
	}
}

// userGetByIDColumns is the list of columns returned by UserRepository.GetByID.
var userGetByIDColumns = []string{
	"id", "username", "email", "password_hash", "verification_tier",
	"postcard_verified", "vouch_verified", "is_superuser",
	"mfa_secret", "mfa_enabled", "mfa_backup_codes", "mfa_setup_required",
	"email_verified", "email_normalized",
	"is_blocked", "blocked_at", "blocked_by", "block_reason",
	"created_at", "last_login", "deleted_at",
	"failed_login_attempts", "locked_until", "failed_mfa_attempts",
}

// expectUserGetByID sets up a sqlmock expectation for UserRepository.GetByID
// returning a non-superuser.
func expectUserGetByID(mock sqlmock.Sqlmock, userID string, isSuperuser bool) {
	mock.ExpectQuery("SELECT id, username, email, password_hash").
		WithArgs(userID).
		WillReturnRows(sqlmock.NewRows(userGetByIDColumns).AddRow(
			userID, "testuser", "test@example.com", "hash",
			int(models.TierPostcard), false, false, isSuperuser,
			nil, false, nil, false,
			true, nil,
			false, nil, nil, nil,
			time.Now(), nil, nil,
			0, nil, 0,
		))
}

// parseResponseBody decodes the JSON response body into a map.
func parseResponseBody(t *testing.T, recorder *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var result map[string]interface{}
	if err := json.NewDecoder(recorder.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode response body: %v", err)
	}
	return result
}

// strPtr returns a pointer to a string
func strPtr(s string) *string {
	return &s
}

// encCreateUser creates a test user and returns it
func encCreateUser(t *testing.T, db *database.DB, suffix string) *models.User {
	t.Helper()
	repo := database.NewUserRepository(db)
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

// encCreateRegion creates a test region and returns it
func encCreateRegion(t *testing.T, db *database.DB, createdBy string, name string) *models.GeographicRegion {
	t.Helper()
	repo := database.NewRegionRepository(db)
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

// encCreateSignalGroup creates a member-tier signal group owned by a new group, whose only member is
// createdBy, an admin. The region is unused: chats owned by a region have no recipients. Other users
// that must hold keys are added with encAddGroupMembers.
func encCreateSignalGroup(t *testing.T, db *database.DB, _ string, createdBy string) *models.SignalGroup {
	t.Helper()
	repo := database.NewSignalGroupRepository(db)
	ctx := context.Background()

	ownerID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, ?)", ownerID, "enc_"+ownerID[:8]); err != nil {
		t.Fatalf("Failed to create owner group: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", ownerID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", ownerID)
	})
	encAddGroupMembers(t, db, ownerID, true, createdBy)

	group := &models.SignalGroup{
		OwnerGroupID: strPtr(ownerID),
		GroupName:    "Test Signal Group",
		CreatedBy:    strPtr(createdBy),
		AccessTier:   models.AccessTierMember,
	}
	if err := repo.Create(ctx, group); err != nil {
		t.Fatalf("Failed to create test signal group: %v", err)
	}
	return group
}

// encAddGroupMembers adds members to a group.
func encAddGroupMembers(t *testing.T, db *database.DB, groupID string, admin bool, userIDs ...string) {
	t.Helper()
	for _, id := range userIDs {
		if _, err := db.ExecContext(context.Background(),
			"INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, ?)",
			uuid.New().String(), groupID, id, admin); err != nil {
			t.Fatalf("Failed to add member %s to group %s: %v", id, groupID, err)
		}
	}
}

// =============================================================================
// UploadKeys Tests
// =============================================================================

func TestEncryptionHandler_UploadKeys_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	// Mock GetUserGroups to return empty list (user has no groups)
	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}))

	// Transaction expectations
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WithArgs(
			"user-123",
			validPublicKey,
			"test-wrapped-private-key",
			"test-salt",
			"test-iv",
			sqlmock.AnyArg(), // created_at
			sqlmock.AnyArg(), // rotated_at
		).
		WillReturnResult(sqlmock.NewResult(1, 1))
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         validPublicKey,
		WrappedPrivateKey: "test-wrapped-private-key",
		KeySalt:           "test-salt",
		KeyIV:             "test-iv",
		CurrentPassword:   testKeyPassword,
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusCreated {
		t.Errorf("expected status %d, got %d", http.StatusCreated, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if stored, ok := body["stored"].(bool); !ok || !stored {
		t.Errorf("expected stored=true, got %v", body["stored"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_UploadKeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         "test-public-key",
		WrappedPrivateKey: "test-wrapped-private-key",
		KeySalt:           "test-salt",
		KeyIV:             "test-iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, nil)
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "unauthorized" {
		t.Errorf("expected error 'unauthorized', got %v", body["error"])
	}
}

func TestEncryptionHandler_UploadKeys_InvalidJSON(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	invalidBody := []byte("{not valid json}")
	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", invalidBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_request" {
		t.Errorf("expected error 'invalid_request', got %v", body["error"])
	}
}

func TestEncryptionHandler_UploadKeys_MissingFields(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	testCases := []struct {
		name    string
		request models.CreateEncryptionKeyRequest
	}{
		{
			name: "missing public key",
			request: models.CreateEncryptionKeyRequest{
				PublicKey:         "",
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "salt",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing wrapped private key",
			request: models.CreateEncryptionKeyRequest{
				PublicKey:         "pub-key",
				WrappedPrivateKey: "",
				KeySalt:           "salt",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing key salt",
			request: models.CreateEncryptionKeyRequest{
				PublicKey:         "pub-key",
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing key iv",
			request: models.CreateEncryptionKeyRequest{
				PublicKey:         "pub-key",
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "salt",
				KeyIV:             "",
			},
		},
		{
			name: "all fields empty",
			request: models.CreateEncryptionKeyRequest{
				PublicKey:         "",
				WrappedPrivateKey: "",
				KeySalt:           "",
				KeyIV:             "",
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			requestBody, _ := json.Marshal(testCase.request)
			req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
			recorder := httptest.NewRecorder()

			suite.handler.UploadKeys(recorder, req)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
			}

			body := parseResponseBody(t, recorder)
			if body["error"] != "validation_error" {
				t.Errorf("expected error 'validation_error', got %v", body["error"])
			}
		})
	}
}

func TestEncryptionHandler_UploadKeys_InvalidPublicKeyMalformedBase64(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         "not-valid-base64!!!",
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

func TestEncryptionHandler_UploadKeys_InvalidPublicKeyNonSPKI(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Valid base64 but not a valid PKIX/SPKI key
	invalidKey := base64.StdEncoding.EncodeToString([]byte("not a valid key structure"))

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         invalidKey,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

func TestEncryptionHandler_UploadKeys_InvalidPublicKeyRSA1024(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	rsa1024Key := generateTestRSA1024PublicKey(t)

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         rsa1024Key,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

func TestEncryptionHandler_UploadKeys_InvalidPublicKeyEC(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	ecKey := generateTestECPublicKey(t)

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         ecKey,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

// =============================================================================
// GetKeys Tests
// =============================================================================

func TestEncryptionHandler_GetKeys_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	rotatedAt := time.Now().UTC().Truncate(time.Second)
	createdAt := rotatedAt.Add(-24 * time.Hour)

	columns := []string{"user_id", "public_key", "wrapped_private_key", "key_salt", "key_iv", "created_at", "rotated_at"}
	suite.keyMock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at FROM user_encryption_keys").
		WithArgs("user-123").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-123", "pub-key-data", "wrapped-priv-data", "salt-data", "iv-data", createdAt, rotatedAt),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/keys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	var responsePayload models.EncryptionKeyResponse
	if err := json.NewDecoder(recorder.Body).Decode(&responsePayload); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}

	if responsePayload.PublicKey != "pub-key-data" {
		t.Errorf("expected public_key 'pub-key-data', got %q", responsePayload.PublicKey)
	}
	if responsePayload.WrappedPrivateKey != "wrapped-priv-data" {
		t.Errorf("expected wrapped_private_key 'wrapped-priv-data', got %q", responsePayload.WrappedPrivateKey)
	}
	if responsePayload.KeySalt != "salt-data" {
		t.Errorf("expected key_salt 'salt-data', got %q", responsePayload.KeySalt)
	}
	if responsePayload.KeyIV != "iv-data" {
		t.Errorf("expected key_iv 'iv-data', got %q", responsePayload.KeyIV)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetKeys_NotFound(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	columns := []string{"user_id", "public_key", "wrapped_private_key", "key_salt", "key_iv", "created_at", "rotated_at"}
	suite.keyMock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at FROM user_encryption_keys").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows(columns)) // empty result set triggers sql.ErrNoRows

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/keys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetKeys(recorder, req)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("expected status %d, got %d", http.StatusNotFound, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "not_found" {
		t.Errorf("expected error 'not_found', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetKeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/keys", nil, nil)
	recorder := httptest.NewRecorder()

	suite.handler.GetKeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "unauthorized" {
		t.Errorf("expected error 'unauthorized', got %v", body["error"])
	}
}

// =============================================================================
// UpdateKeys Tests
// =============================================================================

func TestEncryptionHandler_UpdateKeys_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	expectKeyRowLock(suite.keyMock, "pub", "old-wrapped-key")
	suite.keyMock.ExpectExec("UPDATE user_encryption_keys").
		WithArgs("new-wrapped-key", "new-salt", "new-iv", "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.UpdateEncryptionKeyRequest{
		WrappedPrivateKey:         "new-wrapped-key",
		KeySalt:                   "new-salt",
		KeyIV:                     "new-iv",
		CurrentPassword:           testKeyPassword,
		PreviousWrappedPrivateKey: "old-wrapped-key",
	})

	req := authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UpdateKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d: %s", http.StatusOK, recorder.Code, recorder.Body.String())
	}

	body := parseResponseBody(t, recorder)
	if updated, ok := body["updated"].(bool); !ok || !updated {
		t.Errorf("expected updated=true, got %v", body["updated"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_UpdateKeys_NotFound(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at\\s+FROM user_encryption_keys\\s+WHERE user_id = \\?\\s+FOR UPDATE").
		WithArgs("user-123").
		WillReturnError(sql.ErrNoRows)
	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.UpdateEncryptionKeyRequest{
		WrappedPrivateKey:         "new-wrapped-key",
		KeySalt:                   "new-salt",
		KeyIV:                     "new-iv",
		CurrentPassword:           testKeyPassword,
		PreviousWrappedPrivateKey: "old-wrapped-key",
	})

	req := authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UpdateKeys(recorder, req)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("expected status %d, got %d", http.StatusNotFound, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "not_found" {
		t.Errorf("expected error 'not_found', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_UpdateKeys_MissingFields(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	testCases := []struct {
		name    string
		request models.UpdateEncryptionKeyRequest
	}{
		{
			name: "missing wrapped private key",
			request: models.UpdateEncryptionKeyRequest{
				WrappedPrivateKey: "",
				KeySalt:           "salt",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing key salt",
			request: models.UpdateEncryptionKeyRequest{
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing key iv",
			request: models.UpdateEncryptionKeyRequest{
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "salt",
				KeyIV:             "",
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			requestBody, _ := json.Marshal(testCase.request)
			req := authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", requestBody, testClaims())
			recorder := httptest.NewRecorder()

			suite.handler.UpdateKeys(recorder, req)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
			}

			body := parseResponseBody(t, recorder)
			if body["error"] != "validation_error" {
				t.Errorf("expected error 'validation_error', got %v", body["error"])
			}
		})
	}
}

func TestEncryptionHandler_UpdateKeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.UpdateEncryptionKeyRequest{
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", requestBody, nil)
	recorder := httptest.NewRecorder()

	suite.handler.UpdateKeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

// =============================================================================
// RotateKeys Tests
// =============================================================================

func TestEncryptionHandler_RotateKeys_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	expectKeyRowLock(suite.keyMock, "previous-public-key", "previous-wrapped")
	suite.keyMock.ExpectExec("UPDATE user_encryption_keys\\s+SET public_key").
		WithArgs(validPublicKey, "rotated-wrapped-private-key", "rotated-salt", "rotated-iv", sqlmock.AnyArg(), "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))
	// Flagging runs in the same transaction as the rotation.
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys SET rekey_needed = TRUE").
		WithArgs("user-123").
		WillReturnResult(sqlmock.NewResult(0, 5))
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:                 validPublicKey,
		WrappedPrivateKey:         "rotated-wrapped-private-key",
		KeySalt:                   "rotated-salt",
		KeyIV:                     "rotated-iv",
		CurrentPassword:           testKeyPassword,
		PreviousPublicKey:         "previous-public-key",
		PreviousWrappedPrivateKey: "previous-wrapped",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d: %s", http.StatusOK, recorder.Code, recorder.Body.String())
	}

	body := parseResponseBody(t, recorder)
	if rotated, ok := body["rotated"].(bool); !ok || !rotated {
		t.Errorf("expected rotated=true, got %v", body["rotated"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
}

func TestEncryptionHandler_RotateKeys_MissingFields(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	testCases := []struct {
		name    string
		request models.RotateEncryptionKeyRequest
	}{
		{
			name: "missing public key",
			request: models.RotateEncryptionKeyRequest{
				PublicKey:         "",
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "salt",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing wrapped private key",
			request: models.RotateEncryptionKeyRequest{
				PublicKey:         "pub-key",
				WrappedPrivateKey: "",
				KeySalt:           "salt",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing key salt",
			request: models.RotateEncryptionKeyRequest{
				PublicKey:         "pub-key",
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "",
				KeyIV:             "iv",
			},
		},
		{
			name: "missing key iv",
			request: models.RotateEncryptionKeyRequest{
				PublicKey:         "pub-key",
				WrappedPrivateKey: "wrapped-key",
				KeySalt:           "salt",
				KeyIV:             "",
			},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			requestBody, _ := json.Marshal(testCase.request)
			req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
			recorder := httptest.NewRecorder()

			suite.handler.RotateKeys(recorder, req)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
			}

			body := parseResponseBody(t, recorder)
			if body["error"] != "validation_error" {
				t.Errorf("expected error 'validation_error', got %v", body["error"])
			}
		})
	}
}

func TestEncryptionHandler_RotateKeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:         "pub-key",
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, nil)
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

// A failure while flagging re-keys now rolls the rotation back (the name is kept from when the
// rotation survived a flag failure).
func TestEncryptionHandler_RotateKeys_FlagRekeyError_StillSucceeds(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	expectKeyRowLock(suite.keyMock, "previous-public-key", "previous-wrapped")
	suite.keyMock.ExpectExec("UPDATE user_encryption_keys\\s+SET public_key").
		WithArgs(validPublicKey, "rotated-wrapped", "rotated-salt", "rotated-iv", sqlmock.AnyArg(), "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys SET rekey_needed = TRUE").
		WithArgs("user-123").
		WillReturnError(context.DeadlineExceeded)
	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:                 validPublicKey,
		WrappedPrivateKey:         "rotated-wrapped",
		KeySalt:                   "rotated-salt",
		KeyIV:                     "rotated-iv",
		CurrentPassword:           testKeyPassword,
		PreviousPublicKey:         "previous-public-key",
		PreviousWrappedPrivateKey: "previous-wrapped",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d (rotation rolled back), got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
}

func TestEncryptionHandler_RotateKeys_NilSecretRepo_StillSucceeds(t *testing.T) {
	suite := setupEncryptionTestSuiteNoSecretRepo(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	expectKeyRowLock(suite.keyMock, "previous-public-key", "previous-wrapped")
	suite.keyMock.ExpectExec("UPDATE user_encryption_keys\\s+SET public_key").
		WithArgs(validPublicKey, "rotated-wrapped", "rotated-salt", "rotated-iv", sqlmock.AnyArg(), "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:                 validPublicKey,
		WrappedPrivateKey:         "rotated-wrapped",
		KeySalt:                   "rotated-salt",
		KeyIV:                     "rotated-iv",
		CurrentPassword:           testKeyPassword,
		PreviousPublicKey:         "previous-public-key",
		PreviousWrappedPrivateKey: "previous-wrapped",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d: %s", http.StatusOK, recorder.Code, recorder.Body.String())
	}

	body := parseResponseBody(t, recorder)
	if rotated, ok := body["rotated"].(bool); !ok || !rotated {
		t.Errorf("expected rotated=true, got %v", body["rotated"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_RotateKeys_InvalidPublicKeyMalformedBase64(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:         "not-valid-base64!!!",
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

func TestEncryptionHandler_RotateKeys_InvalidPublicKeyRSA1024(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	rsa1024Key := generateTestRSA1024PublicKey(t)

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:         rsa1024Key,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

func TestEncryptionHandler_RotateKeys_InvalidPublicKeyEC(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	ecKey := generateTestECPublicKey(t)

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:         ecKey,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_public_key" {
		t.Errorf("expected error 'invalid_public_key', got %v", body["error"])
	}
}

// =============================================================================
// GetPendingRekeys Tests
// =============================================================================

func TestEncryptionHandler_GetPendingRekeys_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	columns := []string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("secret-1", "target-user-1", "target-pub-key-1", "caller-dek-1", "group-1", "Test Group 1", nil).
				AddRow("secret-2", "target-user-2", "target-pub-key-2", "caller-dek-2", "group-2", "Test Group 2", nil),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-rekeys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	pendingRekeys, ok := body["pending_rekeys"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_rekeys to be an array, got %T", body["pending_rekeys"])
	}
	if len(pendingRekeys) != 2 {
		t.Errorf("expected 2 pending rekeys, got %d", len(pendingRekeys))
	}

	// Verify first entry
	firstEntry, ok := pendingRekeys[0].(map[string]interface{})
	if !ok {
		t.Fatalf("expected first entry to be a map, got %T", pendingRekeys[0])
	}
	if firstEntry["secret_id"] != "secret-1" {
		t.Errorf("expected secret_id 'secret-1', got %v", firstEntry["secret_id"])
	}
	if firstEntry["target_user_id"] != "target-user-1" {
		t.Errorf("expected target_user_id 'target-user-1', got %v", firstEntry["target_user_id"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPendingRekeys_NoPending(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	columns := []string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows(columns)) // empty result

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-rekeys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	pendingRekeys, ok := body["pending_rekeys"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_rekeys to be an array, got %T", body["pending_rekeys"])
	}
	if len(pendingRekeys) != 0 {
		t.Errorf("expected 0 pending rekeys, got %d", len(pendingRekeys))
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPendingRekeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-rekeys", nil, nil)
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingRekeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

func TestEncryptionHandler_GetPendingRekeys_NilSecretRepo(t *testing.T) {
	suite := setupEncryptionTestSuiteNoSecretRepo(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-rekeys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	pendingRekeys, ok := body["pending_rekeys"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_rekeys to be an array, got %T", body["pending_rekeys"])
	}
	if len(pendingRekeys) != 0 {
		t.Errorf("expected 0 pending rekeys for nil repo, got %d", len(pendingRekeys))
	}
}

// =============================================================================
// SubmitRekeys Tests
// =============================================================================

func TestEncryptionHandler_SubmitRekeys_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	dek1 := generateTestWrappedDEK()
	dek2 := generateTestWrappedDEK()

	// The handler authorizes each entry against the caller's advertised
	// pending-rekey set (GetPendingRekeys), loaded once up front.
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}).
			AddRow("secret-1", "target-user-1", "pub-1", "caller-dek-1", "group-1", "Group 1", nil).
			AddRow("secret-2", "target-user-2", "pub-2", "caller-dek-2", "group-2", "Group 2", nil))

	expectSecretScopeLookup(suite.secretMock, []string{"secret-1", "secret-2"}, []string{"group-1", "group-2"})
	suite.keyMock.ExpectBegin()
	expectGroupLocks(suite.keyMock, "group-1", "group-2")
	expectRecipientLocks(suite.keyMock, []string{"target-user-1", "target-user-2", "user-123"}, map[string]string{"target-user-1": "pub-1", "target-user-2": "pub-2"})
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs(rekeyUpdateArgs(dek1, "secret-1", "target-user-1", "user-123")...).
		WillReturnResult(sqlmock.NewResult(0, 1))

	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs(rekeyUpdateArgs(dek2, "secret-2", "target-user-2", "user-123")...).
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.keyMock.ExpectCommit()

	// Audit log expectations for the two rekey submissions
	suite.keyMock.ExpectExec("INSERT INTO audit_log").
		WithArgs(sqlmock.AnyArg(), "user-123", models.AuditActionRekeySubmit, nil, "secret-1", sqlmock.AnyArg(), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))

	suite.keyMock.ExpectExec("INSERT INTO audit_log").
		WithArgs(sqlmock.AnyArg(), "user-123", models.AuditActionRekeySubmit, nil, "secret-2", sqlmock.AnyArg(), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{
				SecretID:        "secret-1",
				TargetUserID:    "target-user-1",
				WrappedDEK:      dek1,
				TargetPublicKey: "pub-1",
			},
			{
				SecretID:        "secret-2",
				TargetUserID:    "target-user-2",
				WrappedDEK:      dek2,
				TargetPublicKey: "pub-2",
			},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rekeyedCount, ok := body["rekeyed"].(float64) // JSON numbers are float64
	if !ok {
		t.Fatalf("expected rekeyed to be a number, got %T", body["rekeyed"])
	}
	if int(rekeyedCount) != 2 {
		t.Errorf("expected rekeyed=2, got %v", rekeyedCount)
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet secret mock expectations: %v", err)
	}
	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitRekeys_RejectsForgedTarget(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Caller is legitimately offered a rekey for (secret-1, victim) only.
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}).
			AddRow("secret-1", "victim", "pub-victim", "caller-dek-1", "group-1", "Group 1", nil))

	suite.keyMock.ExpectBegin()
	expectRecipientLocks(suite.keyMock, []string{"other-user", "user-123"}, map[string]string{"other-user": "pub-other"})
	suite.keyMock.ExpectCommit()

	// Attacker submits a rekey for a DIFFERENT, unadvertised target for the same
	// secret. No UPDATE must be issued — the (secret, target) pair is not in the
	// caller's pending set, so the forged blob is rejected (key-injection guard).
	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{SecretID: "secret-1", TargetUserID: "other-user", WrappedDEK: generateTestWrappedDEK(), TargetPublicKey: "pub-other"},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	if c, _ := body["rekeyed"].(float64); int(c) != 0 {
		t.Errorf("expected rekeyed=0 (forged target rejected), got %v", c)
	}
	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitRekeys_EmptyArray(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected error 'validation_error', got %v", body["error"])
	}
}

func TestEncryptionHandler_SubmitRekeys_PartialFailures(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	dek1 := generateTestWrappedDEK()
	dek3 := generateTestWrappedDEK()

	// Pending set advertised to the caller: secret-1/target-1 and secret-3/target-3
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}).
			AddRow("secret-1", "target-1", "pub-1", "caller-dek-1", "group-1", "Group 1", nil).
			AddRow("secret-3", "target-3", "pub-3", "caller-dek-3", "group-3", "Group 3", nil))

	expectSecretScopeLookup(suite.secretMock, []string{"secret-1", "secret-3"}, []string{"group-1", "group-3"})
	suite.keyMock.ExpectBegin()
	expectGroupLocks(suite.keyMock, "group-1", "group-3")
	expectRecipientLocks(suite.keyMock, []string{"target-1", "target-2", "target-3", "user-123"}, map[string]string{"target-1": "pub-1", "target-2": "pub-2", "target-3": "pub-3"})

	// First entry: in pending set, succeeds
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs(rekeyUpdateArgs(dek1, "secret-1", "target-1", "user-123")...).
		WillReturnResult(sqlmock.NewResult(0, 1))

	// Second entry: skipped (empty SecretID) — no UPDATE

	// Third entry: in pending set, but the row was already re-keyed (no rows updated)
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs(rekeyUpdateArgs(dek3, "secret-3", "target-3", "user-123")...).
		WillReturnResult(sqlmock.NewResult(0, 0))
	suite.keyMock.ExpectCommit()

	// Audit log expectation only for the first (successful) entry
	suite.keyMock.ExpectExec("INSERT INTO audit_log").
		WithArgs(sqlmock.AnyArg(), "user-123", models.AuditActionRekeySubmit, nil, "secret-1", sqlmock.AnyArg(), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{
				SecretID:        "secret-1",
				TargetUserID:    "target-1",
				WrappedDEK:      dek1,
				TargetPublicKey: "pub-1",
			},
			{
				// Invalid entry: missing required fields — skipped without DB call
				SecretID:        "",
				TargetUserID:    "target-2",
				WrappedDEK:      generateTestWrappedDEK(),
				TargetPublicKey: "pub-2",
			},
			{
				SecretID:        "secret-3",
				TargetUserID:    "target-3",
				WrappedDEK:      dek3,
				TargetPublicKey: "pub-3",
			},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rekeyedCount, ok := body["rekeyed"].(float64)
	if !ok {
		t.Fatalf("expected rekeyed to be a number, got %T", body["rekeyed"])
	}
	// Only the first entry succeeded; second was skipped (missing field), third matched no pending row
	if int(rekeyedCount) != 1 {
		t.Errorf("expected rekeyed=1 (1 success, 1 skipped, 1 error), got %v", rekeyedCount)
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet secret mock expectations: %v", err)
	}
	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitRekeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{SecretID: "s1", TargetUserID: "u1", WrappedDEK: "d1"},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, nil)
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

func TestEncryptionHandler_SubmitRekeys_NilSecretRepo(t *testing.T) {
	suite := setupEncryptionTestSuiteNoSecretRepo(t)

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{SecretID: "s1", TargetUserID: "u1", WrappedDEK: "d1"},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "server_error" {
		t.Errorf("expected error 'server_error', got %v", body["error"])
	}
}

// =============================================================================
// GetPublicKeys Tests
// =============================================================================

func TestEncryptionHandler_GetPublicKeys_ByRegion(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: IsUserInRegion (uses recursive CTE on keyMock since regionRepo shares keyDB)
	suite.keyMock.ExpectQuery("WITH RECURSIVE user_accessible_regions").
		WithArgs("user-123", "region-abc").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(true))

	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT ek.user_id, ek.public_key FROM user_encryption_keys").
		WithArgs("region-abc").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-1", testRSA2048Keys[0]).
				AddRow("user-2", testRSA2048Keys[1]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?region_id=region-abc", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 2 {
		t.Errorf("expected 2 keys, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_BySchool(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: GetUserSchool (schoolRepo shares keyDB)
	suite.keyMock.ExpectQuery("SELECT id, user_id, school_id, is_admin, verification_status, verified_at FROM user_schools").
		WithArgs("user-123", "school-xyz").
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "school_id", "is_admin", "verification_status", "verified_at"}).
			AddRow("us-1", "user-123", "school-xyz", false, "verified", time.Now()))

	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT ek.user_id, ek.public_key FROM user_encryption_keys").
		WithArgs("school-xyz").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-3", testRSA2048Keys[2]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?school_id=school-xyz", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 1 {
		t.Errorf("expected 1 key, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByDistrict(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: ListByDistrict returns one school, then GetUserSchool confirms membership
	schoolColumns := []string{"id", "nces_id", "name", "city", "state", "district_id", "district_name", "latitude", "longitude", "member_count", "verified_count", "admin_count"}
	suite.keyMock.ExpectQuery("SELECT s.id, s.nces_id, s.name").
		WithArgs("district-99").
		WillReturnRows(sqlmock.NewRows(schoolColumns).
			AddRow("school-in-district", "123456", "Test School", "Anytown", "CA", "district-99", "Test District", 37.0, -122.0, 10, 5, 2))

	suite.keyMock.ExpectQuery("SELECT id, user_id, school_id, is_admin, verification_status, verified_at FROM user_schools").
		WithArgs("user-123", "school-in-district").
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "school_id", "is_admin", "verification_status", "verified_at"}).
			AddRow("us-2", "user-123", "school-in-district", false, "verified", time.Now()))

	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT DISTINCT ek.user_id, ek.public_key FROM user_encryption_keys").
		WithArgs("district-99").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-4", testRSA2048Keys[3]).
				AddRow("user-5", testRSA2048Keys[4]).
				AddRow("user-6", testRSA2048Keys[5]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?district_id=district-99", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 3 {
		t.Errorf("expected 3 keys, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_NoScopeProvided(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected error 'validation_error', got %v", body["error"])
	}
}

func TestEncryptionHandler_GetPublicKeys_MultipleScopes(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?region_id=r1&school_id=s1", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected error 'validation_error', got %v", body["error"])
	}
}

func TestEncryptionHandler_GetPublicKeys_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?region_id=r1", nil, nil)
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

func TestEncryptionHandler_GetPublicKeys_RegionNotMember(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// IsUserInRegion returns false
	suite.keyMock.ExpectQuery("WITH RECURSIVE user_accessible_regions").
		WithArgs("user-123", "region-nope").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(false))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?region_id=region-nope", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "forbidden" {
		t.Errorf("expected error 'forbidden', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_SchoolNotMember(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// GetUserSchool returns no rows (not a member)
	suite.keyMock.ExpectQuery("SELECT id, user_id, school_id, is_admin, verification_status, verified_at FROM user_schools").
		WithArgs("user-123", "school-nope").
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "school_id", "is_admin", "verification_status", "verified_at"}))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?school_id=school-nope", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "forbidden" {
		t.Errorf("expected error 'forbidden', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_DistrictNotMember(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// ListByDistrict returns one school, but user is not a member of it
	schoolColumns := []string{"id", "nces_id", "name", "city", "state", "district_id", "district_name", "latitude", "longitude", "member_count", "verified_count", "admin_count"}
	suite.keyMock.ExpectQuery("SELECT s.id, s.nces_id, s.name").
		WithArgs("district-nope").
		WillReturnRows(sqlmock.NewRows(schoolColumns).
			AddRow("school-in-district", "654321", "Other School", "Nowhere", "TX", "district-nope", "Other District", 30.0, -97.0, 5, 2, 1))

	// GetUserSchool returns no rows for the school in the district
	suite.keyMock.ExpectQuery("SELECT id, user_id, school_id, is_admin, verification_status, verified_at FROM user_schools").
		WithArgs("user-123", "school-in-district").
		WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "school_id", "is_admin", "verification_status", "verified_at"}))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?district_id=district-nope", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "forbidden" {
		t.Errorf("expected error 'forbidden', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_SuperuserBypassesMembership(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	superuserClaims := &middleware.Claims{
		UserID:           "superuser-1",
		Username:         "superuser",
		Email:            "super@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      true,
		TokenType:        middleware.TokenTypeFull,
	}

	// Superuser check via isSuperuserFromDB — returns true, so membership check is skipped
	expectUserGetByID(suite.keyMock, "superuser-1", true)

	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT ek.user_id, ek.public_key FROM user_encryption_keys").
		WithArgs("region-abc").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-1", testRSA2048Keys[0]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?region_id=region-abc", nil, superuserClaims)
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 1 {
		t.Errorf("expected 1 key, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByConnection(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: IsUserInConnection
	suite.keyMock.ExpectQuery("SELECT EXISTS").
		WithArgs("user-123", "conn-abc").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT ek.user_id, ek.public_key FROM user_encryption_keys ek INNER JOIN connections c ON c.id = \\? WHERE \\(EXISTS \\(SELECT 1 FROM connection_members cm").
		WithArgs("conn-abc").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-1", testRSA2048Keys[0]).
				AddRow("user-2", testRSA2048Keys[1]).
				AddRow("user-3", testRSA2048Keys[2]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?connection_id=conn-abc", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 3 {
		t.Errorf("expected 3 keys, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ConnectionNotMember(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// IsUserInConnection returns false
	suite.keyMock.ExpectQuery("SELECT EXISTS").
		WithArgs("user-123", "conn-nope").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?connection_id=conn-nope", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "forbidden" {
		t.Errorf("expected error 'forbidden', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ConnectionAndRegion(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?connection_id=conn-1&region_id=region-1", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected error 'validation_error', got %v", body["error"])
	}
}

func TestEncryptionHandler_GetPublicKeys_SuperuserBypassesMembershipConnection(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	superuserClaims := &middleware.Claims{
		UserID:           "superuser-1",
		Username:         "superuser",
		Email:            "super@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      true,
		TokenType:        middleware.TokenTypeFull,
	}

	// Superuser check via isSuperuserFromDB — returns true, so membership check is skipped
	expectUserGetByID(suite.keyMock, "superuser-1", true)

	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT ek.user_id, ek.public_key FROM user_encryption_keys ek INNER JOIN connections c ON c.id = \\? WHERE \\(EXISTS \\(SELECT 1 FROM connection_members cm").
		WithArgs("conn-any").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-1", testRSA2048Keys[0]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?connection_id=conn-any", nil, superuserClaims)
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 1 {
		t.Errorf("expected 1 key, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByConnectionAdminOnly(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: IsUserInConnection
	suite.keyMock.ExpectQuery("SELECT EXISTS").
		WithArgs("user-123", "conn-abc").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// access_level=admin_only must restrict the predicate to admins (gm.is_admin = TRUE).
	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("gm.is_admin = TRUE").
		WithArgs("conn-abc").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("admin-1", testRSA2048Keys[0]).
				AddRow("admin-2", testRSA2048Keys[1]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?connection_id=conn-abc&access_level=admin_only", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 2 {
		t.Errorf("expected 2 admin keys, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByConnectionUnknownLevelDefaultsAllMembers(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: IsUserInConnection
	suite.keyMock.ExpectQuery("SELECT EXISTS").
		WithArgs("user-123", "conn-abc").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// An unrecognized access_level must fall back to all_members: no admin filter,
	// so the query must NOT contain the admin predicate. Match the base query prefix.
	columns := []string{"user_id", "public_key"}
	suite.keyMock.ExpectQuery("SELECT ek.user_id, ek.public_key FROM user_encryption_keys ek INNER JOIN connections c ON c.id = \\? WHERE \\(EXISTS \\(SELECT 1 FROM connection_members cm").
		WithArgs("conn-abc").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("user-1", testRSA2048Keys[0]).
				AddRow("user-2", testRSA2048Keys[1]).
				AddRow("user-3", testRSA2048Keys[2]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?connection_id=conn-abc&access_level=bogus", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 3 {
		t.Errorf("expected 3 keys (all members), got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

// signalGroupColumns is the column list returned by SignalGroupRepository.GetByID.
var signalGroupColumns = []string{
	"id", "region_id", "school_id", "district_id", "owner_group_id", "connection_id",
	"group_name", "description", "access_tier", "plaintext_invite_link", "created_by", "created_at", "is_active",
}

// expectSignalGroupGetByID sets up a sqlmock expectation for SignalGroupRepository.GetByID.
// ownerGroupID may be nil to simulate a non-group-chat signal group.
func expectSignalGroupGetByID(mock sqlmock.Sqlmock, signalGroupID string, ownerGroupID *string, accessTier string) {
	rows := sqlmock.NewRows(signalGroupColumns).AddRow(
		signalGroupID, nil, nil, nil, ownerGroupID, nil,
		"Test Group Chat", nil, accessTier, nil, "user-123", time.Now(), true,
	)
	mock.ExpectQuery("SELECT id, region_id, school_id, district_id, owner_group_id").
		WithArgs(signalGroupID).
		WillReturnRows(rows)
}

func TestEncryptionHandler_GetPublicKeys_ByGroup(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-1"

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership auth: GetByID for signal group
	expectSignalGroupGetByID(suite.keyMock, "sg-group-1", &ownerGroupID, "member")

	// Membership check: IsUserMember
	suite.keyMock.ExpectQuery("group_members gm WHERE gm.group_id").
		WithArgs(ownerGroupID, "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// Key retrieval: GetByID again to get AccessTier
	expectSignalGroupGetByID(suite.keyMock, "sg-group-1", &ownerGroupID, "member")

	// GetPublicKeysForGroup: tier = member → predicate "gm.user_id IS NOT NULL"
	suite.keyMock.ExpectQuery("FROM user_encryption_keys ek").
		WithArgs(ownerGroupID).
		WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "public_key"}).
				AddRow("user-1", testRSA2048Keys[0]).
				AddRow("user-2", testRSA2048Keys[1]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?group_id=sg-group-1", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 2 {
		t.Errorf("expected 2 keys, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_GroupNotMember(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-1"

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership auth: GetByID for signal group
	expectSignalGroupGetByID(suite.keyMock, "sg-group-nope", &ownerGroupID, "member")

	// Membership check: IsUserMember returns false
	suite.keyMock.ExpectQuery("group_members gm WHERE gm.group_id").
		WithArgs(ownerGroupID, "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?group_id=sg-group-nope", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "forbidden" {
		t.Errorf("expected error 'forbidden', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_GroupNotFound(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// GetByID returns no rows → ErrSignalGroupNotFound → 404
	suite.keyMock.ExpectQuery("SELECT id, region_id, school_id, district_id, owner_group_id").
		WithArgs("sg-missing").
		WillReturnRows(sqlmock.NewRows(signalGroupColumns))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?group_id=sg-missing", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("expected status %d, got %d", http.StatusNotFound, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "not_found" {
		t.Errorf("expected error 'not_found', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_GroupNoOwnerGroupID(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser check via isSuperuserFromDB
	expectUserGetByID(suite.keyMock, "user-123", false)

	// GetByID returns signal group with nil OwnerGroupID → 400 invalid_group_type
	expectSignalGroupGetByID(suite.keyMock, "sg-region-chat", nil, "member")

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?group_id=sg-region-chat", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_group_type" {
		t.Errorf("expected error 'invalid_group_type', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_SuperuserBypassesMembershipGroup(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-su"

	superuserClaims := &middleware.Claims{
		UserID:           "superuser-1",
		Username:         "superuser",
		Email:            "super@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      true,
		TokenType:        middleware.TokenTypeFull,
	}

	// Superuser check via isSuperuserFromDB — returns true, membership check is skipped
	expectUserGetByID(suite.keyMock, "superuser-1", true)

	// Key retrieval: GetByID to get AccessTier (no membership check)
	expectSignalGroupGetByID(suite.keyMock, "sg-any", &ownerGroupID, "trusted")

	// GetPublicKeysForGroup with trusted tier
	suite.keyMock.ExpectQuery("FROM user_encryption_keys ek").
		WithArgs(ownerGroupID).
		WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "public_key"}).
				AddRow("user-1", testRSA2048Keys[0]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?group_id=sg-any", nil, superuserClaims)
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 1 {
		t.Errorf("expected 1 key, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

// =============================================================================
// owner_group_id tests (fetch keys for a not-yet-created signal group)
// =============================================================================

func TestEncryptionHandler_GetPublicKeys_ByOwnerGroup(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-create"

	// Superuser check
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check: IsUserMember for owner group
	suite.keyMock.ExpectQuery("group_members gm WHERE gm.group_id").
		WithArgs(ownerGroupID, "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// GetPublicKeysForGroup with admin_only tier
	suite.keyMock.ExpectQuery("FROM user_encryption_keys ek").
		WithArgs(ownerGroupID).
		WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "public_key"}).
				AddRow("user-1", testRSA2048Keys[0]).
				AddRow("user-2", testRSA2048Keys[1]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?owner_group_id="+ownerGroupID+"&access_tier=admin_only", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 2 {
		t.Errorf("expected 2 keys, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByOwnerGroupNotMember(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-nope"

	// Superuser check
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check returns false
	suite.keyMock.ExpectQuery("group_members gm WHERE gm.group_id").
		WithArgs(ownerGroupID, "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?owner_group_id="+ownerGroupID+"&access_tier=member", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "forbidden" {
		t.Errorf("expected error 'forbidden', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByOwnerGroupInvalidTier(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-1"

	// Superuser check
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check passes
	suite.keyMock.ExpectQuery("group_members gm WHERE gm.group_id").
		WithArgs(ownerGroupID, "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// access_tier=open is not valid for owner_group_id (open tiers don't encrypt)
	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?owner_group_id="+ownerGroupID+"&access_tier=open", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected error 'validation_error', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_ByOwnerGroupMissingTier(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-1"

	// Superuser check
	expectUserGetByID(suite.keyMock, "user-123", false)

	// Membership check passes
	suite.keyMock.ExpectQuery("group_members gm WHERE gm.group_id").
		WithArgs(ownerGroupID, "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// No access_tier provided
	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?owner_group_id="+ownerGroupID, nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected error 'validation_error', got %v", body["error"])
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPublicKeys_SuperuserBypassesMembershipOwnerGroup(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ownerGroupID := "group-owner-su"

	superuserClaims := &middleware.Claims{
		UserID:           "superuser-1",
		Username:         "superuser",
		Email:            "super@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      true,
		TokenType:        middleware.TokenTypeFull,
	}

	// Superuser check returns true — membership check is skipped
	expectUserGetByID(suite.keyMock, "superuser-1", true)

	// GetPublicKeysForGroup with trusted tier (no membership query)
	suite.keyMock.ExpectQuery("FROM user_encryption_keys ek").
		WithArgs(ownerGroupID).
		WillReturnRows(
			sqlmock.NewRows([]string{"user_id", "public_key"}).
				AddRow("user-1", testRSA2048Keys[0]),
		)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/public-keys?owner_group_id="+ownerGroupID+"&access_tier=trusted", nil, superuserClaims)
	recorder := httptest.NewRecorder()

	suite.handler.GetPublicKeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	keys, ok := body["keys"].([]interface{})
	if !ok {
		t.Fatalf("expected keys to be an array, got %T", body["keys"])
	}
	if len(keys) != 1 {
		t.Errorf("expected 1 key, got %d", len(keys))
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

// =============================================================================
// Additional edge-case tests
// =============================================================================

func TestEncryptionHandler_UploadKeys_DBError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validRSA2048Key := generateTestRSA2048PublicKey(t)

	// Mock GetUserGroups to return empty list
	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}))

	// Transaction expectations - INSERT fails
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WithArgs(
			"user-123",
			validRSA2048Key,
			"wrapped-key",
			"salt",
			"iv",
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
		).
		WillReturnError(context.DeadlineExceeded)
	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         validRSA2048Key,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
		CurrentPassword:   testKeyPassword,
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_UploadKeys_LockUserError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validRSA2048Key := generateTestRSA2048PublicKey(t)

	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}))
	suite.keyMock.ExpectBegin()
	suite.keyMock.ExpectQuery("SELECT password_hash, token_invalidated_at FROM users").
		WithArgs("user-123").
		WillReturnError(errors.New("database timeout"))
	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         validRSA2048Key,
		WrappedPrivateKey: "wrapped-key",
		KeySalt:           "salt",
		KeyIV:             "iv",
		CurrentPassword:   testKeyPassword,
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_UpdateKeys_InvalidJSON(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	invalidBody := []byte("{not valid json}")
	req := authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", invalidBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UpdateKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_request" {
		t.Errorf("expected error 'invalid_request', got %v", body["error"])
	}
}

func TestEncryptionHandler_RotateKeys_InvalidJSON(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	invalidBody := []byte("{not valid json}")
	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", invalidBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_request" {
		t.Errorf("expected error 'invalid_request', got %v", body["error"])
	}
}

func TestEncryptionHandler_RotateKeys_DBError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	expectKeyRowLock(suite.keyMock, "previous-public-key", "previous-wrapped")
	suite.keyMock.ExpectExec("UPDATE user_encryption_keys\\s+SET public_key").
		WithArgs(validPublicKey, "wrapped-key", "salt", "iv", sqlmock.AnyArg(), "user-123").
		WillReturnError(context.DeadlineExceeded)
	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.RotateEncryptionKeyRequest{
		PublicKey:                 validPublicKey,
		WrappedPrivateKey:         "wrapped-key",
		KeySalt:                   "salt",
		KeyIV:                     "iv",
		CurrentPassword:           testKeyPassword,
		PreviousPublicKey:         "previous-public-key",
		PreviousWrappedPrivateKey: "previous-wrapped",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys/rotate", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.RotateKeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetKeys_DBError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.keyMock.ExpectQuery("SELECT user_id, public_key, wrapped_private_key, key_salt, key_iv, created_at, rotated_at FROM user_encryption_keys").
		WithArgs("user-123").
		WillReturnError(context.DeadlineExceeded)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/keys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetKeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPendingRekeys_DBError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnError(context.DeadlineExceeded)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-rekeys", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingRekeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitRekeys_InvalidJSON(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	invalidBody := []byte("{not valid json}")
	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", invalidBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_request" {
		t.Errorf("expected error 'invalid_request', got %v", body["error"])
	}
}

func TestEncryptionHandler_SubmitRekeys_RejectsPairNotInPendingSet(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// GetPendingRekeys returns nothing — the (secret, target) pair was never
	// advertised to this caller, so it must be rejected (key-injection guard).
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"})) // empty result

	suite.keyMock.ExpectBegin()
	expectRecipientLocks(suite.keyMock, []string{"target-1", "user-123"}, map[string]string{"target-1": "pub-1"})
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{
				SecretID:        "secret-1",
				TargetUserID:    "target-1",
				WrappedDEK:      generateTestWrappedDEK(),
				TargetPublicKey: "pub-1",
			},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rekeyedCount, ok := body["rekeyed"].(float64)
	if !ok {
		t.Fatalf("expected rekeyed to be a number, got %T", body["rekeyed"])
	}
	if int(rekeyedCount) != 0 {
		t.Errorf("expected rekeyed=0 (pair not in pending set), got %v", rekeyedCount)
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_UpdateKeys_DBError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	expectKeyRowLock(suite.keyMock, "pub", "old-wrapped-key")
	suite.keyMock.ExpectExec("UPDATE user_encryption_keys").
		WithArgs("wrapped-key", "salt", "iv", "user-123").
		WillReturnError(context.DeadlineExceeded)
	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.UpdateEncryptionKeyRequest{
		WrappedPrivateKey:         "wrapped-key",
		KeySalt:                   "salt",
		KeyIV:                     "iv",
		CurrentPassword:           testKeyPassword,
		PreviousWrappedPrivateKey: "old-wrapped-key",
	})

	req := authenticatedRequest(http.MethodPut, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UpdateKeys(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitRekeys_SkipsEntriesWithMissingFields(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// The pending set is loaded once up front; every entry is then skipped for
	// missing required fields before any UPDATE.
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}))

	suite.keyMock.ExpectBegin()
	expectRecipientLocks(suite.keyMock, []string{"u1", "user-123"}, map[string]string{"u1": "pub-u1"})
	suite.keyMock.ExpectCommit()

	// All entries have missing required fields — none should hit an UPDATE
	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{SecretID: "", TargetUserID: "u1", WrappedDEK: generateTestWrappedDEK()},
			{SecretID: "s2", TargetUserID: "", WrappedDEK: generateTestWrappedDEK()},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rekeyedCount, ok := body["rekeyed"].(float64)
	if !ok {
		t.Fatalf("expected rekeyed to be a number, got %T", body["rekeyed"])
	}
	if int(rekeyedCount) != 0 {
		t.Errorf("expected rekeyed=0 (all entries had missing fields), got %v", rekeyedCount)
	}

	// No DB calls should have been made for the secret mock
	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitRekeys_EmptyWrappedDEKRejected(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{{SecretID: "s1", TargetUserID: "u1", WrappedDEK: ""}},
	})
	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("expected status 400, got %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "invalid_wrapped_key") {
		t.Errorf("expected invalid_wrapped_key, got %s", recorder.Body.String())
	}
}

// =============================================================================
// GetPendingGroupRotations Tests
// =============================================================================

func TestEncryptionHandler_GetPendingGroupRotations_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	groupID := "sg-id-1"
	groupName := "Test Group"
	cols := []string{
		"secret_id", "encrypted_payload", "encryption_iv", "caller_wrapped_dek",
		"signal_group_id", "group_name", "connection_id",
		"recipient_user_id", "recipient_public_key",
	}
	// Two rows for the same secret (two recipients)
	suite.secretMock.ExpectQuery("SELECT es.id, v.encrypted_payload").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows(cols).
			AddRow("secret-1", "enc_payload", "enc_iv", "caller_dek", groupID, groupName, nil, "user-123", "pub-123").
			AddRow("secret-1", "enc_payload", "enc_iv", "caller_dek", groupID, groupName, nil, "target-user-2", "pub-2"))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-group-rotations", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingGroupRotations(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rotations, ok := body["pending_group_rotations"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_group_rotations to be an array, got %T", body["pending_group_rotations"])
	}
	if len(rotations) != 1 {
		t.Fatalf("expected 1 pending group rotation (grouped), got %d", len(rotations))
	}

	rotation, ok := rotations[0].(map[string]interface{})
	if !ok {
		t.Fatalf("expected rotation to be a map, got %T", rotations[0])
	}
	if rotation["secret_id"] != "secret-1" {
		t.Errorf("expected secret_id 'secret-1', got %v", rotation["secret_id"])
	}
	if rotation["encrypted_payload"] != "enc_payload" {
		t.Errorf("expected encrypted_payload 'enc_payload', got %v", rotation["encrypted_payload"])
	}
	recipients, ok := rotation["recipients"].([]interface{})
	if !ok {
		t.Fatalf("expected recipients to be an array, got %T", rotation["recipients"])
	}
	if len(recipients) != 2 {
		t.Errorf("expected 2 recipients, got %d", len(recipients))
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPendingGroupRotations_Empty(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	cols := []string{
		"secret_id", "encrypted_payload", "encryption_iv", "caller_wrapped_dek",
		"signal_group_id", "group_name", "connection_id",
		"recipient_user_id", "recipient_public_key",
	}
	suite.secretMock.ExpectQuery("SELECT es.id, v.encrypted_payload").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows(cols))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-group-rotations", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingGroupRotations(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	rotations, ok := body["pending_group_rotations"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_group_rotations array, got %T", body["pending_group_rotations"])
	}
	if len(rotations) != 0 {
		t.Errorf("expected 0 rotations, got %d", len(rotations))
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPendingGroupRotations_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-group-rotations", nil, nil)
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingGroupRotations(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

func TestEncryptionHandler_GetPendingGroupRotations_NilSecretRepo(t *testing.T) {
	suite := setupEncryptionTestSuiteNoSecretRepo(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-group-rotations", nil, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingGroupRotations(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	rotations, ok := body["pending_group_rotations"].([]interface{})
	if !ok || len(rotations) != 0 {
		t.Errorf("expected empty array for nil repo, got %v", body["pending_group_rotations"])
	}
}

// =============================================================================
// SubmitGroupRotation Tests
// =============================================================================

func TestEncryptionHandler_SubmitGroupRotation_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	callerWrapped := generateTestWrappedDEK()
	otherWrapped := generateTestWrappedDEK()

	// SubmitGroupRotation runs everything in one transaction: COUNT (caller pending),
	// SELECT current recipients (authoritative set), then UPDATE + DELETE + INSERT keys.
	expectRotationLookup(suite.secretMock, "secret-1", "group-1", 1, []string{"other-user", "user-123"})
	suite.secretMock.ExpectBegin()
	expectRotationLocks(suite.secretMock, "secret-1", "group-1", 1, []string{"other-user", "user-123"}, map[string]string{"other-user": "pub-other-user", "user-123": "pub-user-123"}, []string{"other-user", "user-123"})
	suite.secretMock.ExpectQuery("SELECT COUNT.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	suite.secretMock.ExpectQuery("SELECT esk.user_id.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1").
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow("user-123").AddRow("other-user"))
	suite.secretMock.ExpectExec("UPDATE encrypted_secrets").
		WithArgs("user-123", sqlmock.AnyArg(), "secret-1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.secretMock.ExpectQuery("SELECT version FROM encrypted_secret_versions").
		WithArgs("secret-1").
		WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow(1))
	suite.secretMock.ExpectExec("UPDATE encrypted_secret_versions").
		WithArgs("new-payload", "new-iv", "secret-1", 1).
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.secretMock.ExpectExec("DELETE FROM encrypted_secret_keys").
		WithArgs("secret-1", 1).
		WillReturnResult(sqlmock.NewResult(0, 2))
	suite.secretMock.ExpectExec("INSERT INTO encrypted_secret_keys").
		WithArgs("secret-1", 1, "user-123", callerWrapped, sqlmock.AnyArg(), "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.secretMock.ExpectExec("INSERT INTO encrypted_secret_keys").
		WithArgs("secret-1", 1, "other-user", otherWrapped, sqlmock.AnyArg(), "other-user").
		WillReturnResult(sqlmock.NewResult(0, 1))
	suite.secretMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		RecipientPublicKeys: map[string]string{"other-user": "pub-other-user", "user-123": "pub-user-123"},
		SecretID:         "secret-1",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: "user-123", WrappedDEK: callerWrapped},
			{UserID: "other-user", WrappedDEK: otherWrapped},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d: %s", http.StatusOK, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if rotated, _ := body["rotated"].(bool); !rotated {
		t.Errorf("expected rotated=true, got %v", body["rotated"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitGroupRotation_CallerNotInWrappedKeys(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		SecretID:         "secret-1",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			// Caller (user-123) not included — should be rejected
			{UserID: "other-user", WrappedDEK: generateTestWrappedDEK()},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d", http.StatusBadRequest, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected validation_error, got %v", body["error"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitGroupRotation_NotPending(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// COUNT returns 0 — caller is not a pending group rotation survivor for this secret
	expectSecretScopeLookup(suite.secretMock, []string{"secret-999"}, nil)
	suite.secretMock.ExpectQuery("SELECT version FROM encrypted_secret_versions WHERE secret_id = \\? AND state = 'current'$").
		WithArgs("secret-999").
		WillReturnRows(sqlmock.NewRows([]string{"version"}))
	suite.secretMock.ExpectBegin()
	expectRecipientLocks(suite.secretMock, []string{"user-123"}, map[string]string{"user-123": "pub-user-123"})
	suite.secretMock.ExpectQuery("SELECT COUNT").
		WithArgs("secret-999", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	suite.secretMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		RecipientPublicKeys: map[string]string{"user-123": "pub-user-123"},
		SecretID:         "secret-999",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: "user-123", WrappedDEK: generateTestWrappedDEK()},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusForbidden {
		t.Errorf("expected status %d, got %d", http.StatusForbidden, recorder.Code)
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitGroupRotation_DropsSurvivor(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Caller is pending, but the authoritative recipient set includes a survivor (other-user)
	// the caller omitted from wrapped_keys. The rotation must be rejected so survivors keep access.
	expectRotationLookup(suite.secretMock, "secret-1", "group-1", 1, []string{"other-user", "user-123"})
	suite.secretMock.ExpectBegin()
	expectRotationLocks(suite.secretMock, "secret-1", "group-1", 1, []string{"other-user", "user-123"}, map[string]string{"other-user": "pub-other-user", "user-123": "pub-user-123"}, []string{"other-user", "user-123"})
	suite.secretMock.ExpectQuery("SELECT COUNT.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	suite.secretMock.ExpectQuery("SELECT esk.user_id.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1").
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow("user-123").AddRow("other-user"))
	suite.secretMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		RecipientPublicKeys: map[string]string{"user-123": "pub-user-123"},
		SecretID:         "secret-1",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			// Only the caller — other-user (a survivor) is dropped.
			{UserID: "user-123", WrappedDEK: generateTestWrappedDEK()},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d: %s", http.StatusBadRequest, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected validation_error, got %v", body["error"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitGroupRotation_ForgedRecipient(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Caller is pending, but wrapped_keys includes a user (removed-user) who is no longer a
	// current recipient. The rotation must be rejected so removed members cannot be re-granted access.
	expectRotationLookup(suite.secretMock, "secret-1", "group-1", 1, []string{"user-123"})
	suite.secretMock.ExpectBegin()
	expectRotationLocks(suite.secretMock, "secret-1", "group-1", 1, []string{"removed-user", "user-123"}, map[string]string{"removed-user": "pub-removed-user", "user-123": "pub-user-123"}, []string{"user-123"})
	suite.secretMock.ExpectQuery("SELECT COUNT.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	suite.secretMock.ExpectQuery("SELECT esk.user_id.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1").
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow("user-123"))
	suite.secretMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		RecipientPublicKeys: map[string]string{"removed-user": "pub-removed-user", "user-123": "pub-user-123"},
		SecretID:         "secret-1",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: "user-123", WrappedDEK: generateTestWrappedDEK()},
			// removed-user is not a current recipient.
			{UserID: "removed-user", WrappedDEK: generateTestWrappedDEK()},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d: %s", http.StatusBadRequest, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected validation_error, got %v", body["error"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitGroupRotation_RejectsIncludedSuperuser(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Caller is pending. wrapped_keys tries to include a superuser, which must be rejected.
	// The current recipients query filters out superusers, so superuser-123 won't be in the
	// authoritative set, causing the exact-set validation to fail.
	expectRotationLookup(suite.secretMock, "secret-1", "group-1", 1, []string{"user-123"})
	suite.secretMock.ExpectBegin()
	expectRotationLocks(suite.secretMock, "secret-1", "group-1", 1, []string{"superuser-123", "user-123"}, map[string]string{"superuser-123": "pub-superuser-123", "user-123": "pub-user-123"}, []string{"user-123"})
	suite.secretMock.ExpectQuery("SELECT COUNT.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	suite.secretMock.ExpectQuery("SELECT esk.user_id.*FROM encrypted_secret_keys esk.*LOCK IN SHARE MODE").
		WithArgs("secret-1").
		WillReturnRows(sqlmock.NewRows([]string{"user_id"}).AddRow("user-123"))
	suite.secretMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		RecipientPublicKeys: map[string]string{"superuser-123": "pub-superuser-123", "user-123": "pub-user-123"},
		SecretID:         "secret-1",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: "user-123", WrappedDEK: generateTestWrappedDEK()},
			// superuser-123 was a recipient but became a superuser and is excluded
			{UserID: "superuser-123", WrappedDEK: generateTestWrappedDEK()},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d: %s", http.StatusBadRequest, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected validation_error, got %v", body["error"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetPendingGroupRotations_ExcludesSuperuserCaller(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Superuser caller should get no pending rotations (filtered at discovery).
	// The query checks u_self.is_superuser = FALSE, so superuser callers match no rows.
	superuserClaims := &middleware.Claims{
		UserID:           "superuser-123",
		Username:         "superuser",
		Email:            "super@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      true,
		TokenType:        middleware.TokenTypeFull,
	}

	// Mock the complex GetPendingGroupRotations query with columns in the right order
	suite.secretMock.ExpectQuery(
		"SELECT es.id, v.encrypted_payload, v.encryption_iv, " +
			"esk_self.wrapped_dek AS caller_wrapped_dek, " +
			"sg.id AS signal_group_id, sg.group_name, sg.connection_id, " +
			"esk_all.user_id AS recipient_user_id, " +
			"uek.public_key AS recipient_public_key " +
			"FROM encrypted_secret_keys esk_self " +
			"INNER JOIN users u_self ON esk_self.user_id = u_self.id " +
			"INNER JOIN encrypted_secrets es ON esk_self.secret_id = es.id " +
			"INNER JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current' AND esk_self.version = v.version " +
			"INNER JOIN encrypted_secret_keys esk_all ON esk_all.secret_id = es.id AND esk_all.version = v.version " +
			"INNER JOIN user_encryption_keys uek ON esk_all.user_id = uek.user_id " +
			"INNER JOIN users u ON esk_all.user_id = u.id " +
			"LEFT JOIN signal_groups sg ON es.signal_group_id = sg.id " +
			"WHERE esk_self.user_id = \\? " +
			"AND esk_self.group_rotation_pending = TRUE " +
			"AND esk_self.wrapped_dek != '' " +
			"AND u_self.is_superuser = FALSE " +
			"AND u.is_superuser = FALSE " +
			"AND .* " +
			"ORDER BY es.id, esk_all.user_id").
		WithArgs("superuser-123").
		WillReturnRows(sqlmock.NewRows([]string{
			"id", "encrypted_payload", "encryption_iv", "caller_wrapped_dek",
			"signal_group_id", "group_name", "connection_id",
			"recipient_user_id", "recipient_public_key",
		})) // Empty result set

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-group-rotations", nil, superuserClaims)
	recorder := httptest.NewRecorder()

	suite.handler.GetPendingGroupRotations(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	rotations, ok := body["pending_group_rotations"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_group_rotations to be an array, got %T", body["pending_group_rotations"])
	}
	if len(rotations) != 0 {
		t.Errorf("expected 0 pending rotations for superuser caller, got %d", len(rotations))
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_SubmitGroupRotation_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", []byte(`{}`), nil)
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

// =============================================================================
// Wrapped DEK Validation Tests
// =============================================================================

func TestEncryptionHandler_SubmitRekeys_WrongLengthWrappedKey(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Generate a wrapped key that's not exactly 256 bytes after base64 decoding
	wrongLengthKey := base64.StdEncoding.EncodeToString(make([]byte, 200)) // 200 bytes, not 256

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{
				SecretID:     "secret-1",
				TargetUserID: "user-456",
				WrappedDEK:   wrongLengthKey,
			},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	// Should reject with 400 invalid_wrapped_key
	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d: %s", http.StatusBadRequest, recorder.Code, recorder.Body.String())
	}

	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_wrapped_key" {
		t.Errorf("expected invalid_wrapped_key error, got %v", body["error"])
	}
}

func TestEncryptionHandler_SubmitRekeys_SuperuserExclusion(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	ordinaryDEK := generateTestWrappedDEK()
	superuserDEK := generateTestWrappedDEK()

	// Pending set: (secret-1, ordinary) and (secret-2, superuser)
	// The mock returns both pairs; the superuser's UPDATE affects 0 rows and must not be counted
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}).
			AddRow("secret-1", "ordinary-user", "pub-ord", "caller-dek-1", "group-1", "Group 1", nil).
			AddRow("secret-2", "superuser-user", "pub-su", "caller-dek-2", "group-2", "Group 2", nil))

	expectSecretScopeLookup(suite.secretMock, []string{"secret-1", "secret-2"}, []string{"group-1", "group-2"})
	suite.keyMock.ExpectBegin()
	expectGroupLocks(suite.keyMock, "group-1", "group-2")
	expectRecipientLocks(suite.keyMock, []string{"ordinary-user", "superuser-user", "user-123"}, map[string]string{"ordinary-user": "pub-ord", "superuser-user": "pub-su"})

	// Ordinary member rekey succeeds
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs(rekeyUpdateArgs(ordinaryDEK, "secret-1", "ordinary-user", "user-123")...).
		WillReturnResult(sqlmock.NewResult(0, 1))

	// Mocked 0-row UPDATE for the superuser pair
	suite.keyMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs(rekeyUpdateArgs(superuserDEK, "secret-2", "superuser-user", "user-123")...).
		WillReturnResult(sqlmock.NewResult(0, 0)) // 0 rows affected = rejection
	suite.keyMock.ExpectCommit()

	// Audit log only for ordinary member (0-row update is not audited)
	suite.keyMock.ExpectExec("INSERT INTO audit_log").
		WithArgs(sqlmock.AnyArg(), "user-123", models.AuditActionRekeySubmit, nil, "secret-1", sqlmock.AnyArg(), nil, nil, sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(0, 1))

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{SecretID: "secret-1", TargetUserID: "ordinary-user", WrappedDEK: ordinaryDEK, TargetPublicKey: "pub-ord"},
			{SecretID: "secret-2", TargetUserID: "superuser-user", WrappedDEK: superuserDEK, TargetPublicKey: "pub-su"},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rekeyedCount, ok := body["rekeyed"].(float64)
	if !ok {
		t.Fatalf("expected rekeyed to be a number, got %T", body["rekeyed"])
	}
	// Only ordinary member succeeds; a 0-row UPDATE is not counted
	if int(rekeyedCount) != 1 {
		t.Errorf("expected rekeyed=1 (0-row update not counted), got %v", rekeyedCount)
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet secret mock expectations: %v", err)
	}
	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet key mock expectations: %v", err)
	}
}

// TestEncryptionHandler_SubmitRekeys_SuperuserExclusion_IntegrationDB tests the handler with real DB predicates
// It verifies that a target promoted to superuser after the caller fetched its pending list is skipped:
// the handler's fresh pending-set check drops the pair before SubmitRekey runs (the SQL write-boundary
// guard itself is covered by TestSubmitRekey_PromotionRace).
func TestEncryptionHandler_SubmitRekeys_SuperuserExclusion_IntegrationDB(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return // testDB skipped due to missing TEST_DB_HOST
	}

	ctx := context.Background()
	caller := encCreateUser(t, db, "handler_caller")
	ordinary := encCreateUser(t, db, "handler_ordinary")
	superuser := encCreateUser(t, db, "handler_superuser")

	// Initially all ordinary
	region := encCreateRegion(t, db, caller.ID, "Handler Test Region")
	group := encCreateSignalGroup(t, db, region.ID, caller.ID)
	encAddGroupMembers(t, db, *group.OwnerGroupID, false, ordinary.ID, superuser.ID)

	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", caller.ID, ordinary.ID, superuser.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE user_id IN (?, ?, ?)", caller.ID, ordinary.ID, superuser.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?)", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?, ?)", caller.ID, ordinary.ID, superuser.ID)
	}()

	// Create encryption keys for all users
	ekRepo := database.NewEncryptionKeyRepository(db)
	publicKeys := map[string]string{}
	for _, user := range []*models.User{caller, ordinary, superuser} {
		publicKeys[user.ID] = generateTestRSA2048PublicKey(t)
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: user.ID, PublicKey: publicKeys[user.ID], WrappedPrivateKey: "priv",
			KeySalt: "salt_handler_" + user.ID[:6], KeyIV: "iv_h_" + user.ID[:6],
		}); err != nil {
			t.Fatalf("Failed to create encryption key: %v", err)
		}
	}

	// Create secret with wrapped keys for all users
	secretRepo := database.NewEncryptedSecretRepository(db)
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "payload",
		EncryptionIV:     "iv_test",
		UpdatedBy:        caller.ID,
	}
	if err := secretRepo.Create(ctx, secret, []models.WrappedKeyEntry{
		{UserID: caller.ID, WrappedDEK: "dek_caller"},
		{UserID: ordinary.ID, WrappedDEK: "dek_ordinary_old"},
		{UserID: superuser.ID, WrappedDEK: "dek_superuser_old"},
	}); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Flag all for rekey while all are still ordinary
	for _, user := range []*models.User{ordinary, superuser} {
		if err := secretRepo.FlagRekeyForUser(ctx, user.ID); err != nil {
			t.Fatalf("Failed to flag rekey: %v", err)
		}
	}

	// Caller (ordinary member) discovers pending rekeys
	rekeys, err := secretRepo.GetPendingRekeys(ctx, caller.ID)
	if err != nil {
		t.Fatalf("Failed to get pending rekeys: %v", err)
	}
	if len(rekeys) != 2 {
		t.Errorf("expected 2 pending rekeys at discovery time, got %d", len(rekeys))
	}

	// Promote superuser to superuser status AFTER discovery, simulating race
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", superuser.ID); err != nil {
		t.Fatalf("Failed to mark superuser: %v", err)
	}

	// Handler submits rekeys for both targets
	regionRepo := database.NewRegionRepository(db)
	userRepo := database.NewUserRepository(db)
	groupRepo := database.NewGroupRepository(db)
	signalGroupRepo := database.NewSignalGroupRepository(db)
	connectionRepo := database.NewConnectionRepository(db)
	auditRepo := database.NewAuditRepository(db)
	schoolRepo := database.NewSchoolRepository(db)

	handler := NewEncryptionHandler(
		db, ekRepo, secretRepo, regionRepo, schoolRepo, userRepo, groupRepo,
		signalGroupRepo, connectionRepo, auditRepo,
	)

	ordinaryNewDEK := generateTestWrappedDEK()
	superuserForgedDEK := generateTestWrappedDEK()

	requestBody, _ := json.Marshal(models.SubmitRekeysRequest{
		Rekeys: []models.RekeyEntry{
			{SecretID: secret.ID, TargetUserID: ordinary.ID, WrappedDEK: ordinaryNewDEK, TargetPublicKey: publicKeys[ordinary.ID]},
			{SecretID: secret.ID, TargetUserID: superuser.ID, WrappedDEK: superuserForgedDEK, TargetPublicKey: publicKeys[superuser.ID]},
		},
	})

	claims := &middleware.Claims{
		UserID:           caller.ID,
		Username:         "caller",
		Email:            "caller@test.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      false,
		TokenType:        middleware.TokenTypeFull,
	}
	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", requestBody, claims)
	recorder := httptest.NewRecorder()

	handler.SubmitRekeys(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	body := parseResponseBody(t, recorder)
	rekeyedCount, ok := body["rekeyed"].(float64)
	if !ok {
		t.Fatalf("expected rekeyed to be a number, got %T", body["rekeyed"])
	}
	// Only ordinary member succeeds; superuser is skipped during discovery
	if int(rekeyedCount) != 1 {
		t.Errorf("expected rekeyed=1 (superuser skipped during discovery), got %v", rekeyedCount)
	}

	// Verify ordinary member's key was updated
	ordinaryDEK, err := secretRepo.GetWrappedDEK(ctx, secret.ID, ordinary.ID)
	if err != nil {
		t.Fatalf("Failed to get ordinary user's DEK: %v", err)
	}
	if ordinaryDEK != ordinaryNewDEK {
		t.Errorf("expected ordinary user's DEK to be updated to '%s', got '%s'", ordinaryNewDEK, ordinaryDEK)
	}

	// Verify superuser's key was NOT updated
	superuserDEK, err := secretRepo.GetWrappedDEK(ctx, secret.ID, superuser.ID)
	if err != nil {
		t.Fatalf("Failed to get superuser's DEK: %v", err)
	}
	if superuserDEK != "dek_superuser_old" {
		t.Errorf("expected superuser's DEK to remain 'dek_superuser_old', got '%s'", superuserDEK)
	}

	// Verify superuser's rekey_needed flag is still TRUE via direct DB query
	var superuserStillNeeded bool
	if err := db.QueryRowContext(ctx,
		"SELECT rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
		secret.ID, superuser.ID).Scan(&superuserStillNeeded); err != nil {
		t.Fatalf("Failed to check superuser's rekey_needed: %v", err)
	}
	if !superuserStillNeeded {
		t.Errorf("expected superuser's rekey_needed to remain TRUE after submission")
	}

	// Verify audit logs: ordinary member should have a rekey_submit entry
	var ordinaryAuditCount int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM audit_log WHERE user_id = ? AND action = ? AND resource_id = ? "+
			"AND JSON_UNQUOTE(JSON_EXTRACT(details, '$.target_user_id')) = ?",
		caller.ID, models.AuditActionRekeySubmit, secret.ID, ordinary.ID).Scan(&ordinaryAuditCount); err != nil {
		t.Fatalf("Failed to count audit logs: %v", err)
	}
	if ordinaryAuditCount != 1 {
		t.Errorf("expected 1 rekey_submit audit log for ordinary target, got %d", ordinaryAuditCount)
	}

	// Verify no audit log for superuser target
	var superuserAuditCount int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM audit_log WHERE action = ? AND resource_id = ? "+
			"AND JSON_UNQUOTE(JSON_EXTRACT(details, '$.target_user_id')) = ?",
		models.AuditActionRekeySubmit, secret.ID, superuser.ID).Scan(&superuserAuditCount); err != nil {
		t.Fatalf("Failed to count superuser audit logs: %v", err)
	}
	if superuserAuditCount != 0 {
		t.Errorf("expected 0 rekey_submit audit logs for superuser target, got %d", superuserAuditCount)
	}
}

func TestEncryptionHandler_UploadKeys_LargeWrappedPrivateKey(t *testing.T) {
	// WrappedPrivateKey is an AES-GCM wrapped PKCS8 private key (not RSA-2048 wrapped DEK).
	// It can be arbitrary size and should not be validated to 256 bytes.
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	// Simulate a large PKCS8 backup (~1.2 KB)
	largeWrappedKey := base64.StdEncoding.EncodeToString(make([]byte, 1200))

	// Mock GetUserGroups to return empty list (user has no groups)
	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}))

	// Transaction expectations
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WithArgs(
			"user-123",
			validPublicKey,
			largeWrappedKey,
			"test-salt",
			"test-iv",
			sqlmock.AnyArg(), // created_at
			sqlmock.AnyArg(), // rotated_at
		).
		WillReturnResult(sqlmock.NewResult(1, 1))
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         validPublicKey,
		WrappedPrivateKey: largeWrappedKey,
		KeySalt:           "test-salt",
		KeyIV:             "test-iv",
		CurrentPassword:   testKeyPassword,
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusCreated {
		t.Errorf("expected status %d, got %d: %s", http.StatusCreated, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if stored, ok := body["stored"].(bool); !ok || !stored {
		t.Errorf("expected stored=true, got %v", body["stored"])
	}
}

func TestEncryptionHandler_UploadKeys_CreatesPlaceholdersForExistingGroups(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	// Mock GetUserGroups to return groups that the user belongs to
	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}).
			AddRow("group-1", "Test Group 1", "Test Description 1", "active", "unlisted", nil, "admin-1", time.Now(), time.Now(), nil).
			AddRow("group-2", "Test Group 2", "Test Description 2", "active", "unlisted", nil, "admin-1", time.Now(), time.Now(), nil))

	// Mock single atomic transaction containing key insert + all placeholder inserts
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)

	// Mock the key creation within the transaction
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WithArgs(
			"user-123",
			validPublicKey,
			"test-wrapped-private-key",
			"test-salt",
			"test-iv",
			sqlmock.AnyArg(), // created_at
			sqlmock.AnyArg(), // rotated_at
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// Mock InsertMembershipPlaceholders calls for each group within the same transaction
	for i := 1; i <= 2; i++ {
		// Mock the user_encryption_keys check in InsertMembershipPlaceholders
		suite.keyMock.ExpectQuery("SELECT 1 FROM user_encryption_keys WHERE user_id = ?").
			WithArgs("user-123").
			WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))

		// Mock the INSERT IGNORE for placeholder creation
		// The query binds the user once, then the group
		suite.keyMock.ExpectExec("INSERT IGNORE INTO encrypted_secret_keys").
			WithArgs(placeholderInsertArgs("user-123", "group-"+fmt.Sprintf("%d", i))...).
			WillReturnResult(sqlmock.NewResult(0, 0))
	}

	// Mock single transaction Commit
	suite.keyMock.ExpectCommit()

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         validPublicKey,
		WrappedPrivateKey: "test-wrapped-private-key",
		KeySalt:           "test-salt",
		KeyIV:             "test-iv",
		CurrentPassword:   testKeyPassword,
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	if recorder.Code != http.StatusCreated {
		t.Errorf("expected status %d, got %d: %s", http.StatusCreated, recorder.Code, recorder.Body.String())
	}

	body := parseResponseBody(t, recorder)
	if stored, ok := body["stored"].(bool); !ok || !stored {
		t.Errorf("expected stored=true, got %v", body["stored"])
	}
}

func TestEncryptionHandler_UploadKeys_FailureAndRetry(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	validPublicKey := generateTestRSA2048PublicKey(t)

	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}).
			AddRow("group-1", "Test Group 1", "Test Description 1", "active", "unlisted", nil, "admin-1", time.Now(), time.Now(), nil))

	// First attempt transaction
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WithArgs(
			"user-123",
			validPublicKey,
			"test-wrapped-private-key",
			"test-salt",
			"test-iv",
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	// First placeholder insert fails, causing rollback
	suite.keyMock.ExpectQuery("SELECT 1 FROM user_encryption_keys WHERE user_id = ?").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))

	suite.keyMock.ExpectExec("INSERT IGNORE INTO encrypted_secret_keys").
		WillReturnError(errors.New("database error"))

	suite.keyMock.ExpectRollback()

	requestBody, _ := json.Marshal(models.CreateEncryptionKeyRequest{
		PublicKey:         validPublicKey,
		WrappedPrivateKey: "test-wrapped-private-key",
		KeySalt:           "test-salt",
		KeyIV:             "test-iv",
		CurrentPassword:   testKeyPassword,
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.UploadKeys(recorder, req)

	// First attempt should fail with 500
	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d on first attempt, got %d: %s", http.StatusInternalServerError, recorder.Code, recorder.Body.String())
	}

	suite.keyMock.ExpectQuery("SELECT .* FROM `groups` g").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "description", "status", "visibility", "founding_threshold", "created_by", "created_at", "updated_at", "graduated_at"}).
			AddRow("group-1", "Test Group 1", "Test Description 1", "active", "unlisted", nil, "admin-1", time.Now(), time.Now(), nil))

	// Second attempt transaction (succeeds)
	suite.keyMock.ExpectBegin()
	expectKeyWriteLock(suite.keyMock)
	suite.keyMock.ExpectExec("INSERT INTO user_encryption_keys").
		WithArgs(
			"user-123",
			validPublicKey,
			"test-wrapped-private-key",
			"test-salt",
			"test-iv",
			sqlmock.AnyArg(),
			sqlmock.AnyArg(),
		).
		WillReturnResult(sqlmock.NewResult(1, 1))

	suite.keyMock.ExpectQuery("SELECT 1 FROM user_encryption_keys WHERE user_id = ?").
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"1"}).AddRow(1))

	suite.keyMock.ExpectExec("INSERT IGNORE INTO encrypted_secret_keys").
		WithArgs(placeholderInsertArgs("user-123", "group-1")...).
		WillReturnResult(sqlmock.NewResult(0, 0))

	suite.keyMock.ExpectCommit()

	recorder = httptest.NewRecorder()
	req = authenticatedRequest(http.MethodPost, "/api/v1/encryption/keys", requestBody, testClaims())

	suite.handler.UploadKeys(recorder, req)

	// Second attempt should succeed
	if recorder.Code != http.StatusCreated {
		t.Errorf("expected status %d on retry, got %d: %s", http.StatusCreated, recorder.Code, recorder.Body.String())
	}

	body := parseResponseBody(t, recorder)
	if stored, ok := body["stored"].(bool); !ok || !stored {
		t.Errorf("expected stored=true on retry, got %v", body["stored"])
	}
}

func TestEncryptionHandler_SubmitGroupRotation_InvalidWrappedKeyLength(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// Create wrapped keys with wrong lengths
	validWrappedKey := base64.StdEncoding.EncodeToString(make([]byte, 256))
	invalidWrappedKey := base64.StdEncoding.EncodeToString(make([]byte, 200))

	requestBody, _ := json.Marshal(models.SubmitGroupRotationRequest{
		SecretID:         "secret-1",
		EncryptedPayload: "new-payload",
		EncryptionIV:     "new-iv",
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: "user-123", WrappedDEK: validWrappedKey},
			{UserID: "user-456", WrappedDEK: invalidWrappedKey},
		},
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/group-rekey", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.SubmitGroupRotation(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d: %s", http.StatusBadRequest, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "invalid_wrapped_key" {
		t.Errorf("expected invalid_wrapped_key error, got %v", body["error"])
	}
}

// =============================================================================
// ReportUndecryptable Tests
// =============================================================================

func TestEncryptionHandler_ReportUndecryptable_Success(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// FlagRekeyForCaller first checks existence via SELECT
	suite.secretMock.ExpectQuery("SELECT 1 FROM encrypted_secret_keys").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))

	// Then updates the row
	suite.secretMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs("secret-1", "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))

	requestBody, _ := json.Marshal(map[string]string{
		"secret_id": "secret-1",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/report-undecryptable", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.ReportUndecryptable(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d: %s", http.StatusOK, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["flagged"] != true {
		t.Errorf("expected flagged=true, got %v", body["flagged"])
	}
}

func TestEncryptionHandler_ReportUndecryptable_NotFound(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// FlagRekeyForCaller checks existence first, returns no rows
	suite.secretMock.ExpectQuery("SELECT 1 FROM encrypted_secret_keys").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	requestBody, _ := json.Marshal(map[string]string{
		"secret_id": "secret-1",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/report-undecryptable", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.ReportUndecryptable(recorder, req)

	if recorder.Code != http.StatusNotFound {
		t.Errorf("expected status %d, got %d: %s", http.StatusNotFound, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "not_found" {
		t.Errorf("expected not_found error, got %v", body["error"])
	}
}

func TestEncryptionHandler_ReportUndecryptable_MissingSecretID(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	requestBody, _ := json.Marshal(map[string]string{})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/report-undecryptable", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.ReportUndecryptable(recorder, req)

	if recorder.Code != http.StatusBadRequest {
		t.Errorf("expected status %d, got %d: %s", http.StatusBadRequest, recorder.Code, recorder.Body.String())
	}
	body := parseResponseBody(t, recorder)
	if body["error"] != "validation_error" {
		t.Errorf("expected validation_error, got %v", body["error"])
	}
}

func TestEncryptionHandler_ReportUndecryptable_AppearsPendingRekeys(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	// FlagRekeyForCaller first checks existence via SELECT
	suite.secretMock.ExpectQuery("SELECT 1 FROM encrypted_secret_keys").
		WithArgs("secret-1", "user-123").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))

	// User reports undecryptable, sets rekey_needed = TRUE on their row
	suite.secretMock.ExpectExec("UPDATE encrypted_secret_keys").
		WithArgs("secret-1", "user-123").
		WillReturnResult(sqlmock.NewResult(0, 1))

	requestBody, _ := json.Marshal(map[string]string{
		"secret_id": "secret-1",
	})

	req := authenticatedRequest(http.MethodPost, "/api/v1/encryption/report-undecryptable", requestBody, testClaims())
	recorder := httptest.NewRecorder()

	suite.handler.ReportUndecryptable(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}

	// Now another recipient (user-456) should see this secret in their pending rekeys
	columns := []string{"secret_id", "target_user_id", "target_public_key", "caller_wrapped_dek", "group_id", "group_name", "connection_id"}
	suite.secretMock.ExpectQuery("SELECT DISTINCT esk_need.secret_id").
		WithArgs("user-456").
		WillReturnRows(
			sqlmock.NewRows(columns).
				AddRow("secret-1", "user-123", "target-pub-key", "caller-dek", "group-1", "Test Group", nil),
		)

	otherUserClaims := &middleware.Claims{
		UserID:           "user-456",
		Username:         "other-user",
		Email:            "other@example.com",
		VerificationTier: models.TierPostcard,
		IsSuperuser:      false,
		TokenType:        middleware.TokenTypeFull,
	}
	req2 := authenticatedRequest(http.MethodGet, "/api/v1/encryption/pending-rekeys", nil, otherUserClaims)
	recorder2 := httptest.NewRecorder()

	suite.handler.GetPendingRekeys(recorder2, req2)

	if recorder2.Code != http.StatusOK {
		t.Errorf("expected status %d, got %d", http.StatusOK, recorder2.Code)
	}

	body := parseResponseBody(t, recorder2)
	pendingRekeys, ok := body["pending_rekeys"].([]interface{})
	if !ok {
		t.Fatalf("expected pending_rekeys to be an array, got %T", body["pending_rekeys"])
	}
	if len(pendingRekeys) != 1 {
		t.Errorf("expected 1 pending rekey, got %d", len(pendingRekeys))
	}

	// Verify the flagged entry is for the reported secret
	firstEntry := pendingRekeys[0].(map[string]interface{})
	if firstEntry["secret_id"] != "secret-1" {
		t.Errorf("expected secret_id 'secret-1', got %v", firstEntry["secret_id"])
	}
	if firstEntry["target_user_id"] != "user-123" {
		t.Errorf("expected target_user_id 'user-123', got %v", firstEntry["target_user_id"])
	}

	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}
