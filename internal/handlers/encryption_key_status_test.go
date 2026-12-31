package handlers

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const countPendingQuery = "SELECT COUNT\\(\\*\\) FROM encrypted_secret_keys esk " +
	"INNER JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current' " +
	"WHERE esk.user_id = \\? AND \\(esk.wrapped_dek = '' OR esk.rekey_needed = TRUE\\)"

func TestEncryptionHandler_GetKeyStatus_CountsPendingSecrets(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.secretMock.ExpectQuery(countPendingQuery).
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(3))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/key-status", nil, testClaims())
	recorder := httptest.NewRecorder()
	suite.handler.GetKeyStatus(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	if body["pending_secrets"] != float64(3) {
		t.Errorf("expected pending_secrets 3, got %v", body["pending_secrets"])
	}
	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet mock expectations: %v", err)
	}
}

func TestEncryptionHandler_GetKeyStatus_NothingPending(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.secretMock.ExpectQuery(countPendingQuery).
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/key-status", nil, testClaims())
	recorder := httptest.NewRecorder()
	suite.handler.GetKeyStatus(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	if body["pending_secrets"] != float64(0) {
		t.Errorf("expected pending_secrets 0, got %v", body["pending_secrets"])
	}
}

func TestEncryptionHandler_GetKeyStatus_DatabaseError(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	suite.secretMock.ExpectQuery(countPendingQuery).
		WithArgs("user-123").
		WillReturnError(errors.New("connection refused"))

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/key-status", nil, testClaims())
	recorder := httptest.NewRecorder()
	suite.handler.GetKeyStatus(recorder, req)

	if recorder.Code != http.StatusInternalServerError {
		t.Errorf("expected status %d, got %d", http.StatusInternalServerError, recorder.Code)
	}
}

func TestEncryptionHandler_GetKeyStatus_NoSecretRepo(t *testing.T) {
	suite := setupEncryptionTestSuiteNoSecretRepo(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/key-status", nil, testClaims())
	recorder := httptest.NewRecorder()
	suite.handler.GetKeyStatus(recorder, req)

	if recorder.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, recorder.Code)
	}
	body := parseResponseBody(t, recorder)
	if body["pending_secrets"] != float64(0) {
		t.Errorf("expected pending_secrets 0, got %v", body["pending_secrets"])
	}
}

func TestEncryptionHandler_GetKeyStatus_MissingAuth(t *testing.T) {
	suite := setupEncryptionTestSuite(t)

	req := authenticatedRequest(http.MethodGet, "/api/v1/encryption/key-status", nil, nil)
	recorder := httptest.NewRecorder()
	suite.handler.GetKeyStatus(recorder, req)

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("expected status %d, got %d", http.StatusUnauthorized, recorder.Code)
	}
}

// TestRouter_EncryptionKeyEndpointsRequireFullToken drives the real router: tokens issued
// before MFA completes (mfa_setup, pending_mfa) and before email verification must not
// reach key backup, rotation or key-status endpoints. No database expectations are set,
// so any request that got past the middleware would fail the sqlmock check.
func TestRouter_EncryptionKeyEndpointsRequireFullToken(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	jwtAuth := testJWTAuth()
	router := NewRouter(nil, nil, nil, nil, nil, nil, suite.handler, nil, nil, jwtAuth, nil, nil, nil, nil, nil).Setup()

	user := &models.User{ID: "user-123", Username: "testuser", Email: "test@example.com"}
	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/encryption/keys", ""},
		{http.MethodPut, "/api/v1/encryption/keys", `{"wrapped_private_key":"a","key_salt":"b","key_iv":"c"}`},
		{http.MethodPost, "/api/v1/encryption/keys", `{}`},
		{http.MethodPost, "/api/v1/encryption/keys/rotate", `{}`},
		{http.MethodGet, "/api/v1/encryption/key-status", ""},
	}

	for _, tokenType := range []middleware.TokenType{
		middleware.TokenTypeMFASetup,
		middleware.TokenTypePendingMFA,
		middleware.TokenTypeEmailUnverified,
	} {
		token, err := jwtAuth.GenerateTokenWithType(user, tokenType)
		if err != nil {
			t.Fatalf("failed to generate %s token: %v", tokenType, err)
		}
		for _, ep := range endpoints {
			t.Run(string(tokenType)+" "+ep.method+" "+ep.path, func(t *testing.T) {
				req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				if rec.Code != http.StatusForbidden {
					t.Errorf("expected status %d, got %d (%s)", http.StatusForbidden, rec.Code, rec.Body.String())
				}
			})
		}
	}

	// Anonymous requests are rejected too.
	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, ep.path, strings.NewReader(ep.body))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s %s: expected status %d, got %d", ep.method, ep.path, http.StatusUnauthorized, rec.Code)
		}
	}

	if err := suite.keyMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unexpected key repository activity: %v", err)
	}
	if err := suite.secretMock.ExpectationsWereMet(); err != nil {
		t.Errorf("unexpected secret repository activity: %v", err)
	}
}

// TestRouter_EncryptionKeyStatusAcceptsFullToken confirms the route is wired to the handler.
func TestRouter_EncryptionKeyStatusAcceptsFullToken(t *testing.T) {
	suite := setupEncryptionTestSuite(t)
	jwtAuth := testJWTAuth()
	router := NewRouter(nil, nil, nil, nil, nil, nil, suite.handler, nil, nil, jwtAuth, nil, nil, nil, nil, nil).Setup()

	suite.secretMock.ExpectQuery(countPendingQuery).
		WithArgs("user-123").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))

	token, err := jwtAuth.GenerateTokenWithType(&models.User{ID: "user-123", Username: "testuser", Email: "test@example.com"}, middleware.TokenTypeFull)
	if err != nil {
		t.Fatalf("failed to generate token: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/encryption/key-status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d (%s)", http.StatusOK, rec.Code, rec.Body.String())
	}
	body := parseResponseBody(t, rec)
	if body["pending_secrets"] != float64(2) {
		t.Errorf("expected pending_secrets 2, got %v", body["pending_secrets"])
	}
}
