package handlers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

// testDB returns a database connection for testing
func testDB(t *testing.T) *database.DB {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping handler tests")
		return nil
	}

	port := 3306
	if p := os.Getenv("TEST_DB_PORT"); p != "" {
		_, _ = fmt.Sscanf(p, "%d", &port)
	}

	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     port,
		User:     getEnvOrDefault("TEST_DB_USER", "root"),
		Password: getEnvOrDefault("TEST_DB_PASSWORD", ""),
		Name:     getEnvOrDefault("TEST_DB_NAME", "communityrapidresponse_test"),
		Charset:  "utf8mb4",
	}

	db, err := database.New(cfg)
	if err != nil {
		t.Skipf("Failed to connect to test database (skipping): %v", err)
		return nil
	}

	t.Cleanup(func() {
		if db != nil {
			_ = db.Close()
		}
	})

	return db
}

func getEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

func testJWTAuth() *middleware.JWTAuth {
	return middleware.NewJWTAuth(&config.JWTConfig{
		Secret:          "test_secret_key_at_least_32_characters_long",
		ExpirationHours: 24,
		Issuer:          "test_issuer",
	})
}

func getUserByEmail(t *testing.T, db *database.DB, email string) *models.User {
	userRepo := database.NewUserRepository(db)
	user, err := userRepo.GetByEmail(context.Background(), email)
	if err != nil {
		t.Fatalf("Failed to get user by email %s: %v", email, err)
	}
	return user
}

func getUserIDByEmail(db *database.DB, email string) string {
	var userID string
	_ = db.QueryRowContext(context.Background(), "SELECT id FROM users WHERE email = ?", email).Scan(&userID)
	return userID
}

