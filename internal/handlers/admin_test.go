package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/mocks"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

type adminTestSuite struct {
	t             *testing.T
	db            *database.DB
	userRepo      *database.UserRepository
	regionRepo    *database.RegionRepository
	auditRepo     *database.AuditRepository
	handler       *AdminHandler
	regionHandler *RegionHandler
}

func setupAdminTestSuite(t *testing.T) *adminTestSuite {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	regionRepo := database.NewRegionRepository(db)
	auditRepo := database.NewAuditRepository(db)
	handler := NewAdminHandler(userRepo, regionRepo, auditRepo)
	mockMapbox := mocks.NewMockMapboxService()
	regionHandler := NewRegionHandler(regionRepo, userRepo, mockMapbox, auditRepo)

	return &adminTestSuite{
		t:             t,
		db:            db,
		userRepo:      userRepo,
		regionRepo:    regionRepo,
		auditRepo:     auditRepo,
		handler:       handler,
		regionHandler: regionHandler,
	}
}

func (s *adminTestSuite) createTestUser(username string, isSuperuser bool, isBlocked bool) *models.User {
	user := &models.User{
		Username:         username,
		Email:            username + "@admintest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierUnverified,
		IsSuperuser:      isSuperuser,
		IsBlocked:        isBlocked,
	}
	if err := s.userRepo.Create(context.Background(), user); err != nil {
		s.t.Fatalf("Failed to create test user: %v", err)
	}
	return user
}

func (s *adminTestSuite) createTestRegionForAdmin(t *testing.T, name string, regionType models.RegionType, parentID *string) string {
	region := &models.GeographicRegion{
		Name:           name,
		RegionType:     regionType,
		ParentRegionID: parentID,
	}
	geoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.7],[-122.4,37.7],[-122.4,37.8],[-122.5,37.8],[-122.5,37.7]]]}`
	err := s.regionRepo.Create(context.Background(), region, geoJSON)
	if err != nil {
		t.Fatalf("Failed to create test region: %v", err)
	}
	return region.ID
}

func (s *adminTestSuite) cleanup(userIDs ...string) {
	ctx := context.Background()
	for _, id := range userIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM verification_requests WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM vouches WHERE voucher_user_id = ? OR vouched_user_id = ?", id, id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
	}
}

func (s *adminTestSuite) getOrderedUserRegions(userID string) ([]models.UserRegion, error) {
	rows, err := s.db.QueryContext(context.Background(), `
		SELECT id, user_id, region_id, is_admin, verification_status, verified_at
		FROM user_regions
		WHERE user_id = ?
		ORDER BY region_id
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var regions []models.UserRegion
	for rows.Next() {
		var r models.UserRegion
		if err := rows.Scan(&r.ID, &r.UserID, &r.RegionID, &r.IsAdmin, &r.VerificationStatus, &r.VerifiedAt); err != nil {
			return nil, err
		}
		regions = append(regions, r)
	}
	return regions, rows.Err()
}

// =============================================================================
// ListUsers Tests
// =============================================================================

func TestAdminHandler_ListUsers(t *testing.T) {
	suite := setupAdminTestSuite(t)

	// Clean up test users
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("admin_super", true, false)
	regularUser := suite.createTestUser("admin_regular", false, false)
	testUser1 := suite.createTestUser("admin_search1", false, false)
	testUser2 := suite.createTestUser("admin_search2", false, false)

	defer suite.cleanup(superuser.ID, regularUser.ID, testUser1.ID, testUser2.ID)

	t.Run("superuser can list users", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if _, ok := body["users"]; !ok {
			t.Error("Expected 'users' key in response")
		}
		if _, ok := body["total"]; !ok {
			t.Error("Expected 'total' key in response")
		}
	})

	t.Run("regular user cannot list users", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
		claims := &middleware.Claims{
			UserID:      regularUser.ID,
			Email:       regularUser.Email,
			IsSuperuser: false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})

	t.Run("unauthenticated request fails", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("search filters users", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users?q=search1", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		users := body["users"].([]interface{})
		if len(users) == 0 {
			t.Error("Expected to find at least one user matching 'search1'")
		}
	})

	t.Run("pagination works correctly", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users?page=1&limit=2", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["page"].(float64) != 1 {
			t.Errorf("Expected page 1, got %v", body["page"])
		}
		if body["limit"].(float64) != 2 {
			t.Errorf("Expected limit 2, got %v", body["limit"])
		}
	})

	t.Run("invalid page defaults to 1", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users?page=0", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["page"].(float64) != 1 {
			t.Errorf("Expected page to default to 1, got %v", body["page"])
		}
	})

	t.Run("limit over 100 defaults to 20", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users?limit=500", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["limit"].(float64) != 20 {
			t.Errorf("Expected limit to default to 20, got %v", body["limit"])
		}
	})
}

