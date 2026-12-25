package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func (s *verificationTestSuite) verifyCodeAs(user *models.User, code string) *httptest.ResponseRecorder {
	s.t.Helper()
	bodyBytes, _ := json.Marshal(map[string]interface{}{"verification_code": code})
	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	claims := &middleware.Claims{UserID: user.ID, Email: user.Email, VerificationTier: models.TierUnverified}
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
	rec := httptest.NewRecorder()
	s.handler.VerifyCode(rec, req)
	return rec
}

func TestVerificationRetention_VerifyCodeKeepsRowAndClearsID(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	user := suite.createTestUser("verif_retention_user", models.TierUnverified)
	region := suite.createTestRegion("Retention Verify Region", models.RegionTypeCity, nil, user.ID)
	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)

	verReq := suite.createVerificationRequest(user.ID, region.ID, "retain01", models.VerificationStatusMailed)
	defer func() {
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
	}()

	if rec := suite.verifyCodeAs(user, "retain01"); rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var status string
	var providerID sql.NullString
	if err := suite.db.QueryRowContext(context.Background(),
		"SELECT status, postgrid_request_id FROM verification_requests WHERE id = ?", verReq.ID).Scan(&status, &providerID); err != nil {
		t.Fatalf("row should remain after verification: %v", err)
	}
	if status != string(models.VerificationStatusVerified) {
		t.Errorf("expected status verified, got %q", status)
	}
	if providerID.Valid {
		t.Errorf("expected postgrid_request_id NULL, got %q", providerID.String)
	}

	count, err := suite.verificationRepo.CountRecentByUser(context.Background(), user.ID, 30)
	if err != nil || count != 1 {
		t.Errorf("expected verified request to count toward limit, got %d (err %v)", count, err)
	}

	got, err := suite.verificationRepo.GetByCode(context.Background(), "retain01")
	if err != nil {
		t.Fatalf("GetByCode: %v", err)
	}
	if got.PostgridRequestID != "" {
		t.Errorf("expected empty ID, got %q", got.PostgridRequestID)
	}

	if rec := suite.verifyCodeAs(user, "retain01"); rec.Code != http.StatusConflict {
		t.Errorf("expected 409 on reuse, got %d: %s", rec.Code, rec.Body.String())
	}

	// A verified row past its expiry but not yet cleaned up still reports 409.
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE verification_requests SET expires_at = DATE_SUB(NOW(), INTERVAL 1 HOUR) WHERE id = ?", verReq.ID)
	if rec := suite.verifyCodeAs(user, "retain01"); rec.Code != http.StatusConflict {
		t.Errorf("expected 409 on reuse after expiry, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestVerificationRetention_VerifiedRequestsCountTowardLimit(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	user := suite.createTestUser("verif_retention_limit", models.TierUnverified)
	region := suite.createTestRegion("Retention Limit Region", models.RegionTypeCity, nil, user.ID)
	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)

	for i := 0; i < 3; i++ {
		suite.createVerificationRequest(user.ID, region.ID, fmt.Sprintf("retlim%02d", i), models.VerificationStatusVerified)
	}

	suite.postgridService.Reset()
	bodyBytes, _ := json.Marshal(map[string]interface{}{
		"region_id": region.ID,
		"address": map[string]string{
			"line1": "123 Main St", "city": "San Francisco", "state": "CA", "postal_code": "94102",
		},
	})
	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	claims := &middleware.Claims{UserID: user.ID, Email: user.Email, VerificationTier: models.TierVouched, VouchVerified: true}
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
	rec := httptest.NewRecorder()
	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("expected 429, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := len(suite.postgridService.SendPostcardCalls); n != 0 {
		t.Errorf("expected no postcard sent, got %d", n)
	}
}
