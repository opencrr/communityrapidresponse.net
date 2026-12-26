package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const exceededMessage = "Too many incorrect passwords. Wait 15 minutes and try again. If you think someone else knows your password, reset it from the sign-in page. Resetting can make your encryption key backup unreadable, because it is locked with your current password, and you could lose access to encrypted chat links."

type pcRoutes struct {
	t       *testing.T
	db      *database.DB
	router  http.Handler
	jwtAuth interface {
		GenerateToken(user *models.User) (string, error)
	}
	keyRepo *database.EncryptionKeyRepository
}

// newPCRoutes builds the full router with a checker on the given database handle and a fixed clock.
func newPCRoutes(t *testing.T, db, checkerDB *database.DB) *pcRoutes {
	t.Helper()
	userRepo := database.NewUserRepository(db)
	keyRepo := database.NewEncryptionKeyRepository(db)
	jwtAuth := testJWTAuth()

	checker := NewPasswordChecker(checkerDB, userRepo)
	fixed := time.Date(2026, 3, 1, 12, 4, 30, 0, time.UTC)
	checker.now = func() time.Time { return fixed }

	authHandler := NewAuthHandlerWithEmailService(
		db, userRepo, jwtAuth, nil, "test_secret_key_at_least_32_characters_long",
		false, false, nil, nil, nil, "http://localhost:3000", keyRepo,
	)
	authHandler.SetPasswordChecker(checker)
	encHandler := keyWriteDBEncryptionHandler(db)
	encHandler.SetPasswordChecker(checker)

	router := NewRouter(authHandler, nil, nil, nil, nil, nil, encHandler, nil, nil, jwtAuth, nil, nil, nil, nil, nil).Setup()
	return &pcRoutes{t: t, db: db, router: router, jwtAuth: jwtAuth, keyRepo: keyRepo}
}