func TestAuthHandler_Register(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	// Clean up any existing test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@registertest.com'")

	t.Run("registers user successfully", func(t *testing.T) {
		body := map[string]string{
			"username": "registertest",
			"email":    "user@registertest.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Register(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp models.RegisterResponse
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		userID := getUserIDByEmail(db, "user@registertest.com")
		if userID == "" {
			t.Error("Expected user to be created in database")
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})

	t.Run("rejects missing fields", func(t *testing.T) {
		body := map[string]string{
			"username": "incomplete",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Register(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("rejects short password", func(t *testing.T) {
		body := map[string]string{
			"username": "shortpass",
			"email":    "short@registertest.com",
			"password": "short",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Register(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("rejects too long password", func(t *testing.T) {
		body := map[string]string{
			"username": "longpass",
			"email":    "long@registertest.com",
			"password": strings.Repeat("a", 129),
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Register(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("returns 201 for duplicate username (anti-enumeration)", func(t *testing.T) {
		// First registration
		body1 := map[string]string{
			"username": "dupetest",
			"email":    "dupe1@registertest.com",
			"password": "securepassword123",
		}
		bodyBytes1, _ := json.Marshal(body1)

		req1 := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes1))
		req1.Header.Set("Content-Type", "application/json")
		rec1 := httptest.NewRecorder()
		handler.Register(rec1, req1)

		// Second registration with same username — returns 201 to prevent enumeration
		body2 := map[string]string{
			"username": "dupetest",
			"email":    "dupe2@registertest.com",
			"password": "securepassword123",
		}
		bodyBytes2, _ := json.Marshal(body2)

		req2 := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes2))
		req2.Header.Set("Content-Type", "application/json")
		rec2 := httptest.NewRecorder()
		handler.Register(rec2, req2)

		if rec2.Code != http.StatusCreated {
			t.Errorf("Expected status 201 (anti-enumeration), got %d", rec2.Code)
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE username = 'dupetest'")
	})

	t.Run("rejects invalid JSON", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader([]byte("invalid json")))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Register(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})
}

// failingEmailService is an EmailServiceInterface that always fails to send,
// used to exercise the "verification email could not be sent" registration path.
type failingEmailService struct{}

func (failingEmailService) SendVerificationEmail(ctx context.Context, toEmail, token string) error {
	return fmt.Errorf("simulated sendgrid failure")
}

func (failingEmailService) Send(ctx context.Context, msg *services.EmailMessage) error {
	return fmt.Errorf("simulated sendgrid failure")
}

func (failingEmailService) IsEnabled() bool { return true }

func (failingEmailService) Backend() string { return "failing-mock" }

// successfulEmailService is an EmailServiceInterface that always succeeds to send
type successfulEmailService struct{}

func (successfulEmailService) SendVerificationEmail(ctx context.Context, toEmail, token string) error {
	return nil
}

func (successfulEmailService) Send(ctx context.Context, msg *services.EmailMessage) error {
	return nil
}

func (successfulEmailService) IsEnabled() bool { return true }

func (successfulEmailService) Backend() string { return "successful-mock" }

func TestAuthHandler_Register_EmailSendFailure(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, jwtAuth, failingEmailService{}, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", nil,
	)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@sendfailtest.com'")

	body := map[string]string{
		"username": "sendfailtest",
		"email":    "user@sendfailtest.com",
		"password": "securepassword123",
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.Register(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// Assert against the raw JSON, not just the decoded struct: a missing
	// "email_verification_sent" key and an explicit `false` both decode to
	// the same Go zero value, so only the raw wire format catches a
	// regression to `omitempty` on that field (which the frontend depends
	// on seeing explicitly to route to the pending-verification page).
	var raw map[string]interface{}
	rawBody := rec.Body.Bytes()
	if err := json.Unmarshal(rawBody, &raw); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}
	sent, present := raw["email_verification_sent"]
	if !present {
		t.Fatalf("expected \"email_verification_sent\" key to be present in JSON, got: %s", rawBody)
	}
	if sent != false {
		t.Errorf("expected email_verification_sent=false, got %v", sent)
	}

	var resp models.RegisterResponse
	_ = json.Unmarshal(rawBody, &resp)

	if resp.EmailVerificationSent {
		t.Error("expected EmailVerificationSent to be false")
	}
	if resp.Message != registrationEmailFailedMessage {
		t.Errorf("expected distinct not-sent message %q, got %q", registrationEmailFailedMessage, resp.Message)
	}
	if resp.Message == registrationSuccessMessage {
		t.Error("not-sent message must be distinct from the success message")
	}

	userID := getUserIDByEmail(db, "user@sendfailtest.com")
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_Login(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	// Create a test user first
	registerBody := map[string]string{
		"username": "logintest",
		"email":    "login@logintest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	t.Run("logs in with valid credentials", func(t *testing.T) {
		body := map[string]string{
			"email":    "login@logintest.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp models.LoginResponse
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp.Token == "" {
			t.Error("Expected token in response")
		}
		if resp.User == nil {
			t.Error("Expected user in response")
		}
		if resp.User.Username != "logintest" {
			t.Errorf("Expected username 'logintest', got '%s'", resp.User.Username)
		}

		// Check cookie
		cookies := rec.Result().Cookies()
		found := false
		for _, c := range cookies {
			if c.Name == "token" {
				found = true
				if !c.HttpOnly {
					t.Error("Expected HttpOnly cookie")
				}
			}
		}
		if !found {
			t.Error("Expected token cookie to be set")
		}
	})

	t.Run("rejects invalid password", func(t *testing.T) {
		body := map[string]string{
			"email":    "login@logintest.com",
			"password": "wrongpassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("rejects non-existent user", func(t *testing.T) {
		body := map[string]string{
			"email":    "nonexistent@logintest.com",
			"password": "anypassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("rejects missing fields", func(t *testing.T) {
		body := map[string]string{
			"email": "login@logintest.com",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("logs in with username instead of email", func(t *testing.T) {
		body := map[string]string{
			"email":    "logintest", // Using username in the email field
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp models.LoginResponse
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp.Token == "" {
			t.Error("Expected token in response")
		}
		if resp.User == nil {
			t.Error("Expected user in response")
		}
		if resp.User.Username != "logintest" {
			t.Errorf("Expected username 'logintest', got '%s'", resp.User.Username)
		}
	})

	t.Run("rejects invalid password with username login", func(t *testing.T) {
		body := map[string]string{
			"email":    "logintest", // Using username
			"password": "wrongpassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("rejects non-existent username", func(t *testing.T) {
		body := map[string]string{
			"email":    "nonexistentuser",
			"password": "anypassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	// Cleanup
	userID := getUserIDByEmail(db, "login@logintest.com")
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_Login_MFAFlow(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	// Clean up any existing test users
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@mfalogintest.com'")

	// Create a test user - new users have mfa_setup_required = true by default
	registerBody := map[string]string{
		"username": "mfalogintest",
		"email":    "user@mfalogintest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	t.Run("returns mfa_action=setup for user needing MFA setup", func(t *testing.T) {
		body := map[string]string{
			"email":    "user@mfalogintest.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp["mfa_action"] != "setup" {
			t.Errorf("Expected mfa_action='setup', got '%v'", resp["mfa_action"])
		}

		if resp["token"] == nil || resp["token"] == "" {
			t.Error("Expected MFA setup token in response")
		}
	})

	t.Run("returns mfa_action=verify for user with MFA enabled", func(t *testing.T) {
		// Enable MFA for the user
		registerUserID := getUserIDByEmail(db, "user@mfalogintest.com")
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET mfa_enabled = TRUE, mfa_setup_required = FALSE, mfa_secret = 'encrypted_secret' WHERE id = ?",
			registerUserID)

		body := map[string]string{
			"email":    "user@mfalogintest.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp["mfa_action"] != "verify" {
			t.Errorf("Expected mfa_action='verify', got '%v'", resp["mfa_action"])
		}
	})

	t.Run("correct password login does not reset failed MFA attempts", func(t *testing.T) {
		// Create a new test user with MFA enabled and some failed attempts
		setupBody := map[string]string{
			"username": "mfalogintest_reset",
			"email":    "reset@mfalogintest.com",
			"password": "securepassword123",
		}
		setupBytes, _ := json.Marshal(setupBody)
		setupReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(setupBytes))
		setupReq.Header.Set("Content-Type", "application/json")
		setupRec := httptest.NewRecorder()
		handler.Register(setupRec, setupReq)

		var setupResp models.RegisterResponse
		_ = json.NewDecoder(setupRec.Body).Decode(&setupResp)

		// Enable MFA and set some failed attempts
		setupUserID := getUserIDByEmail(db, "reset@mfalogintest.com")
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET mfa_enabled = TRUE, mfa_setup_required = FALSE, mfa_secret = 'encrypted_secret', failed_mfa_attempts = 3 WHERE id = ?",
			setupUserID)

		// Get initial failed attempts
		initialUser, _ := userRepo.GetByID(context.Background(), setupUserID)
		if initialUser.FailedMFAAttempts != 3 {
			t.Fatalf("Expected initial FailedMFAAttempts=3, got %d", initialUser.FailedMFAAttempts)
		}

		// Login with correct password
		loginBody := map[string]string{
			"email":    "reset@mfalogintest.com",
			"password": "securepassword123",
		}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		if loginRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", loginRec.Code, loginRec.Body.String())
		}

		// Verify failed attempts were NOT reset
		afterLoginUser, _ := userRepo.GetByID(context.Background(), setupUserID)
		if afterLoginUser.FailedMFAAttempts != 3 {
			t.Errorf("Expected FailedMFAAttempts=3 after login, got %d (should not be reset)", afterLoginUser.FailedMFAAttempts)
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", setupUserID)
	})

	// Cleanup
	registerUserID := getUserIDByEmail(db, "user@mfalogintest.com")
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", registerUserID)
}

func TestAuthHandler_Logout(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	auditRepo := database.NewAuditRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		db, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
		false, false, auditRepo, nil, nil, "http://localhost:3000", nil,
	)

	t.Run("anonymous logout returns 200", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
		rec := httptest.NewRecorder()

		handler.Logout(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d", rec.Code)
		}

		// Check cookie is cleared
		cookies := rec.Result().Cookies()
		for _, c := range cookies {
			if c.Name == "token" {
				if c.MaxAge >= 0 {
					t.Error("Expected MaxAge to be negative (cookie deletion)")
				}
			}
		}
	})

	t.Run("authenticated logout invalidates token", func(t *testing.T) {
		// Create and login a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@logouttest.com'")
		registerBody := map[string]string{
			"username": "logouttest",
			"email":    "user@logouttest.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@logouttest.com")

		// Disable MFA requirement for this user
		_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

		// Login to get token
		loginBody := map[string]string{
			"email":    "user@logouttest.com",
			"password": "securepassword123",
		}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Check token_invalidated_at is NULL before logout
		var tokenInvalidatedBefore *time.Time
		_ = db.QueryRowContext(context.Background(), "SELECT token_invalidated_at FROM users WHERE id = ?", userID).Scan(&tokenInvalidatedBefore)
		if tokenInvalidatedBefore != nil {
			t.Error("Expected token_invalidated_at to be NULL before logout")
		}

		// Logout with authenticated token
		logoutReq := httptest.NewRequest("POST", "/api/v1/auth/logout", nil)
		logoutReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		logoutRec := httptest.NewRecorder()

		// Wrap with auth middleware
		jwtAuth.OptionalAuthenticate(http.HandlerFunc(handler.Logout)).ServeHTTP(logoutRec, logoutReq)

		if logoutRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d", logoutRec.Code)
		}

		// Check token_invalidated_at is set
		var tokenInvalidatedAfter *time.Time
		_ = db.QueryRowContext(context.Background(), "SELECT token_invalidated_at FROM users WHERE id = ?", userID).Scan(&tokenInvalidatedAfter)
		if tokenInvalidatedAfter == nil {
			t.Error("Expected token_invalidated_at to be set after logout")
		}

		// Check audit log entry was written
		var auditCount int
		_ = db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE user_id = ? AND action = ?", userID, models.AuditActionUserLogout).Scan(&auditCount)
		if auditCount == 0 {
			t.Error("Expected audit log entry for user logout")
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})
}

func TestAuthHandler_GetCurrentUser(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	// Create and login a test user
	registerBody := map[string]string{
		"username": "currenttest",
		"email":    "current@currenttest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	userID := getUserIDByEmail(db, "current@currenttest.com")

	// Disable MFA requirement for this user so login returns a full token
	_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

	// Login to get token
	loginBody := map[string]string{
		"email":    "current@currenttest.com",
		"password": "securepassword123",
	}
	loginBytes, _ := json.Marshal(loginBody)
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.Login(loginRec, loginReq)

	var loginResp models.LoginResponse
	_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

	t.Run("returns current user with valid token", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/users/me", nil)
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)

		// Wrap with auth middleware
		rec := httptest.NewRecorder()
		jwtAuth.Authenticate(http.HandlerFunc(handler.GetCurrentUser)).ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Response is wrapped in {"user": {...}}
		var resp struct {
			User models.UserWithRegions `json:"user"`
		}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp.User.Username != "currenttest" {
			t.Errorf("Expected username 'currenttest', got '%s'", resp.User.Username)
		}
	})

	t.Run("rejects request without token", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/users/me", nil)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.GetCurrentUser)).ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	// Cleanup
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_ChangePassword(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	// Create a test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@changepasstest.com'")
	registerBody := map[string]string{
		"username": "changepasstest",
		"email":    "user@changepasstest.com",
		"password": "oldpassword12345",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	userID := getUserIDByEmail(db, "user@changepasstest.com")

	// Disable MFA so login returns full token
	_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

	// Login
	loginBody := map[string]string{"email": "user@changepasstest.com", "password": "oldpassword12345"}
	loginBytes, _ := json.Marshal(loginBody)
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.Login(loginRec, loginReq)

	var loginResp models.LoginResponse
	_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

	t.Run("changes password successfully", func(t *testing.T) {
		body := map[string]string{
			"current_password": "oldpassword12345",
			"new_password":     "newpassword12345",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify new password works
		loginBody2 := map[string]string{"email": "user@changepasstest.com", "password": "newpassword12345"}
		loginBytes2, _ := json.Marshal(loginBody2)
		loginReq2 := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes2))
		loginReq2.Header.Set("Content-Type", "application/json")
		loginRec2 := httptest.NewRecorder()
		handler.Login(loginRec2, loginReq2)

		if loginRec2.Code != http.StatusOK {
			t.Errorf("Expected login with new password to succeed, got %d", loginRec2.Code)
		}
	})

	t.Run("rejects wrong current password", func(t *testing.T) {
		body := map[string]string{
			"current_password": "wrongpassword12345",
			"new_password":     "anotherpassword12",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("rejects too short new password", func(t *testing.T) {
		body := map[string]string{
			"current_password": "newpassword12345",
			"new_password":     "short",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("rejects too long new password", func(t *testing.T) {
		body := map[string]string{
			"current_password": "newpassword12345",
			"new_password":     strings.Repeat("a", 129),
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("rejects unauthenticated request", func(t *testing.T) {
		body := map[string]string{
			"current_password": "newpassword12345",
			"new_password":     "anotherpassword12",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	// Cleanup
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_ForgotPassword(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, testJWTAuth(), nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	// Create a test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@forgottest.com'")
	registerBody := map[string]string{
		"username": "forgottest",
		"email":    "user@forgottest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var forgotRegisterResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&forgotRegisterResp)

	t.Run("returns success for valid email", func(t *testing.T) {
		body := map[string]string{"email": "user@forgottest.com"}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/forgot-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ForgotPassword(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("returns success for nonexistent email (no enumeration)", func(t *testing.T) {
		body := map[string]string{"email": "nonexistent@forgottest.com"}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/forgot-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ForgotPassword(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200 (same as valid email), got %d", rec.Code)
		}
	})

	// Cleanup
	userID := getUserIDByEmail(db, "user@forgottest.com")
	_, _ = db.ExecContext(context.Background(), "DELETE FROM password_reset_tokens WHERE user_id = ?", userID)
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_ResetPassword(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	// Create a test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@resetpasstest.com'")
	registerBody := map[string]string{
		"username": "resetpasstest",
		"email":    "user@resetpasstest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var resetRegisterResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&resetRegisterResp)

	userID := getUserIDByEmail(db, "user@resetpasstest.com")

	// Disable MFA
	_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

	t.Run("resets password with valid token", func(t *testing.T) {
		rawToken := "valid_reset_token_for_test_abc123"
		tokenHash := fmt.Sprintf("%x", sha256Of(rawToken))
		_, err := passwordResetRepo.Create(context.Background(), userID, tokenHash, timeInFuture(1))
		if err != nil {
			t.Fatalf("Failed to create token: %v", err)
		}

		body := map[string]string{
			"token":    rawToken,
			"password": "brandnewpassword",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify new password works
		loginBody := map[string]string{"email": "user@resetpasstest.com", "password": "brandnewpassword"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		if loginRec.Code != http.StatusOK {
			t.Errorf("Expected login with new password to succeed, got %d", loginRec.Code)
		}
	})

	t.Run("rejects invalid token", func(t *testing.T) {
		body := map[string]string{
			"token":    "nonexistent_token",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("rejects expired token", func(t *testing.T) {
		rawToken := "expired_reset_token_for_test"
		tokenHash := fmt.Sprintf("%x", sha256Of(rawToken))
		_, err := passwordResetRepo.Create(context.Background(), userID, tokenHash, timeInPast(1))
		if err != nil {
			t.Fatalf("Failed to create token: %v", err)
		}

		body := map[string]string{
			"token":    rawToken,
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects too short password", func(t *testing.T) {
		rawToken := "short_password_reset_token"
		tokenHash := fmt.Sprintf("%x", sha256Of(rawToken))
		_, err := passwordResetRepo.Create(context.Background(), userID, tokenHash, timeInFuture(1))
		if err != nil {
			t.Fatalf("Failed to create token: %v", err)
		}

		body := map[string]string{
			"token":    rawToken,
			"password": "short",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("rejects too long password", func(t *testing.T) {
		body := map[string]string{
			"token":    "long_password_reset_token",
			"password": strings.Repeat("a", 129),
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("returns 500 when user deleted before reset (tx rollback)", func(t *testing.T) {
		// Create a handler with db set, so the transactional path is taken
		txHandler := NewAuthHandlerWithEmailService(
			db, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
			false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
		)

		// Create a throwaway user and a valid token for them
		regBody := map[string]string{
			"username": "resetghost",
			"email":    "ghost@resetpasstest.com",
			"password": "securepassword123",
		}
		regBytes, _ := json.Marshal(regBody)
		regReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(regBytes))
		regReq.Header.Set("Content-Type", "application/json")
		regRec := httptest.NewRecorder()
		txHandler.Register(regRec, regReq)

		var ghostResp models.RegisterResponse
		_ = json.NewDecoder(regRec.Body).Decode(&ghostResp)

		ghostUserID := getUserIDByEmail(db, "ghost@resetpasstest.com")

		rawToken := "ghost_user_reset_token_test"
		tokenHash := fmt.Sprintf("%x", sha256Of(rawToken))
		_, err := passwordResetRepo.Create(context.Background(), ghostUserID, tokenHash, timeInFuture(1))
		if err != nil {
			t.Fatalf("Failed to create token: %v", err)
		}

		// Delete the user — CASCADE removes reset tokens too, but the handler
		// does GetByTokenHash (non-tx) BEFORE the transaction. To simulate a
		// race where the user is deleted between token lookup and password update,
		// we disable FK checks, re-insert the orphaned token, then re-enable.
		// Must use a single connection since FOREIGN_KEY_CHECKS is session-scoped.
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", ghostUserID)
		conn, connErr := db.Conn(context.Background())
		if connErr != nil {
			t.Fatalf("Failed to get DB connection: %v", connErr)
		}
		_, _ = conn.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS=0")
		_, _ = conn.ExecContext(context.Background(),
			"INSERT INTO password_reset_tokens (id, user_id, token_hash, created_at, expires_at) VALUES (?, ?, ?, NOW(), ?)",
			"ghost-token-id", ghostUserID, tokenHash, timeInFuture(1))
		_, _ = conn.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS=1")
		_ = conn.Close()

		body := map[string]string{
			"token":    rawToken,
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		txHandler.ResetPassword(rec, req)

		if rec.Code != http.StatusInternalServerError {
			t.Errorf("Expected 500 for deleted user tx rollback, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify the token was NOT consumed (tx rolled back)
		_, lookupErr := passwordResetRepo.GetByTokenHash(context.Background(), tokenHash)
		if lookupErr != nil {
			t.Errorf("Expected token to still be valid after rollback, got error: %v", lookupErr)
		}

		// Cleanup orphaned token (single connection for FK checks)
		cleanConn, _ := db.Conn(context.Background())
		if cleanConn != nil {
			_, _ = cleanConn.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS=0")
			_, _ = cleanConn.ExecContext(context.Background(), "DELETE FROM password_reset_tokens WHERE user_id = ?", ghostUserID)
			_, _ = cleanConn.ExecContext(context.Background(), "SET FOREIGN_KEY_CHECKS=1")
			_ = cleanConn.Close()
		}
	})

	t.Run("race condition: concurrent requests with same token produce one 200 and one 400", func(t *testing.T) {
		rawToken := "race_condition_reset_token"
		tokenHash := fmt.Sprintf("%x", sha256Of(rawToken))
		_, err := passwordResetRepo.Create(context.Background(), userID, tokenHash, timeInFuture(1))
		if err != nil {
			t.Fatalf("Failed to create token: %v", err)
		}

		// Handler must have db set for transactional path
		txHandler := NewAuthHandlerWithEmailService(
			db, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
			false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
		)

		// Track results from both goroutines
		type result struct {
			statusCode int
		}
		results := make(chan result, 2)

		// Launch two concurrent requests with the same token
		for i := 0; i < 2; i++ {
			go func() {
				body := map[string]string{
					"token":    rawToken,
					"password": "newpasswordafter" + fmt.Sprintf("%d", time.Now().UnixNano()%10000),
				}
				bodyBytes, _ := json.Marshal(body)
				req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				txHandler.ResetPassword(rec, req)
				results <- result{statusCode: rec.Code}
			}()
		}

		// Collect results
		status1 := <-results
		status2 := <-results

		// One should succeed (200), one should fail with 400
		codes := []int{status1.statusCode, status2.statusCode}
		successCount := 0
		badRequestCount := 0
		for _, code := range codes {
			switch code {
			case http.StatusOK:
				successCount++
			case http.StatusBadRequest:
				badRequestCount++
			}
		}

		if successCount != 1 {
			t.Errorf("Expected exactly 1 success (200), got %d. Status codes: %v", successCount, codes)
		}
		if badRequestCount != 1 {
			t.Errorf("Expected exactly 1 bad request (400), got %d. Status codes: %v", badRequestCount, codes)
		}
	})

	// Cleanup
	_, _ = db.ExecContext(context.Background(), "DELETE FROM password_reset_tokens WHERE user_id = ?", userID)
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_ValidateResetToken(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, testJWTAuth(), nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	// Create a test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@validatetokentest.com'")
	registerBody := map[string]string{
		"username": "validatetokentest",
		"email":    "user@validatetokentest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var validateRegisterResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&validateRegisterResp)

	userID := getUserIDByEmail(db, "user@validatetokentest.com")

	t.Run("validates valid token", func(t *testing.T) {
		rawToken := "valid_validate_token_test"
		tokenHash := fmt.Sprintf("%x", sha256Of(rawToken))
		_, err := passwordResetRepo.Create(context.Background(), userID, tokenHash, timeInFuture(1))
		if err != nil {
			t.Fatalf("Failed to create token: %v", err)
		}

		req := httptest.NewRequest("GET", "/api/v1/auth/validate-reset-token?token="+rawToken, nil)
		rec := httptest.NewRecorder()

		handler.ValidateResetToken(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects invalid token", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/auth/validate-reset-token?token=nonexistent_token", nil)
		rec := httptest.NewRecorder()

		handler.ValidateResetToken(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	// Cleanup
	_, _ = db.ExecContext(context.Background(), "DELETE FROM password_reset_tokens WHERE user_id = ?", userID)
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
}

func TestAuthHandler_DeleteAccount(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	auditRepo := database.NewAuditRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		db, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
		false, false, auditRepo, nil, nil, "http://localhost:3000", nil,
	)

	t.Run("hard deletes non-blocked user", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletehardtest.com'")
		registerBody := map[string]string{
			"username": "deletehardtest",
			"email":    "user@deletehardtest.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletehardtest.com")

		// Disable MFA so login returns full token
		_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

		// Login
		loginBody := map[string]string{"email": "user@deletehardtest.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Delete account
		deleteBody := map[string]string{"password": "securepassword123"}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", deleteRec.Code, deleteRec.Body.String())
		}

		// Verify user is gone (hard delete)
		_, err := userRepo.GetByID(context.Background(), userID)
		if err == nil {
			t.Error("Expected user to be deleted")
		}

		// Verify cookie is cleared
		cookies := deleteRec.Result().Cookies()
		for _, c := range cookies {
			if c.Name == "token" && c.MaxAge >= 0 {
				t.Error("Expected token cookie to be cleared")
			}
		}
	})

	t.Run("soft deletes blocked user", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletesofttest.com'")
		registerBody := map[string]string{
			"username": "deletesofttest",
			"email":    "user@deletesofttest.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletesofttest.com")

		// Disable MFA and login BEFORE blocking (blocked users can't login)
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
			userID)

		// Login first to get a token
		loginBody := map[string]string{"email": "user@deletesofttest.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// NOW block the user (after obtaining the token)
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET is_blocked = TRUE, blocked_at = NOW(), block_reason = 'test' WHERE id = ?",
			userID)

		// Delete account using pre-obtained token
		// (no status cache in handler unit tests, so middleware won't block the token)
		deleteBody := map[string]string{"password": "securepassword123"}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", deleteRec.Code, deleteRec.Body.String())
		}

		// Verify user row still exists (soft delete) but PII is scrubbed
		user, err := userRepo.GetByID(context.Background(), userID)
		if err != nil {
			t.Fatalf("Expected soft-deleted user row to still exist: %v", err)
		}
		if user.DeletedAt == nil {
			t.Error("Expected deleted_at to be set")
		}
		if user.Email == "user@deletesofttest.com" {
			t.Error("Expected email to be scrubbed")
		}
		if user.Username == "deletesofttest" {
			t.Error("Expected username to be scrubbed")
		}
		if user.PasswordHash != "" {
			t.Error("Expected password_hash to be empty")
		}
		if user.MFASecret != nil {
			t.Error("Expected mfa_secret to be NULL")
		}
		// Block data should be preserved
		if !user.IsBlocked {
			t.Error("Expected is_blocked to still be true")
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})

	t.Run("hard deletes user with legacy blocked_users row", func(t *testing.T) {
		// Create a test user (not directly blocked via is_blocked, but in blocked_users)
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deleteblacklist.com'")
		registerBody := map[string]string{
			"username": "deleteblacklist",
			"email":    "user@deleteblacklist.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deleteblacklist.com")

		// Disable MFA (is_blocked stays FALSE)
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
			userID)

		// Create a region and blocked_users entry
		regionID := "test-region-blacklist-" + userID[:8]
		_, _ = db.ExecContext(context.Background(),
			"INSERT INTO geographic_regions (id, name, region_type) VALUES (?, 'Test Region Blacklist', 'city') ON DUPLICATE KEY UPDATE name=name",
			regionID)
		_, _ = db.ExecContext(context.Background(),
			"INSERT INTO blocked_users (id, user_id, region_id) VALUES (?, ?, ?)",
			"bl-"+userID[:8], userID, regionID)
		t.Cleanup(func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM blocked_users WHERE user_id = ?", userID)
			_, _ = db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE id = ?", regionID)
			_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
		})

		// Login
		loginBody := map[string]string{"email": "user@deleteblacklist.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Delete account
		deleteBody := map[string]string{"password": "securepassword123"}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", deleteRec.Code, deleteRec.Body.String())
		}

		// Legacy block rows no longer trigger soft delete: user row is gone
		if _, err := userRepo.GetByID(context.Background(), userID); err == nil {
			t.Error("Expected user row to be hard-deleted")
		}
		var blockCount int
		_ = db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM blocked_users WHERE user_id = ?", userID).Scan(&blockCount)
		if blockCount != 0 {
			t.Errorf("Expected blocked_users rows to cascade away, got %d", blockCount)
		}
	})

	t.Run("hard deletes group-banned user and allows re-registration", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletegroupban.com'")
		registerBody := map[string]string{
			"username": "deletegroupban",
			"email":    "user@deletegroupban.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletegroupban.com")

		// Disable MFA
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
			userID)

		// Create a group and group_blocked_users entry
		groupID := "test-group-ban-" + userID[:8]
		if _, err := db.ExecContext(context.Background(),
			"INSERT INTO `groups` (id, name) VALUES (?, ?) ON DUPLICATE KEY UPDATE name=name",
			groupID, "Test Group Ban"); err != nil {
			t.Fatalf("Failed to create group: %v", err)
		}
		blockID := "gb-" + userID[:8]
		if _, err := db.ExecContext(context.Background(),
			"INSERT INTO group_blocked_users (id, group_id, user_id, reason) VALUES (?, ?, ?, 'harassment')",
			blockID, groupID, userID); err != nil {
			t.Fatalf("Failed to create group_blocked_users entry: %v", err)
		}
		t.Cleanup(func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM group_blocked_users WHERE id = ?", blockID)
			_, _ = db.ExecContext(context.Background(), "DELETE FROM `groups` WHERE id = ?", groupID)
			_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
		})

		// Login
		loginBody := map[string]string{"email": "user@deletegroupban.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Delete account
		deleteBody := map[string]string{"password": "securepassword123"}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", deleteRec.Code, deleteRec.Body.String())
		}

		// Group bans do not cause soft delete: user row is gone
		if _, err := userRepo.GetByID(context.Background(), userID); err == nil {
			t.Error("Expected user row to be hard-deleted")
		}

		// The ban survives as an orphan keyed by the email fingerprint, reason cleared
		var orphanCount int
		var fp sql.NullString
		var reason sql.NullString
		var orphanedAt sql.NullTime
		err := db.QueryRowContext(context.Background(),
			"SELECT COUNT(*), MAX(email_fingerprint), MAX(reason), MAX(orphaned_at) FROM group_blocked_users WHERE id = ? AND user_id IS NULL", blockID).Scan(&orphanCount, &fp, &reason, &orphanedAt)
		if err != nil {
			t.Fatalf("Failed to check group_blocked_users row: %v", err)
		}
		if orphanCount != 1 || !fp.Valid || !strings.HasPrefix(fp.String, "hmac:") || reason.Valid || !orphanedAt.Valid {
			t.Errorf("Expected orphaned ban with fingerprint, NULL reason, orphaned_at; got count=%d fp=%v reason=%v orphaned_at=%v", orphanCount, fp, reason, orphanedAt)
		}

		// Re-registering with the same email creates a new account
		reregisterBody := map[string]string{
			"username": "newusername",
			"email":    "user@deletegroupban.com",
			"password": "newpassword123",
		}
		reregisterBytes, _ := json.Marshal(reregisterBody)
		reregisterReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(reregisterBytes))
		reregisterReq.Header.Set("Content-Type", "application/json")
		reregisterRec := httptest.NewRecorder()
		handler.Register(reregisterRec, reregisterReq)

		if reregisterRec.Code != http.StatusCreated {
			t.Errorf("Expected status 201 for re-registration, got %d: %s", reregisterRec.Code, reregisterRec.Body.String())
		}
		var newUserCount int
		err = db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM users WHERE username = ?", "newusername").Scan(&newUserCount)
		if err != nil {
			t.Fatalf("Failed to check for new user: %v", err)
		}
		if newUserCount != 1 {
			t.Errorf("Expected 1 user with username 'newusername', got %d", newUserCount)
		}
		// The orphaned ban re-attached to the new account
		var reattached int
		err = db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM group_blocked_users gb JOIN users u ON u.id = gb.user_id WHERE gb.id = ? AND u.username = 'newusername' AND gb.email_fingerprint IS NULL AND gb.orphaned_at IS NULL", blockID).Scan(&reattached)
		if err != nil || reattached != 1 {
			t.Errorf("Expected orphaned ban to re-attach to new account, got %d (err %v)", reattached, err)
		}
		t.Cleanup(func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE username = 'newusername'")
		})
	})

	t.Run("rejects wrong password", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletewrongpass.com'")
		registerBody := map[string]string{
			"username": "deletewrongpass",
			"email":    "user@deletewrongpass.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletewrongpass.com")

		_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

		// Login
		loginBody := map[string]string{"email": "user@deletewrongpass.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Try delete with wrong password
		deleteBody := map[string]string{"password": "wrongpassword123"}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", deleteRec.Code)
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})

	t.Run("rejects missing password", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletenopass.com'")
		registerBody := map[string]string{
			"username": "deletenopass",
			"email":    "user@deletenopass.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletenopass.com")

		_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

		// Login
		loginBody := map[string]string{"email": "user@deletenopass.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Try delete with empty body
		deleteBody := map[string]string{"password": ""}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", deleteRec.Code)
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})

	t.Run("rejects superuser self-deletion", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletesuperuser.com'")
		registerBody := map[string]string{
			"username": "deletesuperuser",
			"email":    "user@deletesuperuser.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletesuperuser.com")

		// Make superuser
		_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE, is_superuser = TRUE WHERE id = ?", userID)

		// Login
		loginBody := map[string]string{"email": "user@deletesuperuser.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Try delete
		deleteBody := map[string]string{"password": "securepassword123"}
		deleteBytes, _ := json.Marshal(deleteBody)
		deleteReq := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(deleteBytes))
		deleteReq.Header.Set("Content-Type", "application/json")
		deleteReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		deleteRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(deleteRec, deleteReq)

		if deleteRec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", deleteRec.Code, deleteRec.Body.String())
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})

	t.Run("soft-deleted user cannot login", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deletedlogin.com'")
		registerBody := map[string]string{
			"username": "deletedlogin",
			"email":    "user@deletedlogin.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@deletedlogin.com")

		// Soft-delete the user directly
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET deleted_at = NOW(), mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
			userID)

		// Try to login
		loginBody := map[string]string{"email": "user@deletedlogin.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		if loginRec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d: %s", loginRec.Code, loginRec.Body.String())
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})

	t.Run("preflight returns sole-admin warnings", func(t *testing.T) {
		// Create a test user
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@preflighttest.com'")
		registerBody := map[string]string{
			"username": "preflighttest",
			"email":    "user@preflighttest.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var registerResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

		userID := getUserIDByEmail(db, "user@preflighttest.com")

		_, _ = db.ExecContext(context.Background(), "UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?", userID)

		// Login
		loginBody := map[string]string{"email": "user@preflighttest.com", "password": "securepassword123"}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		var loginResp models.LoginResponse
		_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

		// Call preflight endpoint
		preflightReq := httptest.NewRequest("GET", "/api/v1/users/me/deletion-preflight", nil)
		preflightReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
		preflightRec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.DeletionPreflight)).ServeHTTP(preflightRec, preflightReq)

		if preflightRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", preflightRec.Code, preflightRec.Body.String())
		}

		var preflightResp map[string]interface{}
		_ = json.NewDecoder(preflightRec.Body).Decode(&preflightResp)

		// User has no regions, so warnings should be empty
		warnings, ok := preflightResp["warnings"].([]interface{})
		if !ok {
			t.Fatal("Expected warnings array in response")
		}
		if len(warnings) != 0 {
			t.Errorf("Expected 0 warnings for user with no regions, got %d", len(warnings))
		}

		// Cleanup
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", userID)
	})
}

// Helper functions for tests
func sha256Of(s string) [32]byte {
	return sha256.Sum256([]byte(s))
}

func timeInFuture(hours int) time.Time {
	return time.Now().UTC().Add(time.Duration(hours) * time.Hour)
}

func timeInPast(hours int) time.Time {
	return time.Now().UTC().Add(-time.Duration(hours) * time.Hour)
}

// =============================================================================
// Blocked User Login Guard Tests
// =============================================================================

func TestAuthHandler_Login_BlockedUser(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	// Create a test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@blockedlogintest.com'")
	registerBody := map[string]string{
		"username": "blockedlogintest",
		"email":    "user@blockedlogintest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	blockedLoginTestUser := getUserByEmail(t, db, "user@blockedlogintest.com")

	// Block the user
	_, _ = db.ExecContext(context.Background(),
		"UPDATE users SET is_blocked = TRUE, blocked_at = NOW(), block_reason = 'test block' WHERE id = ?",
		blockedLoginTestUser.ID)

	t.Run("blocked user cannot login", func(t *testing.T) {
		body := map[string]string{
			"email":    "user@blockedlogintest.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "account_blocked" {
			t.Errorf("Expected error 'account_blocked', got %v", resp["error"])
		}
	})

	t.Run("unblocked user can login again", func(t *testing.T) {
		// Unblock the user
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET is_blocked = FALSE, blocked_at = NULL, block_reason = NULL, mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
			blockedLoginTestUser.ID)

		body := map[string]string{
			"email":    "user@blockedlogintest.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Login(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// Cleanup blocked login test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", blockedLoginTestUser.ID)
}

// =============================================================================
// VerifyEmail Tests
// =============================================================================

func TestAuthHandler_VerifyEmail(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	jwtSecret := "test_secret_key_at_least_32_characters_long"
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, jwtAuth, nil, jwtSecret,
		false, false, nil, nil, nil, "http://localhost:3000", nil,
	)

	// Create a test user with email_verified = false
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verifyemailtest.com'")
	registerBody := map[string]string{
		"username": "verifyemailtest",
		"email":    "user@verifyemailtest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var verifyEmailResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&verifyEmailResp)

	verifyEmailTestUser := getUserByEmail(t, db, "user@verifyemailtest.com")

	// Ensure email is NOT verified
	_, _ = db.ExecContext(context.Background(), "UPDATE users SET email_verified = FALSE WHERE id = ?", verifyEmailTestUser.ID)

	t.Run("missing token returns 400", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/auth/verify-email", nil)
		rec := httptest.NewRecorder()

		handler.VerifyEmail(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("invalid token returns 400", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/auth/verify-email?token=bogus_token_value", nil)
		rec := httptest.NewRecorder()

		handler.VerifyEmail(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("valid token verifies email", func(t *testing.T) {
		verificationToken, err := handler.generateEmailVerificationToken(verifyEmailTestUser.ID, "user@verifyemailtest.com")
		if err != nil {
			t.Fatalf("Failed to generate verification token: %v", err)
		}

		req := httptest.NewRequest("GET", "/api/v1/auth/verify-email?token="+verificationToken, nil)
		rec := httptest.NewRecorder()

		handler.VerifyEmail(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp["message"] != "Email verified successfully" {
			t.Errorf("Expected 'Email verified successfully', got %v", resp["message"])
		}

		// Verify user's email_verified flag is now true
		user, err := userRepo.GetByID(context.Background(), verifyEmailTestUser.ID)
		if err != nil {
			t.Fatalf("Failed to get user: %v", err)
		}
		if !user.EmailVerified {
			t.Error("Expected email_verified to be true after verification")
		}
	})

	t.Run("already verified email returns success", func(t *testing.T) {
		verificationToken, err := handler.generateEmailVerificationToken(verifyEmailTestUser.ID, "user@verifyemailtest.com")
		if err != nil {
			t.Fatalf("Failed to generate verification token: %v", err)
		}

		req := httptest.NewRequest("GET", "/api/v1/auth/verify-email?token="+verificationToken, nil)
		rec := httptest.NewRecorder()

		handler.VerifyEmail(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if resp["message"] != "Email already verified" {
			t.Errorf("Expected 'Email already verified', got %v", resp["message"])
		}
	})

	t.Run("token for nonexistent user returns 400", func(t *testing.T) {
		verificationToken, err := handler.generateEmailVerificationToken("nonexistent-user-id-12345", "fake@verifyemailtest.com")
		if err != nil {
			t.Fatalf("Failed to generate verification token: %v", err)
		}

		req := httptest.NewRequest("GET", "/api/v1/auth/verify-email?token="+verificationToken, nil)
		rec := httptest.NewRecorder()

		handler.VerifyEmail(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	// Cleanup verify email test user
	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", verifyEmailTestUser.ID)
}

// =============================================================================
// ResendVerificationEmail Tests
// =============================================================================

func TestAuthHandler_ResendVerificationEmail(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	jwtSecret := "test_secret_key_at_least_32_characters_long"

	t.Run("unauthenticated request returns 401", func(t *testing.T) {
		handler := NewAuthHandlerWithEmailService(
			nil, userRepo, jwtAuth, nil, jwtSecret,
			false, false, nil, nil, nil, "http://localhost:3000", nil,
		)

		req := httptest.NewRequest("POST", "/api/v1/auth/resend-verification", nil)
		rec := httptest.NewRecorder()

		handler.ResendVerificationEmail(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("already verified returns 400", func(t *testing.T) {
		handler := NewAuthHandlerWithEmailService(
			nil, userRepo, jwtAuth, nil, jwtSecret,
			false, false, nil, nil, nil, "http://localhost:3000", nil,
		)

		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@resendverifytest.com'")
		registerBody := map[string]string{
			"username": "resendverifytest",
			"email":    "user@resendverifytest.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var resendRegisterResp models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&resendRegisterResp)

		resendTestUser := getUserByEmail(t, db, "user@resendverifytest.com")

		// Mark email as verified
		_, _ = db.ExecContext(context.Background(), "UPDATE users SET email_verified = TRUE WHERE id = ?", resendTestUser.ID)

		req := httptest.NewRequest("POST", "/api/v1/auth/resend-verification", nil)
		claims := &middleware.Claims{
			UserID: resendTestUser.ID,
			Email:  "user@resendverifytest.com",
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()

		handler.ResendVerificationEmail(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "already_verified" {
			t.Errorf("Expected error 'already_verified', got %v", resp["error"])
		}

		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", resendTestUser.ID)
	})

	t.Run("no email service returns 503", func(t *testing.T) {
		handler := NewAuthHandlerWithEmailService(
			nil, userRepo, jwtAuth, nil, jwtSecret,
			false, false, nil, nil, nil, "http://localhost:3000", nil,
		)

		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@resendverifytest2.com'")
		registerBody := map[string]string{
			"username": "resendverify2",
			"email":    "user@resendverifytest2.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var resendRegisterResp2 models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&resendRegisterResp2)

		resendTestUser2 := getUserByEmail(t, db, "user@resendverifytest2.com")

		_, _ = db.ExecContext(context.Background(), "UPDATE users SET email_verified = FALSE WHERE id = ?", resendTestUser2.ID)

		req := httptest.NewRequest("POST", "/api/v1/auth/resend-verification", nil)
		claims := &middleware.Claims{
			UserID: resendTestUser2.ID,
			Email:  "user@resendverifytest2.com",
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()

		handler.ResendVerificationEmail(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("Expected status 503, got %d: %s", rec.Code, rec.Body.String())
		}

		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", resendTestUser2.ID)
	})

	t.Run("successful resend with mock email service", func(t *testing.T) {
		mockEmailService := services.NewMockEmailService(&config.EmailConfig{
			Enabled:     true,
			FromAddress: "test@example.com",
			FromName:    "Test",
		})

		handler := NewAuthHandlerWithEmailService(
			nil, userRepo, jwtAuth, mockEmailService, jwtSecret,
			false, false, nil, nil, nil, "http://localhost:3000", nil,
		)

		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@resendverifytest3.com'")
		registerBody := map[string]string{
			"username": "resendverify3",
			"email":    "user@resendverifytest3.com",
			"password": "securepassword123",
		}
		registerBytes, _ := json.Marshal(registerBody)
		registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
		registerReq.Header.Set("Content-Type", "application/json")
		registerRec := httptest.NewRecorder()
		handler.Register(registerRec, registerReq)

		var resendRegisterResp3 models.RegisterResponse
		_ = json.NewDecoder(registerRec.Body).Decode(&resendRegisterResp3)

		resendTestUser3 := getUserByEmail(t, db, "user@resendverifytest3.com")

		_, _ = db.ExecContext(context.Background(), "UPDATE users SET email_verified = FALSE WHERE id = ?", resendTestUser3.ID)

		req := httptest.NewRequest("POST", "/api/v1/auth/resend-verification", nil)
		claims := &middleware.Claims{
			UserID: resendTestUser3.ID,
			Email:  "user@resendverifytest3.com",
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()

		handler.ResendVerificationEmail(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["message"] != "Verification email sent" {
			t.Errorf("Expected 'Verification email sent', got %v", resp["message"])
		}

		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", resendTestUser3.ID)
	})
}

// =============================================================================
// ForgotPassword Missing Fields Tests
// =============================================================================

func TestAuthHandler_ForgotPassword_MissingFields(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, testJWTAuth(), nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	t.Run("missing email returns 400", func(t *testing.T) {
		body := map[string]string{"email": ""}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/forgot-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ForgotPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("invalid JSON returns 400", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/auth/forgot-password", bytes.NewReader([]byte("not json")))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ForgotPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// =============================================================================
// ResetPassword Missing Fields Tests
// =============================================================================

func TestAuthHandler_ResetPassword_MissingFields(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, testJWTAuth(), nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	t.Run("missing token returns 400", func(t *testing.T) {
		body := map[string]string{"token": "", "password": "securepassword123"}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing password returns 400", func(t *testing.T) {
		body := map[string]string{"token": "some_token", "password": ""}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("invalid JSON returns 400", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/auth/reset-password", bytes.NewReader([]byte("not json")))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.ResetPassword(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// =============================================================================
// ValidateResetToken Missing Token Test
// =============================================================================

func TestAuthHandler_ValidateResetToken_MissingToken(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, testJWTAuth(), nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, passwordResetRepo, nil, "http://localhost:3000", nil,
	)

	req := httptest.NewRequest("GET", "/api/v1/auth/validate-reset-token", nil)
	rec := httptest.NewRecorder()

	handler.ValidateResetToken(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// =============================================================================
// DeletionPreflight Unauthenticated Test
// =============================================================================

func TestAuthHandler_DeletionPreflight_Unauthenticated(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	req := httptest.NewRequest("GET", "/api/v1/users/me/deletion-preflight", nil)
	rec := httptest.NewRecorder()

	jwtAuth.Authenticate(http.HandlerFunc(handler.DeletionPreflight)).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", rec.Code)
	}
}

// =============================================================================
// DeleteAccount Unauthenticated Test
// =============================================================================

func TestAuthHandler_DeleteAccount_Unauthenticated(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	body := map[string]string{"password": "securepassword123"}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", rec.Code)
	}
}

// =============================================================================
// Login Invalid JSON Test
// =============================================================================

func TestAuthHandler_Login_InvalidJSON(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	req := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader([]byte("not json")))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()

	handler.Login(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// =============================================================================
// Login Account Lockout Test
// =============================================================================

func TestAuthHandler_Login_AccountLockout(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@lockouttest.com'")
	registerBody := map[string]string{
		"username": "lockouttest",
		"email":    "user@lockouttest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	lockoutTestUser := getUserByEmail(t, db, "user@lockouttest.com")
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", lockoutTestUser.ID)
	}()

	// Disable MFA
	_, _ = db.ExecContext(context.Background(),
		"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
		lockoutTestUser.ID)

	t.Run("locks account after threshold failed attempts", func(t *testing.T) {
		// Simulate failed_login_attempts at threshold by setting it directly
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET failed_login_attempts = ?, locked_until = NULL WHERE id = ?",
			9, lockoutTestUser.ID) // one below threshold

		// This attempt (the 10th) should trigger lockout
		loginBody := map[string]string{
			"email":    "user@lockouttest.com",
			"password": "wrongpassword123",
		}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		if loginRec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401 on threshold attempt, got %d", loginRec.Code)
		}

		// Next attempt should get 429 (account locked)
		loginReq2 := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq2.Header.Set("Content-Type", "application/json")
		loginRec2 := httptest.NewRecorder()
		handler.Login(loginRec2, loginReq2)

		if loginRec2.Code != http.StatusTooManyRequests {
			t.Errorf("Expected status 429 after lockout, got %d: %s", loginRec2.Code, loginRec2.Body.String())
		}

		// Reset for cleanup
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET failed_login_attempts = 0, locked_until = NULL WHERE id = ?",
			lockoutTestUser.ID)
	})

	t.Run("successful login resets lockout counter", func(t *testing.T) {
		// Set some failed attempts (but below threshold)
		_, _ = db.ExecContext(context.Background(),
			"UPDATE users SET failed_login_attempts = 5, locked_until = NULL WHERE id = ?",
			lockoutTestUser.ID)

		loginBody := map[string]string{
			"email":    "user@lockouttest.com",
			"password": "securepassword123",
		}
		loginBytes, _ := json.Marshal(loginBody)
		loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
		loginReq.Header.Set("Content-Type", "application/json")
		loginRec := httptest.NewRecorder()
		handler.Login(loginRec, loginReq)

		if loginRec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", loginRec.Code, loginRec.Body.String())
		}

		// Verify counter was reset
		var failedAttempts int
		err := db.QueryRowContext(context.Background(),
			"SELECT failed_login_attempts FROM users WHERE id = ?", lockoutTestUser.ID).Scan(&failedAttempts)
		if err != nil {
			t.Fatalf("Failed to query failed_login_attempts: %v", err)
		}
		if failedAttempts != 0 {
			t.Errorf("Expected failed_login_attempts to be 0 after successful login, got %d", failedAttempts)
		}
	})
}

// =============================================================================
// Register Email Alias Rejection Test
// =============================================================================

func TestAuthHandler_Register_EmailAlias(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	t.Run("rejects email with plus alias", func(t *testing.T) {
		body := map[string]string{
			"username": "aliasuser",
			"email":    "user+alias@example.com",
			"password": "securepassword123",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()

		handler.Register(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "validation_error" {
			t.Errorf("Expected error 'validation_error', got %v", resp["error"])
		}
	})
}

// =============================================================================
// Register Duplicate Email Test
// =============================================================================

func TestAuthHandler_Register_DuplicateEmail(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@dupeemailtest.com'")

	// First registration
	body1 := map[string]string{
		"username": "dupemail1",
		"email":    "user@dupeemailtest.com",
		"password": "securepassword123",
	}
	bodyBytes1, _ := json.Marshal(body1)
	req1 := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes1))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	handler.Register(rec1, req1)

	if rec1.Code != http.StatusCreated {
		t.Fatalf("First registration failed: %d %s", rec1.Code, rec1.Body.String())
	}

	var firstResp models.RegisterResponse
	_ = json.NewDecoder(rec1.Body).Decode(&firstResp)

	firstUser := getUserByEmail(t, db, "user@dupeemailtest.com")
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", firstUser.ID)
	}()

	// Second registration with same email, different username
	body2 := map[string]string{
		"username": "dupemail2",
		"email":    "user@dupeemailtest.com",
		"password": "securepassword123",
	}
	bodyBytes2, _ := json.Marshal(body2)
	req2 := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes2))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.Register(rec2, req2)

	if rec2.Code != http.StatusCreated {
		t.Errorf("Expected status 201 for duplicate email (anti-enumeration), got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestAuthHandler_Register_IdenticalResponseForDuplicateAndNewWithEmailVerification(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		nil, userRepo, jwtAuth, successfulEmailService{}, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", nil,
	)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@identicalresptest.com'")

	// First registration — new account
	body1 := map[string]string{
		"username": "identicalresp1",
		"email":    "user@identicalresptest.com",
		"password": "securepassword123",
	}
	bodyBytes1, _ := json.Marshal(body1)
	req1 := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes1))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	handler.Register(rec1, req1)

	if rec1.Code != http.StatusCreated {
		t.Fatalf("First registration failed: %d %s", rec1.Code, rec1.Body.String())
	}

	firstUser := getUserByEmail(t, db, "user@identicalresptest.com")
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", firstUser.ID)
	}()

	// Second registration — duplicate email
	body2 := map[string]string{
		"username": "identicalresp2",
		"email":    "user@identicalresptest.com",
		"password": "securepassword123",
	}
	bodyBytes2, _ := json.Marshal(body2)
	req2 := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(bodyBytes2))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	handler.Register(rec2, req2)

	if rec2.Code != http.StatusCreated {
		t.Errorf("Expected status 201 for duplicate email (anti-enumeration), got %d: %s", rec2.Code, rec2.Body.String())
	}

	// Compare JSON response bodies — they should be byte-identical to prevent enumeration
	resp1Body := rec1.Body.Bytes()
	resp2Body := rec2.Body.Bytes()

	if !bytes.Equal(resp1Body, resp2Body) {
		t.Errorf("Response bodies should be byte-identical to prevent account enumeration.\nNew account: %s\nDuplicate: %s", resp1Body, resp2Body)
	}
}

// =============================================================================
// ChangePassword Edge Cases
// =============================================================================

func TestAuthHandler_ChangePassword_InvalidJSON(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@changejsontest.com'")
	registerBody := map[string]string{
		"username": "changejsontest",
		"email":    "user@changejsontest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	changeJsonTestUser := getUserByEmail(t, db, "user@changejsontest.com")
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", changeJsonTestUser.ID)
	}()

	_, _ = db.ExecContext(context.Background(),
		"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
		changeJsonTestUser.ID)

	// Login
	loginBody := map[string]string{"email": "user@changejsontest.com", "password": "securepassword123"}
	loginBytes, _ := json.Marshal(loginBody)
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.Login(loginRec, loginReq)

	var loginResp models.LoginResponse
	_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

	t.Run("invalid JSON returns 400", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader([]byte("not json")))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("empty fields returns 400", func(t *testing.T) {
		body := map[string]string{
			"current_password": "",
			"new_password":     "",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/auth/change-password", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+loginResp.Token)
		rec := httptest.NewRecorder()

		jwtAuth.Authenticate(http.HandlerFunc(handler.ChangePassword)).ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// =============================================================================
// DeleteAccount Invalid JSON Test
// =============================================================================

func TestAuthHandler_DeleteAccount_InvalidJSON(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandler(userRepo, jwtAuth)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@deljsontest.com'")
	registerBody := map[string]string{
		"username": "deljsontest",
		"email":    "user@deljsontest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	delJsonTestUser := getUserByEmail(t, db, "user@deljsontest.com")
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", delJsonTestUser.ID)
	}()

	_, _ = db.ExecContext(context.Background(),
		"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
		delJsonTestUser.ID)

	// Login
	loginBody := map[string]string{"email": "user@deljsontest.com", "password": "securepassword123"}
	loginBytes, _ := json.Marshal(loginBody)
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.Login(loginRec, loginReq)

	var loginResp models.LoginResponse
	_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

	req := httptest.NewRequest("DELETE", "/api/v1/users/me", bytes.NewReader([]byte("not json")))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+loginResp.Token)
	rec := httptest.NewRecorder()

	jwtAuth.Authenticate(http.HandlerFunc(handler.DeleteAccount)).ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// =============================================================================
// DeletionPreflight with Sole Admin Region Test
// =============================================================================

func TestAuthHandler_DeletionPreflight_SoleAdminWarning(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	jwtAuth := testJWTAuth()
	handler := NewAuthHandlerWithEmailService(
		db, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", nil,
	)

	_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@soleadmintest.com'")
	registerBody := map[string]string{
		"username": "soleadmintest",
		"email":    "user@soleadmintest.com",
		"password": "securepassword123",
	}
	registerBytes, _ := json.Marshal(registerBody)
	registerReq := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(registerBytes))
	registerReq.Header.Set("Content-Type", "application/json")
	registerRec := httptest.NewRecorder()
	handler.Register(registerRec, registerReq)

	var registerResp models.RegisterResponse
	_ = json.NewDecoder(registerRec.Body).Decode(&registerResp)

	soleAdminTestUser := getUserByEmail(t, db, "user@soleadmintest.com")

	// Create a region where this user is the sole admin
	regionID := "test-sole-admin-" + soleAdminTestUser.ID[:8]
	_, _ = db.ExecContext(context.Background(),
		"INSERT INTO geographic_regions (id, name, region_type) VALUES (?, 'Sole Admin Test Region', 'city') ON DUPLICATE KEY UPDATE name=name",
		regionID)
	_, _ = db.ExecContext(context.Background(),
		"INSERT INTO user_regions (id, user_id, region_id, is_admin, verification_status) VALUES (?, ?, ?, TRUE, 'verified')",
		"ur-"+soleAdminTestUser.ID[:8], soleAdminTestUser.ID, regionID)

	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM user_regions WHERE region_id = ?", regionID)
		_, _ = db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE id = ?", regionID)
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", soleAdminTestUser.ID)
	}()

	// Disable MFA and login
	_, _ = db.ExecContext(context.Background(),
		"UPDATE users SET mfa_setup_required = FALSE, mfa_enabled = FALSE WHERE id = ?",
		soleAdminTestUser.ID)

	loginBody := map[string]string{"email": "user@soleadmintest.com", "password": "securepassword123"}
	loginBytes, _ := json.Marshal(loginBody)
	loginReq := httptest.NewRequest("POST", "/api/v1/auth/login", bytes.NewReader(loginBytes))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.Login(loginRec, loginReq)

	var loginResp models.LoginResponse
	_ = json.NewDecoder(loginRec.Body).Decode(&loginResp)

	req := httptest.NewRequest("GET", "/api/v1/users/me/deletion-preflight", nil)
	req.Header.Set("Authorization", "Bearer "+loginResp.Token)
	rec := httptest.NewRecorder()

	jwtAuth.Authenticate(http.HandlerFunc(handler.DeletionPreflight)).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var preflightResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&preflightResp)

	warnings, ok := preflightResp["warnings"].([]interface{})
	if !ok {
		t.Fatal("Expected warnings array in response")
	}
	if len(warnings) == 0 {
		t.Error("Expected at least 1 sole-admin warning for user with sole-admin region")
	}

	// Verify warning structure
	if len(warnings) > 0 {
		warning, ok := warnings[0].(map[string]interface{})
		if !ok {
			t.Fatal("Expected warning to be a map")
		}
		if warning["type"] != "sole_admin_region" {
			t.Errorf("Expected warning type 'sole_admin_region', got %v", warning["type"])
		}
		if warning["id"] != regionID {
			t.Errorf("Expected warning region ID '%s', got %v", regionID, warning["id"])
		}
	}
}

func TestAuthHandler_Register_SoftDeletedEmailFingerprint(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	handler := NewAuthHandler(userRepo, testJWTAuth())
	handler.SetBlockedEmailKeySource("01234567890123456789012345678901", "test_secret_key_at_least_32_characters_long")
	ctx := context.Background()

	_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE email LIKE '%@sdfingerprint.com' OR username LIKE 'sdfp%'")

	register := func(username, email string) int {
		body, _ := json.Marshal(map[string]string{"username": username, "email": email, "password": "securepassword123"})
		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.Register(rec, req)
		return rec.Code
	}

	if code := register("sdfp_first", "Blocked@sdfingerprint.com"); code != http.StatusCreated {
		t.Fatalf("initial registration: %d", code)
	}
	first := getUserByEmail(t, db, "Blocked@sdfingerprint.com")
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE username LIKE 'sdfp%'") })

	normalized, err := services.NormalizeEmail("Blocked@sdfingerprint.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := userRepo.SoftDelete(ctx, first.ID, "sdfp-scrub", handler.blockedEmailFingerprint(normalized)); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}

	for i, email := range []string{"blocked@sdfingerprint.com", "BLOCKED@SDFINGERPRINT.COM", "Blocked@SdFingerprint.com"} {
		username := fmt.Sprintf("sdfp_again%d", i)
		if code := register(username, email); code != http.StatusCreated {
			t.Errorf("%s: expected duplicate response 201, got %d", email, code)
		}
		var n int
		_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username = ?", username).Scan(&n)
		if n != 0 {
			t.Errorf("%s: user was created for a soft-deleted email", email)
		}
	}

	if code := register("sdfp_other", "different@sdfingerprint.com"); code != http.StatusCreated {
		t.Fatalf("different email: %d", code)
	}
	var n int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE username = 'sdfp_other'").Scan(&n)
	if n != 1 {
		t.Errorf("different email should register, found %d users", n)
	}
}
