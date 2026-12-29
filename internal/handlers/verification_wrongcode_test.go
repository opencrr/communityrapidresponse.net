package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

type wrongCodeClock struct{ t time.Time }

func (c *wrongCodeClock) now() time.Time { return c.t }

func (s *verificationTestSuite) verifyCodeCtx(ctx context.Context, user *models.User, code string) *httptest.ResponseRecorder {
	s.t.Helper()
	bodyBytes, _ := json.Marshal(map[string]interface{}{"verification_code": code})
	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	claims := &middleware.Claims{UserID: user.ID, Email: user.Email, VerificationTier: models.TierUnverified}
	req = req.WithContext(middleware.ContextWithUser(ctx, claims))
	rec := httptest.NewRecorder()
	s.handler.VerifyCode(rec, req)
	return rec
}

func (s *verificationTestSuite) failedAttempts(id string) int {
	s.t.Helper()
	var n int
	if err := s.db.QueryRowContext(context.Background(),
		"SELECT failed_verification_attempts FROM verification_requests WHERE id = ?", id).Scan(&n); err != nil {
		s.t.Fatalf("read failed attempts: %v", err)
	}
	return n
}

func TestVerifyCode_OtherUsersCodeIsCountedAndLocks(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	owner := suite.createTestUser("wc_owner", models.TierUnverified)
	attacker := suite.createTestUser("wc_attacker", models.TierUnverified)
	region := suite.createTestRegion("WC Region", models.RegionTypeCity, nil, owner.ID)
	defer suite.cleanup(owner.ID, attacker.ID)
	defer suite.cleanupRegions(region.ID)
	vr := suite.createVerificationRequest(owner.ID, region.ID, "wc0000000000aaaa", models.VerificationStatusMailed)

	for i := 1; i < verificationCodeLockoutThreshold; i++ {
		rec := suite.verifyCodeAs(attacker, vr.VerificationCode)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("attempt %d: expected 404, got %d", i, rec.Code)
		}
		if got := suite.failedAttempts(vr.ID); got != i {
			t.Fatalf("attempt %d: expected counter %d, got %d", i, i, got)
		}
	}
	rec := suite.verifyCodeAs(attacker, vr.VerificationCode)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 at threshold, got %d", rec.Code)
	}
	if got := suite.failedAttempts(vr.ID); got != verificationCodeLockoutThreshold {
		t.Fatalf("expected counter %d, got %d", verificationCodeLockoutThreshold, got)
	}
	// Owner's code is now locked.
	if rec := suite.verifyCodeAs(owner, vr.VerificationCode); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected owner to see locked code, got %d", rec.Code)
	}
}

func TestVerifyCode_UnmatchedAndExpiredCodesCount(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	user := suite.createTestUser("wc_user", models.TierUnverified)
	region := suite.createTestRegion("WC Region 2", models.RegionTypeCity, nil, user.ID)
	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)
	suite.handler.SetWrongCodeLimiter(services.NewWrongCodeLimiter(3, 24*time.Hour, time.Now))

	expired := suite.createVerificationRequest(user.ID, region.ID, "wc0000000000bbbb", models.VerificationStatusMailed)
	if _, err := suite.db.ExecContext(context.Background(),
		"UPDATE verification_requests SET expires_at = ? WHERE id = ?", time.Now().UTC().Add(-time.Hour), expired.ID); err != nil {
		t.Fatal(err)
	}

	if rec := suite.verifyCodeAs(user, "ffffffffffffffff"); rec.Code != http.StatusNotFound {
		t.Fatalf("unmatched: expected 404, got %d", rec.Code)
	}
	if rec := suite.verifyCodeAs(user, expired.VerificationCode); rec.Code != http.StatusGone {
		t.Fatalf("expired: expected 410, got %d", rec.Code)
	}
	if rec := suite.verifyCodeAs(user, "eeeeeeeeeeeeeeee"); rec.Code != http.StatusNotFound {
		t.Fatalf("unmatched: expected 404, got %d", rec.Code)
	}
	// Three wrong codes recorded: the limit of 3 is now reached.
	if rec := suite.verifyCodeAs(user, "dddddddddddddddd"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
}

func TestVerifyCode_OtherUsersCodeCountsTowardLimit(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	owner := suite.createTestUser("wc_owner3", models.TierUnverified)
	user := suite.createTestUser("wc_user3", models.TierUnverified)
	region := suite.createTestRegion("WC Region 3", models.RegionTypeCity, nil, owner.ID)
	defer suite.cleanup(owner.ID, user.ID)
	defer suite.cleanupRegions(region.ID)
	suite.handler.SetWrongCodeLimiter(services.NewWrongCodeLimiter(1, 24*time.Hour, time.Now))
	vr := suite.createVerificationRequest(owner.ID, region.ID, "wc0000000000cccc", models.VerificationStatusMailed)

	if rec := suite.verifyCodeAs(user, vr.VerificationCode); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
	rec := suite.verifyCodeAs(user, vr.VerificationCode)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["error"] != "rate_limited" {
		t.Fatalf("expected rate_limited, got %v", body)
	}
	if got := suite.failedAttempts(vr.ID); got != 1 {
		t.Fatalf("refused attempt must not touch the counter, got %d", got)
	}
}

func TestVerifyCode_LimitThroughHandlerAndWindow(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	user := suite.createTestUser("wc_user4", models.TierUnverified)
	region := suite.createTestRegion("WC Region 4", models.RegionTypeCity, nil, user.ID)
	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)
	clock := &wrongCodeClock{t: time.Now()}
	suite.handler.SetWrongCodeLimiter(services.NewWrongCodeLimiter(10, 24*time.Hour, clock.now))
	vr := suite.createVerificationRequest(user.ID, region.ID, "wc0000000000dddd", models.VerificationStatusMailed)

	// Server failures (cancelled context) use no quota.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 10; i++ {
		if rec := suite.verifyCodeCtx(cancelled, user, vr.VerificationCode); rec.Code == http.StatusTooManyRequests || rec.Code == http.StatusOK {
			t.Fatalf("cancelled attempt %d: unexpected %d", i, rec.Code)
		}
	}

	for i := 0; i < 10; i++ {
		if rec := suite.verifyCodeAs(user, "ffffffffffffffff"); rec.Code != http.StatusNotFound {
			t.Fatalf("wrong attempt %d: expected 404, got %d", i, rec.Code)
		}
	}
	rec := suite.verifyCodeAs(user, vr.VerificationCode)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 even with right code, got %d", rec.Code)
	}
	clock.t = clock.t.Add(24 * time.Hour)
	if rec := suite.verifyCodeAs(user, vr.VerificationCode); rec.Code != http.StatusOK {
		t.Fatalf("expected success after 24h, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestVerifyCode_CancelledContextUsesNoQuota(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	user := suite.createTestUser("wc_user5", models.TierUnverified)
	region := suite.createTestRegion("WC Region 5", models.RegionTypeCity, nil, user.ID)
	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)
	suite.handler.SetWrongCodeLimiter(services.NewWrongCodeLimiter(10, 24*time.Hour, time.Now))
	vr := suite.createVerificationRequest(user.ID, region.ID, "wc0000000000eeee", models.VerificationStatusMailed)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 10; i++ {
		suite.verifyCodeCtx(cancelled, user, "ffffffffffffffff")
	}
	if rec := suite.verifyCodeAs(user, vr.VerificationCode); rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}