// =============================================================================
// GetUser Tests
// =============================================================================

func TestAdminHandler_GetUser(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("getuser_super", true, false)
	targetUser := suite.createTestUser("getuser_target", false, false)

	defer suite.cleanup(superuser.ID, targetUser.ID)

	t.Run("superuser can get user details", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users/"+targetUser.ID, nil)
		q := req.URL.Query()
		q.Set("id", targetUser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetUser(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		user := body["user"].(map[string]interface{})
		if user["id"] != targetUser.ID {
			t.Errorf("Expected user ID %s, got %v", targetUser.ID, user["id"])
		}
	})

	t.Run("returns 404 for non-existent user", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users/nonexistent-id", nil)
		q := req.URL.Query()
		q.Set("id", "nonexistent-id")
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetUser(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d", rec.Code)
		}
	})

	t.Run("returns 400 for missing user ID", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users/", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetUser(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})
}

// =============================================================================
// Removed vouch endpoints
// =============================================================================

func TestAdminHandler_VouchedEndpoints405(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, err := suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")
	if err != nil {
		t.Fatalf("Failed to delete test users: %v", err)
	}

	superuser := suite.createTestUser("vouch405_super", true, false)

	// User for grant test: postcard-verified, vouch_verified false, with pending and verified regions
	grantUser := suite.createTestUser("vouch405_grant", false, false)
	err = suite.userRepo.SetPostcardVerified(context.Background(), grantUser.ID, true)
	if err != nil {
		t.Fatalf("Failed to set postcard_verified: %v", err)
	}

	// Create two different regions for grant user test
	grantPendingRegionID := suite.createTestRegionForAdmin(t, "Grant Pending Region", models.RegionTypeState, nil)
	grantVerifiedRegionID := suite.createTestRegionForAdmin(t, "Grant Verified Region", models.RegionTypeState, nil)

	// Add a pending user_region entry for grant user
	fixedTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = suite.db.ExecContext(context.Background(), `
		INSERT INTO user_regions (id, user_id, region_id, verification_status, is_admin, verified_at)
		VALUES (?, ?, ?, 'pending', FALSE, ?)
	`, uuid.New().String(), grantUser.ID, grantPendingRegionID, fixedTime)
	if err != nil {
		t.Fatalf("Failed to insert pending region: %v", err)
	}

	// Add a verified user_region entry with is_admin false in a different region
	_, err = suite.db.ExecContext(context.Background(), `
		INSERT INTO user_regions (id, user_id, region_id, verification_status, is_admin, verified_at)
		VALUES (?, ?, ?, 'verified', FALSE, ?)
	`, uuid.New().String(), grantUser.ID, grantVerifiedRegionID, fixedTime)
	if err != nil {
		t.Fatalf("Failed to insert verified region: %v", err)
	}

	// User for revoke test: vouch_verified true, non-zero verification_tier, verified region with admin
	revokeUser := suite.createTestUser("vouch405_revoke", false, false)
	err = suite.userRepo.SetVouchVerified(context.Background(), revokeUser.ID, true)
	if err != nil {
		t.Fatalf("Failed to set vouch_verified: %v", err)
	}
	err = suite.userRepo.UpdateVerificationTier(context.Background(), revokeUser.ID, models.TierPostcard)
	if err != nil {
		t.Fatalf("Failed to update verification_tier: %v", err)
	}

	// Create region for revoke user test
	revokeRegionID := suite.createTestRegionForAdmin(t, "Revoke Test Region", models.RegionTypeState, nil)

	// Add a verified user_region entry with is_admin true
	_, err = suite.db.ExecContext(context.Background(), `
		INSERT INTO user_regions (id, user_id, region_id, verification_status, is_admin, verified_at)
		VALUES (?, ?, ?, 'verified', TRUE, ?)
	`, uuid.New().String(), revokeUser.ID, revokeRegionID, fixedTime)
	if err != nil {
		t.Fatalf("Failed to insert admin region: %v", err)
	}

	defer func() {
		suite.cleanup(superuser.ID, grantUser.ID, revokeUser.ID)
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE id IN (?, ?, ?)", grantPendingRegionID, grantVerifiedRegionID, revokeRegionID)
	}()

	t.Run("POST /grant-vouch returns 405", func(t *testing.T) {
		// Snapshot state before request
		grantUserBefore, err := suite.userRepo.GetByID(context.Background(), grantUser.ID)
		if err != nil {
			t.Fatalf("Failed to get grant user before: %v", err)
		}

		grantRowsBefore, err := suite.getOrderedUserRegions(grantUser.ID)
		if err != nil {
			t.Fatalf("Failed to get grant user rows before: %v", err)
		}

		router := &Router{admin: suite.handler}
		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+grantUser.ID+"/grant-vouch", nil)

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		router.handleAdminUserByID(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("Expected 405, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify state unchanged
		grantUserAfter, err := suite.userRepo.GetByID(context.Background(), grantUser.ID)
		if err != nil {
			t.Fatalf("Failed to get grant user after: %v", err)
		}

		if grantUserBefore.VouchVerified != grantUserAfter.VouchVerified {
			t.Errorf("vouch_verified changed: before %v, after %v", grantUserBefore.VouchVerified, grantUserAfter.VouchVerified)
		}
		if grantUserBefore.PostcardVerified != grantUserAfter.PostcardVerified {
			t.Errorf("postcard_verified changed: before %v, after %v", grantUserBefore.PostcardVerified, grantUserAfter.PostcardVerified)
		}
		if grantUserBefore.VerificationTier != grantUserAfter.VerificationTier {
			t.Errorf("verification_tier changed: before %v, after %v", grantUserBefore.VerificationTier, grantUserAfter.VerificationTier)
		}

		grantRowsAfter, err := suite.getOrderedUserRegions(grantUser.ID)
		if err != nil {
			t.Fatalf("Failed to get grant user rows after: %v", err)
		}

		if len(grantRowsBefore) != len(grantRowsAfter) {
			t.Errorf("Row count changed: before %d, after %d", len(grantRowsBefore), len(grantRowsAfter))
		}
		for i := range grantRowsBefore {
			if i < len(grantRowsAfter) {
				if grantRowsBefore[i].VerificationStatus != grantRowsAfter[i].VerificationStatus {
					t.Errorf("Row %d: verification_status changed: before %s, after %s", i, grantRowsBefore[i].VerificationStatus, grantRowsAfter[i].VerificationStatus)
				}
				if grantRowsBefore[i].IsAdmin != grantRowsAfter[i].IsAdmin {
					t.Errorf("Row %d: is_admin changed: before %v, after %v", i, grantRowsBefore[i].IsAdmin, grantRowsAfter[i].IsAdmin)
				}
				if grantRowsBefore[i].VerifiedAt != grantRowsAfter[i].VerifiedAt {
					t.Errorf("Row %d: verified_at changed: before %v, after %v", i, grantRowsBefore[i].VerifiedAt, grantRowsAfter[i].VerifiedAt)
				}
			}
		}
	})

	t.Run("POST /revoke-vouch returns 405", func(t *testing.T) {
		// Snapshot state before request
		revokeUserBefore, err := suite.userRepo.GetByID(context.Background(), revokeUser.ID)
		if err != nil {
			t.Fatalf("Failed to get revoke user before: %v", err)
		}

		revokeRowsBefore, err := suite.getOrderedUserRegions(revokeUser.ID)
		if err != nil {
			t.Fatalf("Failed to get revoke user rows before: %v", err)
		}

		router := &Router{admin: suite.handler}
		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+revokeUser.ID+"/revoke-vouch", nil)

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		router.handleAdminUserByID(rec, req)

		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("Expected 405, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify state unchanged
		revokeUserAfter, err := suite.userRepo.GetByID(context.Background(), revokeUser.ID)
		if err != nil {
			t.Fatalf("Failed to get revoke user after: %v", err)
		}

		if revokeUserBefore.VouchVerified != revokeUserAfter.VouchVerified {
			t.Errorf("vouch_verified changed: before %v, after %v", revokeUserBefore.VouchVerified, revokeUserAfter.VouchVerified)
		}
		if revokeUserBefore.PostcardVerified != revokeUserAfter.PostcardVerified {
			t.Errorf("postcard_verified changed: before %v, after %v", revokeUserBefore.PostcardVerified, revokeUserAfter.PostcardVerified)
		}
		if revokeUserBefore.VerificationTier != revokeUserAfter.VerificationTier {
			t.Errorf("verification_tier changed: before %v, after %v", revokeUserBefore.VerificationTier, revokeUserAfter.VerificationTier)
		}

		revokeRowsAfter, err := suite.getOrderedUserRegions(revokeUser.ID)
		if err != nil {
			t.Fatalf("Failed to get revoke user rows after: %v", err)
		}

		if len(revokeRowsBefore) != len(revokeRowsAfter) {
			t.Errorf("Row count changed: before %d, after %d", len(revokeRowsBefore), len(revokeRowsAfter))
		}
		for i := range revokeRowsBefore {
			if i < len(revokeRowsAfter) {
				if revokeRowsBefore[i].VerificationStatus != revokeRowsAfter[i].VerificationStatus {
					t.Errorf("Row %d: verification_status changed: before %s, after %s", i, revokeRowsBefore[i].VerificationStatus, revokeRowsAfter[i].VerificationStatus)
				}
				if revokeRowsBefore[i].IsAdmin != revokeRowsAfter[i].IsAdmin {
					t.Errorf("Row %d: is_admin changed: before %v, after %v", i, revokeRowsBefore[i].IsAdmin, revokeRowsAfter[i].IsAdmin)
				}
				if revokeRowsBefore[i].VerifiedAt != revokeRowsAfter[i].VerifiedAt {
					t.Errorf("Row %d: verified_at changed: before %v, after %v", i, revokeRowsBefore[i].VerifiedAt, revokeRowsAfter[i].VerifiedAt)
				}
			}
		}
	})
}

// =============================================================================
// BlockUser Tests
// =============================================================================

func TestAdminHandler_BlockUser(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("block_super", true, false)
	targetUser := suite.createTestUser("block_target", false, false)
	anotherSuperuser := suite.createTestUser("block_super2", true, false)

	defer suite.cleanup(superuser.ID, targetUser.ID, anotherSuperuser.ID)

	t.Run("superuser can block regular user", func(t *testing.T) {
		body := map[string]string{"reason": "Test block reason"}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+targetUser.ID+"/block", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		q := req.URL.Query()
		q.Set("id", targetUser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.BlockUser(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var respBody map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&respBody)

		user := respBody["user"].(map[string]interface{})
		if user["is_blocked"] != true {
			t.Error("Expected is_blocked to be true")
		}
	})

	t.Run("cannot block yourself", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+superuser.ID+"/block", nil)
		q := req.URL.Query()
		q.Set("id", superuser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.BlockUser(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["error"] != "invalid_request" {
			t.Errorf("Expected error 'invalid_request', got %v", body["error"])
		}
	})

	t.Run("cannot block another superuser", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+anotherSuperuser.ID+"/block", nil)
		q := req.URL.Query()
		q.Set("id", anotherSuperuser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.BlockUser(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("block without reason succeeds", func(t *testing.T) {
		newUser := suite.createTestUser("block_noreason", false, false)
		defer suite.cleanup(newUser.ID)

		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+newUser.ID+"/block", nil)
		q := req.URL.Query()
		q.Set("id", newUser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.BlockUser(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d", rec.Code)
		}
	})
}

// =============================================================================
// UnblockUser Tests
// =============================================================================

func TestAdminHandler_UnblockUser(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("unblock_super", true, false)
	blockedUser := suite.createTestUser("unblock_target", false, true)

	defer suite.cleanup(superuser.ID, blockedUser.ID)

	t.Run("superuser can unblock user", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/admin/users/"+blockedUser.ID+"/unblock", nil)
		q := req.URL.Query()
		q.Set("id", blockedUser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.UnblockUser(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		user := body["user"].(map[string]interface{})
		if user["is_blocked"] != false {
			t.Error("Expected is_blocked to be false")
		}
	})

	t.Run("returns 404 for non-existent user", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/admin/users/nonexistent/unblock", nil)
		q := req.URL.Query()
		q.Set("id", "nonexistent")
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.UnblockUser(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d", rec.Code)
		}
	})
}

// =============================================================================
// DeleteUser Tests
// =============================================================================

func TestAdminHandler_DeleteUser(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("delete_super", true, false)
	anotherSuperuser := suite.createTestUser("delete_super2", true, false)

	defer suite.cleanup(superuser.ID, anotherSuperuser.ID)

	t.Run("superuser can delete regular user", func(t *testing.T) {
		targetUser := suite.createTestUser("delete_target", false, false)

		req := httptest.NewRequest("DELETE", "/api/v1/admin/users/"+targetUser.ID, nil)
		q := req.URL.Query()
		q.Set("id", targetUser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.DeleteUser(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["success"] != true {
			t.Error("Expected success to be true")
		}

		// Verify user was actually deleted
		_, err := suite.userRepo.GetByID(context.Background(), targetUser.ID)
		if err == nil {
			t.Error("Expected user to be deleted")
		}
	})

	t.Run("deleting a group-banned user orphans the ban with an agreeing fingerprint", func(t *testing.T) {
		ctx := context.Background()
		const mfaKey = "01234567890123456789012345678901"
		const jwtSecret = "test_secret_key_at_least_32_characters_long"
		suite.handler.SetBlockedEmailKeySource(mfaKey, jwtSecret)

		targetUser := suite.createTestUser("delete_banned", false, false)
		groupID := "adm-gb-grp-" + targetUser.ID[:8]
		banID := "adm-gb-" + targetUser.ID[:8]
		if _, err := suite.db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, 'Admin Ban Group')", groupID); err != nil {
			t.Fatalf("insert group: %v", err)
		}
		if _, err := suite.db.ExecContext(ctx, "INSERT INTO group_blocked_users (id, group_id, user_id, reason) VALUES (?, ?, ?, 'harassment')", banID, groupID, targetUser.ID); err != nil {
			t.Fatalf("insert ban: %v", err)
		}
		t.Cleanup(func() {
			_, _ = suite.db.ExecContext(ctx, "DELETE FROM group_blocked_users WHERE id = ?", banID)
			_, _ = suite.db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", groupID)
			_, _ = suite.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", targetUser.ID)
		})

		req := httptest.NewRequest("DELETE", "/api/v1/admin/users/"+targetUser.ID, nil)
		q := req.URL.Query()
		q.Set("id", targetUser.ID)
		req.URL.RawQuery = q.Encode()
		claims := &middleware.Claims{UserID: superuser.ID, Email: superuser.Email, IsSuperuser: true}
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
		rec := httptest.NewRecorder()
		suite.handler.DeleteUser(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		if _, err := suite.userRepo.GetByID(ctx, targetUser.ID); err == nil {
			t.Error("Expected users row to be gone")
		}

		var userID, fp, reason sql.NullString
		var orphanedAt sql.NullTime
		if err := suite.db.QueryRowContext(ctx,
			"SELECT user_id, email_fingerprint, reason, orphaned_at FROM group_blocked_users WHERE id = ?", banID).
			Scan(&userID, &fp, &reason, &orphanedAt); err != nil {
			t.Fatalf("ban row should survive: %v", err)
		}
		if userID.Valid || !fp.Valid || !strings.HasPrefix(fp.String, "hmac:") || reason.Valid || !orphanedAt.Valid {
			t.Fatalf("unexpected orphan row: user_id=%v fp=%v reason=%v orphaned_at=%v", userID, fp, reason, orphanedAt)
		}

		// The admin and auth paths must produce the same fingerprint, or
		// admin-orphaned bans would never re-attach.
		authHandler := NewAuthHandler(suite.userRepo, testJWTAuth())
		authHandler.SetBlockedEmailKeySource(mfaKey, jwtSecret)
		normalized, err := services.NormalizeEmail(targetUser.Email)
		if err != nil {
			t.Fatal(err)
		}
		if want := authHandler.blockedEmailFingerprint(normalized); fp.String != want {
			t.Errorf("admin fingerprint %q != auth fingerprint %q", fp.String, want)
		}
	})

	t.Run("cannot delete yourself", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/api/v1/admin/users/"+superuser.ID, nil)
		q := req.URL.Query()
		q.Set("id", superuser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.DeleteUser(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("cannot delete another superuser", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/api/v1/admin/users/"+anotherSuperuser.ID, nil)
		q := req.URL.Query()
		q.Set("id", anotherSuperuser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.DeleteUser(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("returns 404 for non-existent user", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/api/v1/admin/users/nonexistent", nil)
		q := req.URL.Query()
		q.Set("id", "nonexistent")
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.DeleteUser(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d", rec.Code)
		}
	})

	t.Run("non-superuser cannot delete users", func(t *testing.T) {
		regularUser := suite.createTestUser("delete_regular", false, false)
		targetUser := suite.createTestUser("delete_target2", false, false)
		defer suite.cleanup(regularUser.ID, targetUser.ID)

		req := httptest.NewRequest("DELETE", "/api/v1/admin/users/"+targetUser.ID, nil)
		q := req.URL.Query()
		q.Set("id", targetUser.ID)
		req.URL.RawQuery = q.Encode()

		claims := &middleware.Claims{
			UserID:      regularUser.ID,
			Email:       regularUser.Email,
			IsSuperuser: false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.DeleteUser(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})
}

// =============================================================================
// RequireSuperuser Defense-in-Depth Tests
// =============================================================================

func TestAdminHandler_RequireSuperuser_DBRecheck(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	// Create a regular user (not superuser in DB)
	regularUser := suite.createTestUser("recheck_regular", false, false)
	defer suite.cleanup(regularUser.ID)

	t.Run("rejects user with stale superuser claim", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
		// Set claims with IsSuperuser: true (stale claim)
		// but the user is NOT a superuser in the database
		claims := &middleware.Claims{
			UserID:      regularUser.ID,
			Email:       regularUser.Email,
			IsSuperuser: true, // Stale claim — DB says false
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403 (DB re-check), got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects deleted superuser with stale claim", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/users", nil)
		// Use a non-existent user ID — simulates deleted user
		claims := &middleware.Claims{
			UserID:      "nonexistent-superuser-id",
			Email:       "gone@example.com",
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ListUsers(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403 for deleted superuser, got %d", rec.Code)
		}
	})
}

// =============================================================================
// GetAuditLogs Tests
// =============================================================================

func TestAdminHandler_GetAuditLogs(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("audit_super", true, false)
	regularUser := suite.createTestUser("audit_regular", false, false)

	defer suite.cleanup(superuser.ID, regularUser.ID)

	// Seed an audit log entry so we have something to query
	if suite.auditRepo != nil {
		resourceType := "user"
		_ = suite.auditRepo.Log(context.Background(), &superuser.ID, models.AuditActionSuperuserUserSearch, &resourceType, nil, map[string]interface{}{
			"query": "test_audit_query",
		})
	}

	t.Run("superuser can list audit logs", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetAuditLogs(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if _, ok := body["logs"]; !ok {
			t.Error("Expected 'logs' key in response")
		}
		if _, ok := body["total"]; !ok {
			t.Error("Expected 'total' key in response")
		}
	})

	t.Run("non-superuser cannot list audit logs", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs", nil)
		claims := &middleware.Claims{
			UserID:      regularUser.ID,
			Email:       regularUser.Email,
			IsSuperuser: false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetAuditLogs(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})

	t.Run("unauthenticated request returns 401", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs", nil)
		rec := httptest.NewRecorder()
		suite.handler.GetAuditLogs(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("filter by action", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs?action=superuser_user_search", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetAuditLogs(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		logs := body["logs"].([]interface{})
		for _, log := range logs {
			entry := log.(map[string]interface{})
			if entry["action"] != "superuser_user_search" {
				t.Errorf("Expected action 'superuser_user_search', got %v", entry["action"])
			}
		}
	})

	t.Run("pagination defaults", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs?page=0&limit=-1", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetAuditLogs(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// The handler defaults page to 1 and limit to 50 for invalid values
		// We can't easily verify the parsed filter values, but the request should succeed
	})
}

// =============================================================================
// ExportAuditLogs Tests
// =============================================================================

func TestNeutralizeCSVCell(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"equals formula", "=HYPERLINK(...)", "'=HYPERLINK(...)"},
		{"plus formula", "+1+2", "'+1+2"},
		{"minus formula", "-5", "'-5"},
		{"at formula", "@SUM(A1:A10)", "'@SUM(A1:A10)"},
		{"tab", "\tdata", "'\tdata"},
		{"carriage return", "\rdata", "'\rdata"},
		{"normal string", "normal", "normal"},
		{"starts with letter", "equals=sign", "equals=sign"},
		{"empty string", "", ""},
		{"whitespace", " =test", " =test"},
		{"zero", "0", "0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := neutralizeCSVCell(tt.input)
			if result != tt.expected {
				t.Errorf("expected %q, got %q", tt.expected, result)
			}
		})
	}
}

func TestAdminHandler_ExportAuditLogs(t *testing.T) {
	suite := setupAdminTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@admintest.com'")

	superuser := suite.createTestUser("export_super", true, false)
	regularUser := suite.createTestUser("export_regular", false, false)

	defer suite.cleanup(superuser.ID, regularUser.ID)

	// Seed an audit log entry
	if suite.auditRepo != nil {
		_ = suite.auditRepo.Log(context.Background(), &superuser.ID, models.AuditActionSuperuserUserSearch, nil, nil, map[string]interface{}{
			"query": "export_test",
		})
	}

	t.Run("export as JSON (default)", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs/export", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ExportAuditLogs(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		contentType := rec.Header().Get("Content-Type")
		if contentType != "application/json" {
			t.Errorf("Expected Content-Type 'application/json', got '%s'", contentType)
		}

		disposition := rec.Header().Get("Content-Disposition")
		if !strings.HasPrefix(disposition, "attachment; filename=audit_logs_") {
			t.Errorf("Expected Content-Disposition attachment header, got '%s'", disposition)
		}

		var body map[string]interface{}
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("Failed to decode JSON export: %v", err)
		}

		if _, ok := body["logs"]; !ok {
			t.Error("Expected 'logs' key in export")
		}
		if _, ok := body["count"]; !ok {
			t.Error("Expected 'count' key in export")
		}
		if _, ok := body["exported_at"]; !ok {
			t.Error("Expected 'exported_at' key in export")
		}
	})

	t.Run("export as CSV", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs/export?format=csv", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ExportAuditLogs(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		contentType := rec.Header().Get("Content-Type")
		if contentType != "text/csv" {
			t.Errorf("Expected Content-Type 'text/csv', got '%s'", contentType)
		}

		// Verify CSV has a header row
		csvBody := rec.Body.String()
		if !strings.Contains(csvBody, "ID,User ID,Action") {
			t.Error("Expected CSV header row with 'ID,User ID,Action'")
		}
	})

	t.Run("CSV neutralizes formula injection in User-Agent", func(t *testing.T) {
		// Create an audit log with a formula-like User-Agent by directly inserting into the database
		formulaUA := "=HYPERLINK(\"https://evil.com\",\"click\")"
		testID := uuid.New().String()
		detailsJSON, _ := json.Marshal(map[string]interface{}{"query": "test"})
		_, err := suite.db.ExecContext(context.Background(),
			"INSERT INTO audit_log (id, user_id, action, resource_type, resource_id, details, ip_address, user_agent, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			testID, &superuser.ID, models.AuditActionSuperuserUserSearch, nil, nil, detailsJSON, "192.168.1.1", &formulaUA, time.Now(),
		)
		if err != nil {
			t.Fatalf("Failed to insert test audit row: %v", err)
		}
		defer suite.db.ExecContext(context.Background(), "DELETE FROM audit_log WHERE id = ?", testID)

		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs/export?format=csv", nil)
		claims := &middleware.Claims{
			UserID:      superuser.ID,
			Email:       superuser.Email,
			IsSuperuser: true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ExportAuditLogs(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d", rec.Code)
		}

		csvBody := rec.Body.String()
		reader := csv.NewReader(strings.NewReader(csvBody))
		records, err := reader.ReadAll()
		if err != nil {
			t.Fatalf("Failed to parse CSV: %v", err)
		}
		if len(records) < 2 {
			t.Fatal("Expected CSV with header and at least one data row")
		}

		// Find the injected row by ID (column 0) and assert User-Agent column (index 7) is neutralized
		var foundRow []string
		for _, record := range records[1:] { // Skip header
			if len(record) > 0 && record[0] == testID {
				foundRow = record
				break
			}
		}
		if len(foundRow) == 0 {
			t.Fatalf("Could not find injected audit row with ID %s in CSV", testID)
		}
		if len(foundRow) < 8 {
			t.Fatalf("CSV row has fewer than 8 columns, got %d", len(foundRow))
		}
		if !strings.HasPrefix(foundRow[7], "'") {
			t.Errorf("Expected User-Agent column to start with single quote, got: %s", foundRow[7])
		}
	})

	t.Run("non-superuser cannot export", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs/export", nil)
		claims := &middleware.Claims{
			UserID:      regularUser.ID,
			Email:       regularUser.Email,
			IsSuperuser: false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.ExportAuditLogs(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})

	t.Run("unauthenticated request returns 401", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/admin/audit-logs/export", nil)
		rec := httptest.NewRecorder()
		suite.handler.ExportAuditLogs(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})
}