func (f *pcRoutes) do(user *models.User, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	token, err := f.jwtAuth.GenerateToken(user)
	if err != nil {
		f.t.Fatalf("token: %v", err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(jsonBody(f.t, body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *pcRoutes) storeKey(user *models.User) *models.UserEncryptionKey {
	f.t.Helper()
	key := &models.UserEncryptionKey{
		UserID: user.ID, PublicKey: generateTestRSA2048PublicKey(f.t), WrappedPrivateKey: "wrapped-original", KeySalt: "salt0", KeyIV: "iv0",
	}
	if err := f.keyRepo.Create(context.Background(), key); err != nil {
		f.t.Fatalf("create key: %v", err)
	}
	return key
}

// The five routes, each taking a password and returning the response for it.
type pcRoute struct {
	name        string
	wrongStatus int
	okStatus    int
	// call sends the request with the given password; the user must already have what the route needs.
	call func(f *pcRoutes, user *models.User, key *models.UserEncryptionKey, password string) *httptest.ResponseRecorder
	// needsKey says the route needs an existing key backup.
	needsKey bool
}

func pcRouteList(t *testing.T) []pcRoute {
	newKeyBody := func(password string) models.CreateEncryptionKeyRequest {
		return models.CreateEncryptionKeyRequest{
			PublicKey: generateTestRSA2048PublicKey(t), WrappedPrivateKey: "wrapped-new", KeySalt: "salt", KeyIV: "iv", CurrentPassword: password,
		}
	}
	return []pcRoute{
		{
			name: "change_password", wrongStatus: http.StatusUnauthorized, okStatus: http.StatusOK,
			call: func(f *pcRoutes, u *models.User, _ *models.UserEncryptionKey, pw string) *httptest.ResponseRecorder {
				return f.do(u, http.MethodPost, "/api/v1/auth/change-password", map[string]any{"current_password": pw, "new_password": "a-brand-new-password-1"})
			},
		},
		{
			name: "delete_account", wrongStatus: http.StatusUnauthorized, okStatus: http.StatusOK,
			call: func(f *pcRoutes, u *models.User, _ *models.UserEncryptionKey, pw string) *httptest.ResponseRecorder {
				return f.do(u, http.MethodDelete, "/api/v1/users/me", map[string]any{"password": pw})
			},
		},
		{
			name: "upload_keys", wrongStatus: http.StatusForbidden, okStatus: http.StatusCreated,
			call: func(f *pcRoutes, u *models.User, _ *models.UserEncryptionKey, pw string) *httptest.ResponseRecorder {
				return f.do(u, http.MethodPost, "/api/v1/encryption/keys", newKeyBody(pw))
			},
		},
		{
			name: "update_keys", wrongStatus: http.StatusForbidden, okStatus: http.StatusOK, needsKey: true,
			call: func(f *pcRoutes, u *models.User, key *models.UserEncryptionKey, pw string) *httptest.ResponseRecorder {
				return f.do(u, http.MethodPut, "/api/v1/encryption/keys", models.UpdateEncryptionKeyRequest{
					WrappedPrivateKey: "wrapped-updated", KeySalt: "salt1", KeyIV: "iv1", CurrentPassword: pw,
					PreviousWrappedPrivateKey: key.WrappedPrivateKey,
				})
			},
		},
		{
			name: "rotate_keys", wrongStatus: http.StatusForbidden, okStatus: http.StatusOK, needsKey: true,
			call: func(f *pcRoutes, u *models.User, key *models.UserEncryptionKey, pw string) *httptest.ResponseRecorder {
				body := newKeyBody(pw)
				return f.do(u, http.MethodPost, "/api/v1/encryption/keys/rotate", models.RotateEncryptionKeyRequest{
					PublicKey: body.PublicKey, WrappedPrivateKey: body.WrappedPrivateKey, KeySalt: body.KeySalt, KeyIV: body.KeyIV,
					CurrentPassword: pw, PreviousPublicKey: key.PublicKey, PreviousWrappedPrivateKey: key.WrappedPrivateKey,
				})
			},
		},
	}
}

func (f *pcRoutes) userFor(rt pcRoute, suffix string) (*models.User, *models.UserEncryptionKey) {
	user := keyWriteDBUser(f.t, f.db, suffix)
	var key *models.UserEncryptionKey
	if rt.needsKey {
		key = f.storeKey(user)
	}
	return user, key
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return resp.Error
}

func TestPasswordCheckRoutes_SharedLimit(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	f := newPCRoutes(t, db, db)
	routes := pcRouteList(t)
	user := keyWriteDBUser(t, db, "pcr_shared")
	key := f.storeKey(user)
	byName := map[string]pcRoute{}
	for _, rt := range routes {
		byName[rt.name] = rt
	}

	// 2 on change password, 2 on deletion, 1 on a key write.
	for _, name := range []string{"change_password", "change_password", "delete_account", "delete_account", "update_keys"} {
		rt := byName[name]
		rec := rt.call(f, user, key, "not-the-password")
		requireErrorCode(t, rec, rt.wrongStatus, "invalid_password")
	}
	for _, rt := range routes {
		rec := rt.call(f, user, key, "not-the-password")
		requireErrorCode(t, rec, http.StatusTooManyRequests, "password_attempts_exceeded")
		var resp ErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if resp.Message != exceededMessage {
			t.Errorf("%s: message = %q", rt.name, resp.Message)
		}
		retry, err := strconv.Atoi(rec.Header().Get("Retry-After"))
		if err != nil || retry < 1 || retry > 900 {
			t.Errorf("%s: Retry-After = %q", rt.name, rec.Header().Get("Retry-After"))
		}
	}
}

func TestPasswordCheckRoutes_CorrectPasswordWorks(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	f := newPCRoutes(t, db, db)
	for _, rt := range pcRouteList(t) {
		t.Run(rt.name, func(t *testing.T) {
			f.t = t
			user, key := f.userFor(rt, "pcr_ok_"+rt.name)
			rec := rt.call(f, user, key, testKeyPassword)
			if rec.Code != rt.okStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, rt.okStatus, rec.Body.String())
			}
		})
	}
}

func TestPasswordCheckRoutes_WrongPasswordBelowLimit(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	f := newPCRoutes(t, db, db)
	for _, rt := range pcRouteList(t) {
		t.Run(rt.name, func(t *testing.T) {
			f.t = t
			user, key := f.userFor(rt, "pcr_wrong_"+rt.name)
			rec := rt.call(f, user, key, "not-the-password")
			requireErrorCode(t, rec, rt.wrongStatus, "invalid_password")
		})
	}
}

func TestPasswordCheckRoutes_EmptyPasswordNotCounted(t *testing.T) {
	db := testDB(t)
	if db == nil {
		return
	}
	f := newPCRoutes(t, db, db)
	for _, rt := range pcRouteList(t) {
		t.Run(rt.name, func(t *testing.T) {
			f.t = t
			user, key := f.userFor(rt, "pcr_empty_"+rt.name)
			rec := rt.call(f, user, key, "")
			switch rt.name {
			case "change_password", "delete_account":
				requireErrorCode(t, rec, http.StatusBadRequest, "validation_error")
			default:
				requireErrorCode(t, rec, http.StatusForbidden, "invalid_password")
			}
			var n int
			if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM password_check_attempts WHERE user_id = ?", user.ID).Scan(&n); err != nil || n != 0 {
				t.Errorf("rows = %d, err = %v; want none", n, err)
			}
		})
	}
}

func TestPasswordCheckRoutes_UnavailableChangesNothing(t *testing.T) {
	db := testDB(t)
	closed := testDB(t)
	if db == nil || closed == nil {
		return
	}
	_ = closed.Close()
	f := newPCRoutes(t, db, closed)
	for _, rt := range pcRouteList(t) {
		t.Run(rt.name, func(t *testing.T) {
			f.t = t
			user, key := f.userFor(rt, "pcr_down_"+rt.name)
			rec := rt.call(f, user, key, testKeyPassword)
			requireErrorCode(t, rec, http.StatusServiceUnavailable, "password_check_unavailable")

			stored, err := database.NewUserRepository(db).GetByID(context.Background(), user.ID)
			if err != nil {
				t.Fatalf("user should still exist: %v", err)
			}
			if stored.PasswordHash != testKeyPasswordHash {
				t.Error("password hash changed")
			}
			current, err := f.keyRepo.GetByUserID(context.Background(), user.ID)
			switch {
			case key == nil && err == nil:
				t.Error("keys were created")
			case key != nil && (err != nil || current.WrappedPrivateKey != key.WrappedPrivateKey || current.PublicKey != key.PublicKey):
				t.Errorf("keys changed: %v", err)
			}
		})
	}
}
