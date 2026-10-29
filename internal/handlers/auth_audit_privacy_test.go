package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func postJSON(h http.HandlerFunc, path string, body map[string]string) {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	middleware.RequestContext(h).ServeHTTP(httptest.NewRecorder(), req)
}

func auditDetails(t *testing.T, db *database.DB, where string, args ...any) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		"SELECT COALESCE(details, '') FROM audit_log WHERE "+where, args...)
	if err != nil {
		t.Fatalf("query audit_log: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			t.Fatalf("scan: %v", err)
		}
		out = append(out, d)
	}
	return out
}

func TestAuthHandler_AuditEntriesContainNoIdentity(t *testing.T) {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	auditRepo := database.NewAuditRepository(db)
	handler := NewAuthHandlerWithEmailService(
		db, userRepo, testJWTAuth(), nil, "test_secret_key_at_least_32_characters_long",
		false, false, auditRepo, nil, nil, "http://localhost:3000", nil,
	)

	const email = "user@auditprivacytest.com"
	const username = "auditprivacyuser"
	const unknownEmail = "nobody@auditprivacyunknown.com"
	cleanup := func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE email = ?", email)
	}
	cleanup()
	t.Cleanup(cleanup)

	postJSON(handler.Register, "/api/v1/auth/register", map[string]string{
		"username": username, "email": email, "password": "securepassword123",
	})
	userID := getUserIDByEmail(db, email)
	if userID == "" {
		t.Fatal("user not registered")
	}
	postJSON(handler.Login, "/api/v1/auth/login", map[string]string{"email": email, "password": "wrongpassword123"})
	postJSON(handler.Login, "/api/v1/auth/login", map[string]string{"email": unknownEmail, "password": "wrongpassword123"})

	check := func(name string, details []string, wantRows int) {
		t.Helper()
		if len(details) < wantRows {
			t.Fatalf("%s: expected at least %d audit rows, got %d", name, wantRows, len(details))
		}
		for _, d := range details {
			for _, banned := range []string{email, username, unknownEmail, "auditprivacy"} {
				if strings.Contains(d, banned) {
					t.Errorf("%s: audit details %q contains %q", name, d, banned)
				}
			}
		}
	}
	check("registration", auditDetails(t, db, "user_id = ? AND action = ?", userID, models.AuditActionUserRegistered), 1)
	check("failed login (known)", auditDetails(t, db, "user_id = ? AND action = ?", userID, models.AuditActionUserLoginFailed), 1)
	check("failed login (unknown)", auditDetails(t, db, "user_id IS NULL AND action = ? AND details LIKE '%user_not_found%' ORDER BY created_at DESC LIMIT 1", models.AuditActionUserLoginFailed), 1)
}
