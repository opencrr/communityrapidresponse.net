package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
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

type verificationTestSuite struct {
	t                *testing.T
	db               *database.DB
	userRepo         *database.UserRepository
	regionRepo       *database.RegionRepository
	verificationRepo *database.VerificationRepository
	postgridService  *mocks.MockPostgridService
	mapboxService    *mocks.MockMapboxService
	handler          *VerificationHandler
}

func setupVerificationTestSuite(t *testing.T) *verificationTestSuite {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	regionRepo := database.NewRegionRepository(db)
	verificationRepo := database.NewVerificationRepository(db)
	postgridService := mocks.NewMockPostgridService()
	mapboxService := mocks.NewMockMapboxService()

	handler := NewVerificationHandler(
		nil,
		verificationRepo,
		userRepo,
		regionRepo,
		postgridService,
		mapboxService,
		nil,
	)

	return &verificationTestSuite{
		t:                t,
		db:               db,
		userRepo:         userRepo,
		regionRepo:       regionRepo,
		verificationRepo: verificationRepo,
		postgridService:  postgridService,
		mapboxService:    mapboxService,
		handler:          handler,
	}
}

// setupVerificationTestSuiteWithDB creates a suite with a handler configured with a real database,
// exercising the transactional region creation path (h.db != nil).
func setupVerificationTestSuiteWithDB(t *testing.T) *verificationTestSuite {
	db := testDB(t)
	userRepo := database.NewUserRepository(db)
	regionRepo := database.NewRegionRepository(db)
	verificationRepo := database.NewVerificationRepository(db)
	postgridService := mocks.NewMockPostgridService()
	mapboxService := mocks.NewMockMapboxService()

	handler := NewVerificationHandler(
		db,
		verificationRepo,
		userRepo,
		regionRepo,
		postgridService,
		mapboxService,
		nil,
	)

	return &verificationTestSuite{
		t:                t,
		db:               db,
		userRepo:         userRepo,
		regionRepo:       regionRepo,
		verificationRepo: verificationRepo,
		postgridService:  postgridService,
		mapboxService:    mapboxService,
		handler:          handler,
	}
}

func (s *verificationTestSuite) createTestUser(username string, tier models.VerificationTier) *models.User {
	user := &models.User{
		Username:         username,
		Email:            username + "@verificationtest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: tier,
	}
	if err := s.userRepo.Create(context.Background(), user); err != nil {
		s.t.Fatalf("Failed to create test user: %v", err)
	}
	return user
}

func (s *verificationTestSuite) createTestRegion(name string, regionType models.RegionType, parentID *string, createdBy string) *models.GeographicRegion {
	region := &models.GeographicRegion{
		ID:             uuid.New().String(),
		Name:           name,
		RegionType:     regionType,
		ParentRegionID: parentID,
		CreatedBy:      &createdBy,
		CreatedAt:      time.Now().UTC(),
	}

	// Create a simple polygon around the default mock coordinates (San Francisco area)
	geoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.7],[-122.3,37.7],[-122.3,37.85],[-122.5,37.85],[-122.5,37.7]]]}`

	query := `
		INSERT INTO geographic_regions (id, name, region_type, parent_region_id, geometry, created_by, created_at)
		VALUES (?, ?, ?, ?, ST_GeomFromGeoJSON(?), ?, ?)
	`
	_, err := s.db.ExecContext(context.Background(), query,
		region.ID, region.Name, region.RegionType, region.ParentRegionID, geoJSON, region.CreatedBy, region.CreatedAt)
	if err != nil {
		s.t.Fatalf("Failed to create test region: %v", err)
	}

	return region
}

func (s *verificationTestSuite) createVerificationRequest(userID, regionID string, code string, status models.VerificationStatus) *models.VerificationRequest {
	req := &models.VerificationRequest{
		ID:                uuid.New().String(),
		UserID:            userID,
		RegionID:          &regionID,
		VerificationCode:  code,
		Status:            status,
		PostgridRequestID: fmt.Sprintf("mock_postcard_%s", code),
		BoundaryType:      "city",
		BoundaryName:      "San Francisco",
		BoundaryState:     "California",
		CreatedAt:         time.Now().UTC(),
		ExpiresAt:         time.Now().UTC().Add(30 * 24 * time.Hour), // 30 days
	}

	query := `
		INSERT INTO verification_requests (id, user_id, region_id, verification_code, status,
			postgrid_request_id, boundary_type, boundary_name, boundary_state, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	_, err := s.db.ExecContext(context.Background(), query,
		req.ID, req.UserID, req.RegionID, req.VerificationCode, req.Status,
		req.PostgridRequestID, req.BoundaryType, req.BoundaryName, req.BoundaryState, req.CreatedAt, req.ExpiresAt)
	if err != nil {
		s.t.Fatalf("Failed to create verification request: %v", err)
	}

	return req
}

func (s *verificationTestSuite) cleanup(userIDs ...string) {
	ctx := context.Background()
	for _, id := range userIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM vouches WHERE voucher_user_id = ? OR vouched_user_id = ?", id, id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM verification_requests WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
	}
}

func (s *verificationTestSuite) cleanupRegions(regionIDs ...string) {
	ctx := context.Background()
	for _, id := range regionIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM vouches WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM verification_requests WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", id)
	}
}

func (s *verificationTestSuite) createTestRegionWithCustomGeometry(name string, regionType models.RegionType, parentID *string, createdBy string, geoJSON string) *models.GeographicRegion {
	region := &models.GeographicRegion{
		ID:             uuid.New().String(),
		Name:           name,
		RegionType:     regionType,
		ParentRegionID: parentID,
		CreatedBy:      &createdBy,
		CreatedAt:      time.Now().UTC(),
	}

	query := `
		INSERT INTO geographic_regions (id, name, region_type, parent_region_id, geometry, created_by, created_at)
		VALUES (?, ?, ?, ?, ST_GeomFromGeoJSON(?), ?, ?)
	`
	_, err := s.db.ExecContext(context.Background(), query,
		region.ID, region.Name, region.RegionType, region.ParentRegionID, geoJSON, region.CreatedBy, region.CreatedAt)
	if err != nil {
		s.t.Fatalf("Failed to create test region: %v", err)
	}

	return region
}

// createNestedRegionHierarchy creates state -> county -> city with nested geometries
func (s *verificationTestSuite) createNestedRegionHierarchy(prefix, createdBy string) (state, county, city *models.GeographicRegion, cleanup func()) {
	stateGeoJSON := `{"type":"Polygon","coordinates":[[[-120.0,38.0],[-114.0,38.0],[-114.0,42.0],[-120.0,42.0],[-120.0,38.0]]]}`
	state = s.createTestRegionWithCustomGeometry(prefix+" State", models.RegionTypeState, nil, createdBy, stateGeoJSON)

	countyGeoJSON := `{"type":"Polygon","coordinates":[[[-118.0,39.0],[-116.0,39.0],[-116.0,41.0],[-118.0,41.0],[-118.0,39.0]]]}`
	county = s.createTestRegionWithCustomGeometry(prefix+" County", models.RegionTypeCounty, &state.ID, createdBy, countyGeoJSON)

	cityGeoJSON := `{"type":"Polygon","coordinates":[[[-117.5,39.5],[-116.5,39.5],[-116.5,40.5],[-117.5,40.5],[-117.5,39.5]]]}`
	city = s.createTestRegionWithCustomGeometry(prefix+" City", models.RegionTypeCity, &county.ID, createdBy, cityGeoJSON)

	cleanup = func() {
		s.cleanupRegions(city.ID)
		s.cleanupRegions(county.ID)
		s.cleanupRegions(state.ID)
	}

	return state, county, city, cleanup
}

// =============================================================================
// Helper function to create a pointer to time.Time
func timePtr(t time.Time) *time.Time {
	return &t
}

// RequestPostcardVerification Tests
// =============================================================================

func TestVerificationHandler_RequestPostcardVerification(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verificationtest.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%Test Region%' OR name LIKE '%San Francisco%'")

	user := suite.createTestUser("verif_user1", models.TierUnverified)
	region := suite.createTestRegion("Test Region City", models.RegionTypeCity, nil, user.ID)

	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)

	t.Run("user without vouch or postcard verification can request postcard", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()

		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
			VouchVerified:    false,
			PostcardVerified: false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201 for unverified user, got %d: %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "vouch_required") {
			t.Errorf("Unexpected vouch_required response: %s", rec.Body.String())
		}

		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", user.ID)
	})

	t.Run("successful postcard verification request", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()

		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		// Vouch-verified user
		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if _, ok := resp["verification_id"]; !ok {
			t.Error("Expected 'verification_id' in response")
		}
		if status, ok := resp["status"].(string); !ok || status != "mailed" {
			t.Errorf("Expected status 'mailed', got %v", resp["status"])
		}
		if _, ok := resp["privacy_notice"]; !ok {
			t.Error("Expected 'privacy_notice' in response")
		}

		// Verify mock services were called
		if len(suite.postgridService.ValidateAddressCalls) != 1 {
			t.Errorf("Expected 1 ValidateAddress call, got %d", len(suite.postgridService.ValidateAddressCalls))
		}
		if len(suite.postgridService.SendPostcardCalls) != 1 {
			t.Errorf("Expected 1 SendPostcard call, got %d", len(suite.postgridService.SendPostcardCalls))
		}
		if len(suite.mapboxService.GeocodeAddressCalls) != 1 {
			t.Errorf("Expected 1 GeocodeAddress call, got %d", len(suite.mapboxService.GeocodeAddressCalls))
		}

		// Clean up verification request
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", user.ID)
	})

	t.Run("unauthenticated request fails", func(t *testing.T) {
		body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("invalid address fails validation", func(t *testing.T) {
		body := map[string]interface{}{
			"address": map[string]string{
				"line1": "123 Main St",
				// Missing required fields
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d", rec.Code)
		}
	})

	t.Run("PO Box address is rejected", func(t *testing.T) {
		suite.postgridService.Reset()

		body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "PO Box 123",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "po_box_not_allowed" {
			t.Errorf("Expected error 'po_box_not_allowed', got %v", resp["error"])
		}
	})

	t.Run("CMRA address is rejected", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.postgridService.DefaultIsCMRA = true

		body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "123 Main St #456",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "cmra_not_allowed" {
			t.Errorf("Expected error 'cmra_not_allowed', got %v", resp["error"])
		}

		suite.postgridService.DefaultIsCMRA = false
	})

	t.Run("non-deliverable address is rejected", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.postgridService.DefaultDeliverable = false

		body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "999 Fake St",
				"city":        "Nowhere",
				"state":       "XX",
				"postal_code": "00000",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "invalid_address" {
			t.Errorf("Expected error 'invalid_address', got %v", resp["error"])
		}

		suite.postgridService.DefaultDeliverable = true
	})

	t.Run("rate limit enforced", func(t *testing.T) {
		rateLimitUser := suite.createTestUser("verif_ratelimit", models.TierUnverified)
		defer suite.cleanup(rateLimitUser.ID)

		// Create 3 verification requests (the limit)
		for i := 0; i < 3; i++ {
			suite.createVerificationRequest(rateLimitUser.ID, region.ID, fmt.Sprintf("code%d", i), models.VerificationStatusMailed)
		}

		suite.postgridService.Reset()
		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           rateLimitUser.ID,
			Email:            rateLimitUser.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Errorf("Expected status 429, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify SendPostcard was NOT called (rate limit should reject before sending)
		if len(suite.postgridService.SendPostcardCalls) != 0 {
			t.Errorf("Expected 0 SendPostcard calls when rate limited, got %d", len(suite.postgridService.SendPostcardCalls))
		}

		// Clean up
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", rateLimitUser.ID)
	})

	t.Run("rate limit with locked check prevents postcard send", func(t *testing.T) {
		// Create a handler with db set so the locked rate-limit check runs
		handlerWithDB := NewVerificationHandler(
			suite.db,
			suite.verificationRepo,
			suite.userRepo,
			suite.regionRepo,
			suite.postgridService,
			suite.mapboxService,
			nil,
		)

		rateLimitUser := suite.createTestUser("verif_ratelimit_locked", models.TierUnverified)
		defer suite.cleanup(rateLimitUser.ID)

		// Create 3 verification requests (the limit)
		for i := 0; i < 3; i++ {
			suite.createVerificationRequest(rateLimitUser.ID, region.ID, fmt.Sprintf("locked_code%d", i), models.VerificationStatusMailed)
		}

		suite.postgridService.Reset()
		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           rateLimitUser.ID,
			Email:            rateLimitUser.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		handlerWithDB.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Errorf("Expected status 429, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify SendPostcard was NOT called (locked rate limit should reject before sending)
		if len(suite.postgridService.SendPostcardCalls) != 0 {
			t.Errorf("Expected 0 SendPostcard calls when rate limited, got %d", len(suite.postgridService.SendPostcardCalls))
		}

		// Clean up
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", rateLimitUser.ID)
	})

	t.Run("postgrid service failure handled", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.postgridService.ShouldFail = true

		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadGateway {
			t.Errorf("Expected status 502, got %d: %s", rec.Code, rec.Body.String())
		}

		suite.postgridService.ShouldFail = false
	})

	t.Run("send postcard failure cleans up reserved row", func(t *testing.T) {
		// Use a handler with db so the atomic insert runs
		handlerWithDB := NewVerificationHandler(
			suite.db,
			suite.verificationRepo,
			suite.userRepo,
			suite.regionRepo,
			suite.postgridService,
			suite.mapboxService,
			nil,
		)

		sendFailUser := suite.createTestUser("verif_sendfail", models.TierUnverified)
		defer suite.cleanup(sendFailUser.ID)

		suite.postgridService.Reset()
		// Only fail SendPostcard, not ValidateAddress
		defer func() { suite.postgridService.SendPostcardFunc = nil }()
		suite.postgridService.SendPostcardFunc = func(ctx context.Context, address *models.Address, verificationCode, postcardRef string) (string, error) {
			return "", fmt.Errorf("mock send postcard error")
		}

		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           sendFailUser.ID,
			Email:            sendFailUser.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		handlerWithDB.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadGateway {
			t.Errorf("Expected status 502, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify the reserved row was cleaned up
		var count int
		err := suite.db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM verification_requests WHERE user_id = ?", sendFailUser.ID).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to query verification_requests: %v", err)
		}
		if count != 0 {
			t.Errorf("Expected 0 verification_requests after SendPostcard failure cleanup, got %d", count)
		}

		// Clean up (defensive, in case the delete failed)
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", sendFailUser.ID)
	})

	t.Run("address outside region rejected", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()
		// Set mock coordinates that are outside the test region
		suite.mapboxService.DefaultLatitude = 40.7128 // New York
		suite.mapboxService.DefaultLongitude = -74.006

		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Broadway",
				"city":        "New York",
				"state":       "NY",
				"postal_code": "10001",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "address_outside_region" {
			t.Errorf("Expected error 'address_outside_region', got %v", resp["error"])
		}

		// Reset mock coordinates
		suite.mapboxService.DefaultLatitude = 37.7749
		suite.mapboxService.DefaultLongitude = -122.4194
	})
}

// =============================================================================
// VerifyCode Tests
// =============================================================================

func TestVerificationHandler_VerifyCode(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verificationtest.com'")

	user := suite.createTestUser("verif_code_user", models.TierUnverified)
	region := suite.createTestRegion("Test Region For Verify", models.RegionTypeCity, nil, user.ID)

	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)

	t.Run("successful code verification", func(t *testing.T) {
		verificationCode := "abc12345"
		verReq := suite.createVerificationRequest(user.ID, region.ID, verificationCode, models.VerificationStatusMailed)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		body := map[string]interface{}{
			"verification_code": verificationCode,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if success, ok := resp["success"].(bool); !ok || !success {
			t.Error("Expected success: true")
		}

		// Verify user tier was updated
		updatedUser, _ := suite.userRepo.GetByID(context.Background(), user.ID)
		if updatedUser.VerificationTier != models.TierPostcard {
			t.Errorf("Expected user tier %d, got %d", models.TierPostcard, updatedUser.VerificationTier)
		}

		// Reset user tier for other tests
		_, _ = suite.db.ExecContext(context.Background(), "UPDATE users SET verification_tier = ? WHERE id = ?", models.TierUnverified, user.ID)
	})

	t.Run("unauthenticated request fails", func(t *testing.T) {
		body := map[string]interface{}{
			"verification_code": "abc12345",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})

	t.Run("invalid code fails", func(t *testing.T) {
		body := map[string]interface{}{
			"verification_code": "invalid_code_xyz",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d", rec.Code)
		}
	})

	t.Run("code belonging to different user fails", func(t *testing.T) {
		otherUser := suite.createTestUser("verif_other_user", models.TierUnverified)
		defer suite.cleanup(otherUser.ID)

		verificationCode := "other123"
		verReq := suite.createVerificationRequest(otherUser.ID, region.ID, verificationCode, models.VerificationStatusMailed)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		body := map[string]interface{}{
			"verification_code": verificationCode,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		// Using the original user's claims to try verifying the other user's code
		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("expired code fails", func(t *testing.T) {
		verificationCode := "expired1"
		verReq := &models.VerificationRequest{
			ID:                uuid.New().String(),
			UserID:            user.ID,
			RegionID:          &region.ID,
			VerificationCode:  verificationCode,
			Status:            models.VerificationStatusMailed,
			PostgridRequestID: fmt.Sprintf("mock_postcard_%s", verificationCode),
			BoundaryType:      "city",
			BoundaryName:      "San Francisco",
			BoundaryState:     "California",
			CreatedAt:         time.Now().UTC().Add(-(30*24+1) * time.Hour), // 30 days and 1 hour ago
			ExpiresAt:         time.Now().UTC().Add(-1 * time.Hour),         // Expires 1 hour ago
		}

		query := `
			INSERT INTO verification_requests (id, user_id, region_id, verification_code, status,
				postgrid_request_id, boundary_type, boundary_name, boundary_state, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`
		_, _ = suite.db.ExecContext(context.Background(), query,
			verReq.ID, verReq.UserID, verReq.RegionID, verReq.VerificationCode, verReq.Status,
			verReq.PostgridRequestID, verReq.BoundaryType, verReq.BoundaryName, verReq.BoundaryState, verReq.CreatedAt, verReq.ExpiresAt)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		body := map[string]interface{}{
			"verification_code": verificationCode,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusGone {
			t.Errorf("Expected status 410, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("already verified code fails", func(t *testing.T) {
		verificationCode := "alreadyv"
		verReq := suite.createVerificationRequest(user.ID, region.ID, verificationCode, models.VerificationStatusVerified)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		body := map[string]interface{}{
			"verification_code": verificationCode,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusConflict {
			t.Errorf("Expected status 409, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("missing code fails", func(t *testing.T) {
		body := map[string]interface{}{
			"verification_code": "",
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// TestVerificationHandler_VerifyCode_WithDB tests VerifyCode with database transactions
// and verifies that verified requests are retained with postgrid_request_id NULL
func TestVerificationHandler_VerifyCode_WithDB(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verificationtest-db.com'")

	user := suite.createTestUser("verif_code_db_user", models.TierUnverified)
	region := suite.createTestRegion("Test Region WithDB", models.RegionTypeCity, nil, user.ID)

	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)

	t.Run("verified request is retained with NULL postgrid_request_id", func(t *testing.T) {
		verificationCode := "dbtest001"
		verReq := suite.createVerificationRequest(user.ID, region.ID, verificationCode, models.VerificationStatusMailed)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		body := map[string]interface{}{
			"verification_code": verificationCode,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify the row is still there but status is 'verified' and postgrid_request_id is NULL
		var verifiedStatus string
		var postgridID sql.NullString
		err := suite.db.QueryRowContext(context.Background(),
			"SELECT status, postgrid_request_id FROM verification_requests WHERE id = ?", verReq.ID).Scan(&verifiedStatus, &postgridID)
		if err != nil {
			t.Fatalf("Failed to query verification request: %v", err)
		}

		if verifiedStatus != string(models.VerificationStatusVerified) {
			t.Errorf("Expected status 'verified', got %s", verifiedStatus)
		}

		if postgridID.Valid {
			t.Errorf("Expected postgrid_request_id to be NULL, got %s", postgridID.String)
		}

		// Verify CountRecentByUser still counts it
		count, err := suite.verificationRepo.CountRecentByUser(context.Background(), user.ID, 30)
		if err != nil {
			t.Fatalf("Failed to count recent requests: %v", err)
		}
		if count != 1 {
			t.Errorf("Expected CountRecentByUser to return 1, got %d", count)
		}

		// Verify GetByCode reads postgrid_request_id as empty string
		retrieved, err := suite.verificationRepo.GetByCode(context.Background(), verificationCode)
		if err != nil {
			t.Fatalf("Failed to get verification request by code: %v", err)
		}
		postgridVal, ok := retrieved.PostgridRequestID.(string)
		if !ok {
			t.Errorf("Expected postgrid_request_id to be a string, got %T", retrieved.PostgridRequestID)
		}
		if postgridVal != "" {
			t.Errorf("Expected postgrid_request_id to be empty string, got %q", postgridVal)
		}

		// Verify owner reusing the code gets 409
		retryBody := map[string]interface{}{
			"verification_code": verificationCode,
		}
		retryBytes, _ := json.Marshal(retryBody)

		retryReq := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(retryBytes))
		retryReq.Header.Set("Content-Type", "application/json")
		retryReq = retryReq.WithContext(middleware.ContextWithUser(retryReq.Context(), claims))

		retryRec := httptest.NewRecorder()
		suite.handler.VerifyCode(retryRec, retryReq)

		if retryRec.Code != http.StatusConflict {
			t.Errorf("Expected status 409, got %d: %s", retryRec.Code, retryRec.Body.String())
		}
	})

	t.Run("user with three verified requests in 30 days gets 429 on fourth", func(t *testing.T) {
		limitUser := suite.createTestUser("limit_test_user", models.TierUnverified)
		defer suite.cleanup(limitUser.ID)

		// Create three verified requests from the last 30 days
		for i := 0; i < 3; i++ {
			code := fmt.Sprintf("limit%d", i)
			req := suite.createVerificationRequest(limitUser.ID, region.ID, code, models.VerificationStatusVerified)
			// Mark as verified by setting status directly
			_, _ = suite.db.ExecContext(context.Background(),
				"UPDATE verification_requests SET status = 'verified', postgrid_request_id = NULL WHERE id = ?", req.ID)
			defer func(id string) {
				_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", id)
			}(req.ID)
		}

		// Now try to create a fourth postcard request (should fail with rate limit)
		body := map[string]interface{}{
			"address": map[string]interface{}{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "California",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           limitUser.ID,
			Email:            limitUser.Email + "@test.com",
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Errorf("Expected status 429, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify no postcard was sent
		if len(suite.postgridService.SendPostcardCalls) > 0 {
			t.Error("Expected no postcard to be sent due to rate limit")
		}
	})
}

// TestVerificationRepository_UpdatePostgridRequestID tests the UpdatePostgridRequestID behavior
func TestVerificationRepository_UpdatePostgridRequestID(t *testing.T) {
	if os.Getenv("TEST_DB_HOST") == "" {
		t.Skip("TEST_DB_HOST not set, skipping database tests")
	}

	db := testDB(t)
	verificationRepo := database.NewVerificationRepository(db)
	userRepo := database.NewUserRepository(db)

	user := &models.User{
		Username:         "update_pgrid_user",
		Email:            "update_pgrid@test.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierUnverified,
	}
	if err := userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", user.ID)
	}()

	t.Run("UpdatePostgridRequestID on mailed row sets ID", func(t *testing.T) {
		req := &models.VerificationRequest{
			ID:                uuid.New().String(),
			UserID:            user.ID,
			VerificationCode:  "mailtest1",
			Status:            models.VerificationStatusMailed,
			PostgridRequestID: "pending",
			BoundaryType:      "city",
			BoundaryName:      "Test City",
			BoundaryState:     "Test State",
			CreatedAt:         time.Now().UTC(),
			ExpiresAt:         time.Now().UTC().Add(30 * 24 * time.Hour),
		}

		query := `
			INSERT INTO verification_requests (id, user_id, verification_code, status, postgrid_request_id,
				boundary_type, boundary_name, boundary_state, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`
		_, err := db.ExecContext(context.Background(), query,
			req.ID, req.UserID, req.VerificationCode, req.Status, req.PostgridRequestID,
			req.BoundaryType, req.BoundaryName, req.BoundaryState, req.CreatedAt, req.ExpiresAt)
		if err != nil {
			t.Fatalf("Failed to create verification request: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", req.ID)
		}()

		// Update postgrid request ID
		if err := verificationRepo.UpdatePostgridRequestID(context.Background(), req.ID, "mock_postcard_123"); err != nil {
			t.Fatalf("Failed to update postgrid request ID: %v", err)
		}

		// Verify it was updated
		var newID sql.NullString
		err = db.QueryRowContext(context.Background(),
			"SELECT postgrid_request_id FROM verification_requests WHERE id = ?", req.ID).Scan(&newID)
		if err != nil {
			t.Fatalf("Failed to query verification request: %v", err)
		}

		if !newID.Valid || newID.String != "mock_postcard_123" {
			t.Errorf("Expected postgrid_request_id to be 'mock_postcard_123', got %v", newID)
		}
	})

	t.Run("UpdatePostgridRequestID on verified row leaves ID NULL", func(t *testing.T) {
		req := &models.VerificationRequest{
			ID:                uuid.New().String(),
			UserID:            user.ID,
			VerificationCode:  "veriftest1",
			Status:            models.VerificationStatusVerified,
			PostgridRequestID: "pending",
			BoundaryType:      "city",
			BoundaryName:      "Test City",
			BoundaryState:     "Test State",
			CreatedAt:         time.Now().UTC(),
			ExpiresAt:         time.Now().UTC().Add(30 * 24 * time.Hour),
			VerifiedAt:        timePtr(time.Now().UTC()),
		}

		query := `
			INSERT INTO verification_requests (id, user_id, verification_code, status, postgrid_request_id,
				boundary_type, boundary_name, boundary_state, created_at, expires_at, verified_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`
		_, err := db.ExecContext(context.Background(), query,
			req.ID, req.UserID, req.VerificationCode, req.Status, nil,
			req.BoundaryType, req.BoundaryName, req.BoundaryState, req.CreatedAt, req.ExpiresAt, req.VerifiedAt)
		if err != nil {
			t.Fatalf("Failed to create verification request: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", req.ID)
		}()

		// Try to update postgrid request ID on verified row (should be skipped)
		if err := verificationRepo.UpdatePostgridRequestID(context.Background(), req.ID, "mock_postcard_should_not_set"); err != nil {
			t.Fatalf("Failed to update postgrid request ID: %v", err)
		}

		// Verify it was NOT updated (should still be NULL)
		var newID sql.NullString
		err = db.QueryRowContext(context.Background(),
			"SELECT postgrid_request_id FROM verification_requests WHERE id = ?", req.ID).Scan(&newID)
		if err != nil {
			t.Fatalf("Failed to query verification request: %v", err)
		}

		if newID.Valid {
			t.Errorf("Expected postgrid_request_id to remain NULL on verified row, got %s", newID.String)
		}
	})
}

// TestVerificationRepository_DeleteOlderThan tests the DeleteOlderThan method
func TestVerificationRepository_DeleteOlderThan(t *testing.T) {
	if os.Getenv("TEST_DB_HOST") == "" {
		t.Skip("TEST_DB_HOST not set, skipping database tests")
	}

	db := testDB(t)
	verificationRepo := database.NewVerificationRepository(db)
	userRepo := database.NewUserRepository(db)

	user := &models.User{
		Username:         "delete_old_user",
		Email:            "delete_old@test.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierUnverified,
	}
	if err := userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", user.ID)
		_, _ = db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", user.ID)
	}()

	t.Run("deletes requests older than specified age", func(t *testing.T) {
		oldReq := &models.VerificationRequest{
			ID:                uuid.New().String(),
			UserID:            user.ID,
			VerificationCode:  "oldcode1",
			Status:            models.VerificationStatusMailed,
			PostgridRequestID: "mock_old",
			BoundaryType:      "city",
			BoundaryName:      "Test City",
			BoundaryState:     "Test State",
			ExpiresAt:         time.Now().UTC().Add(30 * 24 * time.Hour),
		}
		oldReq.CreatedAt = time.Now().UTC().Add(-(32 * 24 * time.Hour)) // 32 days ago

		query := `
			INSERT INTO verification_requests (id, user_id, verification_code, status, postgrid_request_id,
				boundary_type, boundary_name, boundary_state, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`
		_, _ = db.ExecContext(context.Background(), query,
			oldReq.ID, oldReq.UserID, oldReq.VerificationCode, oldReq.Status, oldReq.PostgridRequestID,
			oldReq.BoundaryType, oldReq.BoundaryName, oldReq.BoundaryState, oldReq.CreatedAt, oldReq.ExpiresAt)

		recentReq := &models.VerificationRequest{
			ID:                uuid.New().String(),
			UserID:            user.ID,
			VerificationCode:  "recentcode1",
			Status:            models.VerificationStatusMailed,
			PostgridRequestID: "mock_recent",
			BoundaryType:      "city",
			BoundaryName:      "Test City",
			BoundaryState:     "Test State",
			CreatedAt:         time.Now().UTC().Add(-(29 * 24 * time.Hour)), // 29 days ago
			ExpiresAt:         time.Now().UTC().Add(1 * 24 * time.Hour),
		}

		_, _ = db.ExecContext(context.Background(), query,
			recentReq.ID, recentReq.UserID, recentReq.VerificationCode, recentReq.Status, recentReq.PostgridRequestID,
			recentReq.BoundaryType, recentReq.BoundaryName, recentReq.BoundaryState, recentReq.CreatedAt, recentReq.ExpiresAt)

		defer func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", user.ID)
		}()

		// Delete requests older than 31 days
		deleted, err := verificationRepo.DeleteOlderThan(context.Background(), 31*24*time.Hour)
		if err != nil {
			t.Fatalf("Failed to delete old requests: %v", err)
		}

		if deleted != 1 {
			t.Errorf("Expected 1 deleted request, got %d", deleted)
		}

		// Verify old request is gone
		_, err = verificationRepo.GetByCode(context.Background(), "oldcode1")
		if err != database.ErrVerificationNotFound {
			t.Errorf("Expected old request to be deleted, but it still exists")
		}

		// Verify recent request is still there with ID unchanged
		req, err := verificationRepo.GetByCode(context.Background(), "recentcode1")
		if err != nil {
			t.Fatalf("Failed to get recent request: %v", err)
		}

		if req.PostgridRequestID != "mock_recent" {
			t.Errorf("Expected postgrid_request_id to be unchanged, got %v", req.PostgridRequestID)
		}
	})
}

// TestPasswordResetRepository_CleanupExpired tests the CleanupExpired method
func TestPasswordResetRepository_CleanupExpired(t *testing.T) {
	if os.Getenv("TEST_DB_HOST") == "" {
		t.Skip("TEST_DB_HOST not set, skipping database tests")
	}

	db := testDB(t)
	passwordResetRepo := database.NewPasswordResetRepository(db)
	userRepo := database.NewUserRepository(db)

	user := &models.User{
		Username:         "reset_cleanup_user",
		Email:            "reset_cleanup@test.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierUnverified,
	}
	if err := userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", user.ID)
		_, _ = db.ExecContext(context.Background(), "DELETE FROM password_reset_tokens WHERE user_id = ?", user.ID)
	}()

	t.Run("deletes expired and used tokens older than 24 hours", func(t *testing.T) {
		now := time.Now().UTC()

		// Token expired 25 hours ago (should be deleted)
		expiredToken, _ := passwordResetRepo.Create(context.Background(), user.ID, "expired_hash", now.Add(-(25*time.Hour)))
		_, _ = db.ExecContext(context.Background(),
			"UPDATE password_reset_tokens SET created_at = ? WHERE id = ?", now.Add(-(25*time.Hour)), expiredToken.ID)

		// Token used 25 hours ago with future expires_at (should be deleted)
		usedOldToken, _ := passwordResetRepo.Create(context.Background(), user.ID, "used_old_hash", now.Add(24*time.Hour))
		usedTime := now.Add(-(25 * time.Hour))
		_, _ = db.ExecContext(context.Background(),
			"UPDATE password_reset_tokens SET used_at = ? WHERE id = ?", usedTime, usedOldToken.ID)

		// Token expires in 30 minutes (should be kept)
		futureToken, _ := passwordResetRepo.Create(context.Background(), user.ID, "future_hash", now.Add(30*time.Minute))

		// Token used 1 hour ago with future expires_at (should be kept)
		usedRecentToken, _ := passwordResetRepo.Create(context.Background(), user.ID, "used_recent_hash", now.Add(24*time.Hour))
		recentUsedTime := now.Add(-(1 * time.Hour))
		_, _ = db.ExecContext(context.Background(),
			"UPDATE password_reset_tokens SET used_at = ? WHERE id = ?", recentUsedTime, usedRecentToken.ID)

		defer func() {
			_, _ = db.ExecContext(context.Background(), "DELETE FROM password_reset_tokens WHERE user_id = ?", user.ID)
		}()

		// Run cleanup
		deleted, err := passwordResetRepo.CleanupExpired(context.Background())
		if err != nil {
			t.Fatalf("Failed to cleanup expired tokens: %v", err)
		}

		if deleted < 2 {
			t.Errorf("Expected at least 2 deleted tokens, got %d", deleted)
		}

		// Verify old tokens are deleted
		_, err = passwordResetRepo.GetByTokenHash(context.Background(), "expired_hash")
		if err != database.ErrResetTokenExpired && err != database.ErrResetTokenNotFound {
			t.Errorf("Expected expired_hash to be deleted or expired, got error: %v", err)
		}

		_, err = passwordResetRepo.GetByTokenHash(context.Background(), "used_old_hash")
		if err != database.ErrResetTokenUsed && err != database.ErrResetTokenNotFound {
			t.Errorf("Expected used_old_hash to be deleted or marked used, got error: %v", err)
		}

		// Verify recent tokens still exist by attempting to claim them
		if err := passwordResetRepo.ClaimToken(context.Background(), futureToken.ID); err != nil {
			t.Errorf("Expected futureToken to still exist and be claimable, got error: %v", err)
		}

		// Verify the used recent token was not deleted by checking used_at is still set
		var usedAt sql.NullTime
		err = db.QueryRowContext(context.Background(),
			"SELECT used_at FROM password_reset_tokens WHERE id = ?", usedRecentToken.ID).Scan(&usedAt)
		if err != nil {
			t.Errorf("Expected usedRecentToken to still exist, got error: %v", err)
		}
	})
}

// =============================================================================
// Vouch Tests
// =============================================================================

func TestVerificationHandler_GetStatus(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verificationtest.com'")

	user := suite.createTestUser("get_status_user", models.TierUnverified)
	region := suite.createTestRegion("Test GetStatus Region", models.RegionTypeCity, nil, user.ID)

	defer suite.cleanup(user.ID)
	defer suite.cleanupRegions(region.ID)

	t.Run("get status with no pending request", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/verification/status", nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetStatus(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if tier, ok := resp["verification_tier"].(float64); !ok || int(tier) != int(models.TierUnverified) {
			t.Errorf("Expected verification_tier = %d, got %v", models.TierUnverified, resp["verification_tier"])
		}
		if pending, ok := resp["pending_request"].(bool); !ok || pending {
			t.Errorf("Expected pending_request = false, got %v", resp["pending_request"])
		}
	})

	t.Run("get status with pending request", func(t *testing.T) {
		verReq := suite.createVerificationRequest(user.ID, region.ID, "pending12", models.VerificationStatusMailed)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		req := httptest.NewRequest("GET", "/api/v1/verification/status", nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetStatus(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if pending, ok := resp["pending_request"].(bool); !ok || !pending {
			t.Errorf("Expected pending_request = true, got %v", resp["pending_request"])
		}
		if _, ok := resp["request_id"]; !ok {
			t.Error("Expected 'request_id' in response")
		}
		if _, ok := resp["request_expires_at"]; !ok {
			t.Error("Expected 'request_expires_at' in response")
		}
	})

	t.Run("get status for verified user", func(t *testing.T) {
		verifiedUser := suite.createTestUser("status_verified", models.TierPostcard)
		defer suite.cleanup(verifiedUser.ID)

		req := httptest.NewRequest("GET", "/api/v1/verification/status", nil)

		claims := &middleware.Claims{
			UserID:           verifiedUser.ID,
			Email:            verifiedUser.Email,
			VerificationTier: models.TierPostcard,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetStatus(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		if tier, ok := resp["verification_tier"].(float64); !ok || int(tier) != int(models.TierPostcard) {
			t.Errorf("Expected verification_tier = %d, got %v", models.TierPostcard, resp["verification_tier"])
		}
	})

	t.Run("unauthenticated request fails", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/verification/status", nil)

		rec := httptest.NewRecorder()
		suite.handler.GetStatus(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d", rec.Code)
		}
	})
}

// =============================================================================
// RequestVouchVerification Tests
// =============================================================================

func TestVerificationHandler_PostcardVerification_RegionAssignment(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@postcardregiontest.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%PostcardRegion%'")

	t.Run("user is added to most specific region (city) on postcard verification", func(t *testing.T) {
		user := &models.User{
			Username:         "postcard_region_user",
			Email:            "postcard_region_user@postcardregiontest.com",
			PasswordHash:     "$2a$12$test.hash.for.testing.only",
			VerificationTier: models.TierUnverified,
		}
		if err := suite.userRepo.Create(context.Background(), user); err != nil {
			t.Fatalf("Failed to create test user: %v", err)
		}
		defer suite.cleanup(user.ID)

		// Create nested region hierarchy (state -> county -> city)
		state, county, city, cleanupHierarchy := suite.createNestedRegionHierarchy("PostcardRegion", user.ID)
		defer cleanupHierarchy()

		// Reset mock services and set coordinates that fall within all three test regions
		suite.postgridService.Reset()
		suite.mapboxService.Reset()
		// Set mock coordinates to 40.0, -117.0 (within our test city polygon in Nevada area)
		suite.mapboxService.DefaultLatitude = 40.0
		suite.mapboxService.DefaultLongitude = -117.0

		// Step 1: Request postcard verification (no region_id - let it auto-detect)
		reqBody := map[string]interface{}{
			"address": map[string]string{
				"line1":       "123 Market St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(reqBody)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var postcardResp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&postcardResp)

		// Verify the region associated with verification is the city (most specific)
		regionInfo, ok := postcardResp["region"].(map[string]interface{})
		if !ok {
			t.Fatal("Expected 'region' in response")
		}
		if regionInfo["id"] != city.ID {
			t.Errorf("Expected region to be city (ID: %s), got %v", city.ID, regionInfo["id"])
		}

		// Get the verification code from the mock postcard service
		if len(suite.postgridService.SendPostcardCalls) == 0 {
			t.Fatal("Expected SendPostcard to be called")
		}
		verificationCode := suite.postgridService.SendPostcardCalls[0].VerificationCode

		// Step 2: Verify the code
		verifyBody := map[string]interface{}{
			"verification_code": verificationCode,
		}
		verifyBytes, _ := json.Marshal(verifyBody)

		verifyReq := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(verifyBytes))
		verifyReq.Header.Set("Content-Type", "application/json")
		verifyReq = verifyReq.WithContext(middleware.ContextWithUser(verifyReq.Context(), claims))

		verifyRec := httptest.NewRecorder()
		suite.handler.VerifyCode(verifyRec, verifyReq)

		if verifyRec.Code != http.StatusOK {
			t.Fatalf("Expected verify status 200, got %d: %s", verifyRec.Code, verifyRec.Body.String())
		}

		// Step 3: Verify user was added to the city region (not state or county)
		var userRegionID string
		err := suite.db.QueryRowContext(context.Background(),
			"SELECT region_id FROM user_regions WHERE user_id = ?", user.ID).Scan(&userRegionID)
		if err != nil {
			t.Fatalf("Failed to query user_regions: %v", err)
		}

		if userRegionID != city.ID {
			t.Errorf("User was added to wrong region. Expected city ID %s, got %s", city.ID, userRegionID)

			// Provide additional context for debugging
			switch userRegionID {
			case state.ID:
				t.Error("User was incorrectly added to STATE region instead of CITY")
			case county.ID:
				t.Error("User was incorrectly added to COUNTY region instead of CITY")
			}
		}

		// Also verify the user is NOT directly added to state or county
		var count int
		err = suite.db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM user_regions WHERE user_id = ?", user.ID).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count user_regions: %v", err)
		}

		if count != 1 {
			t.Errorf("User should only be in 1 region (city), but found %d user_region entries", count)
		}
	})

	t.Run("GetRegionsContainingPoint returns regions ordered from most to least specific", func(t *testing.T) {
		user := &models.User{
			Username:         "region_order_user",
			Email:            "region_order_user@postcardregiontest.com",
			PasswordHash:     "$2a$12$test.hash.for.testing.only",
			VerificationTier: models.TierUnverified,
		}
		if err := suite.userRepo.Create(context.Background(), user); err != nil {
			t.Fatalf("Failed to create test user: %v", err)
		}
		defer suite.cleanup(user.ID)

		// Create nested hierarchy with a unique prefix
		state, county, city, cleanupHierarchy := suite.createNestedRegionHierarchy("OrderTest", user.ID)
		defer cleanupHierarchy()

		// Query regions containing the test coordinates
		lat := 40.0 // Within all three nested test regions (rural Nevada)
		lng := -117.0

		regions, err := suite.regionRepo.GetRegionsContainingPoint(context.Background(), lat, lng)
		if err != nil {
			t.Fatalf("GetRegionsContainingPoint failed: %v", err)
		}

		// Filter to only our test regions
		var testRegions []models.RegionSummary
		testRegionIDs := map[string]bool{state.ID: true, county.ID: true, city.ID: true}
		for _, r := range regions {
			if testRegionIDs[r.ID] {
				testRegions = append(testRegions, r)
			}
		}

		if len(testRegions) < 3 {
			t.Fatalf("Expected at least 3 test regions containing point, got %d", len(testRegions))
		}

		// Verify ordering: city (most specific) should be first, then county, then state
		if testRegions[0].ID != city.ID {
			t.Errorf("First region should be city (ID: %s), got %s (type: %s)", city.ID, testRegions[0].ID, testRegions[0].RegionType)
		}
		if testRegions[1].ID != county.ID {
			t.Errorf("Second region should be county (ID: %s), got %s (type: %s)", county.ID, testRegions[1].ID, testRegions[1].RegionType)
		}
		if testRegions[2].ID != state.ID {
			t.Errorf("Third region should be state (ID: %s), got %s (type: %s)", state.ID, testRegions[2].ID, testRegions[2].RegionType)
		}
	})

	t.Run("verification with specified region_id uses that region", func(t *testing.T) {
		user := &models.User{
			Username:         "specified_region_user",
			Email:            "specified_region_user@postcardregiontest.com",
			PasswordHash:     "$2a$12$test.hash.for.testing.only",
			VerificationTier: models.TierUnverified,
		}
		if err := suite.userRepo.Create(context.Background(), user); err != nil {
			t.Fatalf("Failed to create test user: %v", err)
		}
		defer suite.cleanup(user.ID)

		// Create a simple city region for this test (unique area - rural Arizona)
		// Contains test point 35.0, -111.5
		cityGeoJSON := `{"type":"Polygon","coordinates":[[[-112.0,34.5],[-111.0,34.5],[-111.0,35.5],[-112.0,35.5],[-112.0,34.5]]]}`
		city := suite.createTestRegionWithCustomGeometry("SpecifiedCity", models.RegionTypeCity, nil, user.ID, cityGeoJSON)
		defer suite.cleanupRegions(city.ID)

		suite.postgridService.Reset()
		suite.mapboxService.Reset()
		// Set coordinates within the test city polygon
		suite.mapboxService.DefaultLatitude = 35.0
		suite.mapboxService.DefaultLongitude = -111.5

		// Request verification with specific region_id
		reqBody := map[string]interface{}{
			"region_id": city.ID,
			"address": map[string]string{
				"line1":       "456 Market St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(reqBody)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var postcardResp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&postcardResp)

		// Verify the specified region is used
		regionInfo, ok := postcardResp["region"].(map[string]interface{})
		if !ok {
			t.Fatal("Expected 'region' in response")
		}
		if regionInfo["id"] != city.ID {
			t.Errorf("Expected specified region ID %s, got %v", city.ID, regionInfo["id"])
		}

		// Verify and check user is added to specified region
		verificationCode := suite.postgridService.SendPostcardCalls[0].VerificationCode

		verifyBody := map[string]interface{}{
			"verification_code": verificationCode,
		}
		verifyBytes, _ := json.Marshal(verifyBody)

		verifyReq := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(verifyBytes))
		verifyReq.Header.Set("Content-Type", "application/json")
		verifyReq = verifyReq.WithContext(middleware.ContextWithUser(verifyReq.Context(), claims))

		verifyRec := httptest.NewRecorder()
		suite.handler.VerifyCode(verifyRec, verifyReq)

		if verifyRec.Code != http.StatusOK {
			t.Fatalf("Expected verify status 200, got %d: %s", verifyRec.Code, verifyRec.Body.String())
		}

		var userRegionID string
		err := suite.db.QueryRowContext(context.Background(),
			"SELECT region_id FROM user_regions WHERE user_id = ?", user.ID).Scan(&userRegionID)
		if err != nil {
			t.Fatalf("Failed to query user_regions: %v", err)
		}

		if userRegionID != city.ID {
			t.Errorf("User should be added to specified region %s, got %s", city.ID, userRegionID)
		}
	})

	t.Run("creates city region when only state/county exist", func(t *testing.T) {
		// This tests the fix for the bug where a user was assigned to state/county
		// when the address coordinates fell outside any existing city polygon
		user := &models.User{
			Username:         "state_only_user",
			Email:            "state_only_user@postcardregiontest.com",
			PasswordHash:     "$2a$12$test.hash.for.testing.only",
			VerificationTier: models.TierUnverified,
		}
		if err := suite.userRepo.Create(context.Background(), user); err != nil {
			t.Fatalf("Failed to create test user: %v", err)
		}
		defer suite.cleanup(user.ID)

		// Create ONLY state and county regions (no city) at unique coordinates
		// Rural Idaho area: 44.0, -115.0
		stateGeoJSON := `{"type":"Polygon","coordinates":[[[-116.0,43.5],[-114.0,43.5],[-114.0,44.5],[-116.0,44.5],[-116.0,43.5]]]}`
		state := suite.createTestRegionWithCustomGeometry("StateOnly_Idaho", models.RegionTypeState, nil, user.ID, stateGeoJSON)
		defer suite.cleanupRegions(state.ID)

		countyGeoJSON := `{"type":"Polygon","coordinates":[[[-115.5,43.75],[-114.5,43.75],[-114.5,44.25],[-115.5,44.25],[-115.5,43.75]]]}`
		county := suite.createTestRegionWithCustomGeometry("StateOnly_County", models.RegionTypeCounty, &state.ID, user.ID, countyGeoJSON)
		defer suite.cleanupRegions(county.ID)

		// Note: No city region is created - coordinates 44.0, -115.0 are only in state/county

		suite.postgridService.Reset()
		suite.mapboxService.Reset()
		// Set coordinates within the state/county but no city
		suite.mapboxService.DefaultLatitude = 44.0
		suite.mapboxService.DefaultLongitude = -115.0
		suite.mapboxService.DefaultBoundaryName = "NewTestCity"
		suite.mapboxService.DefaultBoundaryState = "Idaho"

		reqBody := map[string]interface{}{
			"address": map[string]string{
				"line1":       "789 Rural Rd",
				"city":        "NewTestCity",
				"state":       "ID",
				"postal_code": "83701",
			},
		}
		bodyBytes, _ := json.Marshal(reqBody)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var postcardResp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&postcardResp)

		// Verify a new city region was created (not assigned to state/county)
		regionInfo, ok := postcardResp["region"].(map[string]interface{})
		if !ok {
			t.Fatal("Expected 'region' in response")
		}

		regionID := regionInfo["id"].(string)
		regionCreated, _ := regionInfo["created"].(bool)

		// The region should be newly created
		if !regionCreated {
			t.Error("Expected region to be newly created, but it wasn't")
		}

		// The region should NOT be the state or county
		if regionID == state.ID {
			t.Errorf("User should NOT be assigned to state region. A new city should be created.")
		}
		if regionID == county.ID {
			t.Errorf("User should NOT be assigned to county region. A new city should be created.")
		}

		// Verify the new region is a city
		var regionType string
		err := suite.db.QueryRowContext(context.Background(),
			"SELECT region_type FROM geographic_regions WHERE id = ?", regionID).Scan(&regionType)
		if err != nil {
			t.Fatalf("Failed to query new region: %v", err)
		}
		if regionType != "city" {
			t.Errorf("Expected newly created region to be type 'city', got '%s'", regionType)
		}

		// Clean up the newly created city (and its parent hierarchy if created)
		suite.cleanupRegions(regionID)
	})
}

// =============================================================================
// Bootstrap Mode Tests
// =============================================================================

func TestVerificationHandler_VerifyCode_Lockout(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verificationtest.com'")

	userA := suite.createTestUser("lockout_user_a", models.TierUnverified)
	userB := suite.createTestUser("lockout_user_b", models.TierUnverified)
	region := suite.createTestRegion("Test Region Lockout", models.RegionTypeCity, nil, userA.ID)

	defer suite.cleanup(userA.ID, userB.ID)
	defer suite.cleanupRegions(region.ID)

	t.Run("lockout after 5 failed attempts from wrong user", func(t *testing.T) {
		verificationCode := "lockouttest1234"
		verReq := suite.createVerificationRequest(userA.ID, region.ID, verificationCode, models.VerificationStatusMailed)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		claimsB := &middleware.Claims{
			UserID:           userB.ID,
			Email:            userB.Email,
			VerificationTier: models.TierUnverified,
		}

		// Attempt 5 times as wrong user — should get 403 for first 4, then 429 on the 5th
		for i := 1; i <= verificationCodeLockoutThreshold; i++ {
			body := map[string]interface{}{"verification_code": verificationCode}
			bodyBytes, _ := json.Marshal(body)
			req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			ctx := middleware.ContextWithUser(req.Context(), claimsB)
			req = req.WithContext(ctx)

			rec := httptest.NewRecorder()
			suite.handler.VerifyCode(rec, req)

			if i < verificationCodeLockoutThreshold {
				if rec.Code != http.StatusForbidden {
					t.Errorf("Attempt %d: expected 403, got %d: %s", i, rec.Code, rec.Body.String())
				}
			} else {
				if rec.Code != http.StatusTooManyRequests {
					t.Errorf("Attempt %d: expected 429, got %d: %s", i, rec.Code, rec.Body.String())
				}
			}
		}

		// 6th attempt — even the correct user should get 429
		claimsA := &middleware.Claims{
			UserID:           userA.ID,
			Email:            userA.Email,
			VerificationTier: models.TierUnverified,
		}
		body := map[string]interface{}{"verification_code": verificationCode}
		bodyBytes, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		ctx := middleware.ContextWithUser(req.Context(), claimsA)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusTooManyRequests {
			t.Errorf("Post-lockout attempt by correct user: expected 429, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "verification_code_locked" {
			t.Errorf("Expected error 'verification_code_locked', got '%v'", resp["error"])
		}
	})

	t.Run("under threshold still succeeds for correct user", func(t *testing.T) {
		verificationCode := "underthreshold12"
		verReq := suite.createVerificationRequest(userA.ID, region.ID, verificationCode, models.VerificationStatusMailed)
		defer func() {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", verReq.ID)
		}()

		claimsB := &middleware.Claims{
			UserID:           userB.ID,
			Email:            userB.Email,
			VerificationTier: models.TierUnverified,
		}

		// 4 failed attempts (under threshold of 5)
		for i := 1; i <= verificationCodeLockoutThreshold-1; i++ {
			body := map[string]interface{}{"verification_code": verificationCode}
			bodyBytes, _ := json.Marshal(body)
			req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			ctx := middleware.ContextWithUser(req.Context(), claimsB)
			req = req.WithContext(ctx)

			rec := httptest.NewRecorder()
			suite.handler.VerifyCode(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Errorf("Attempt %d: expected 403, got %d: %s", i, rec.Code, rec.Body.String())
			}
		}

		// Correct user should still succeed
		claimsA := &middleware.Claims{
			UserID:           userA.ID,
			Email:            userA.Email,
			VerificationTier: models.TierUnverified,
		}
		body := map[string]interface{}{"verification_code": verificationCode}
		bodyBytes, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		ctx := middleware.ContextWithUser(req.Context(), claimsA)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Correct user after %d failed attempts: expected 200, got %d: %s",
				verificationCodeLockoutThreshold-1, rec.Code, rec.Body.String())
		}

		// Reset user tier for other tests
		_, _ = suite.db.ExecContext(context.Background(), "UPDATE users SET verification_tier = ?, postcard_verified = false WHERE id = ?", models.TierUnverified, userA.ID)
	})
}

func TestGenerateVerificationCode_Length(t *testing.T) {
	code, err := generateVerificationCode()
	if err != nil {
		t.Fatalf("generateVerificationCode() returned error: %v", err)
	}
	if len(code) != 16 {
		t.Errorf("Expected 16-char hex code, got %d chars: %q", len(code), code)
	}
	// Verify it's valid hex
	for _, c := range code {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Errorf("Code contains non-hex character: %c in %q", c, code)
		}
	}
}

// =============================================================================
// RequestPostcardVerification Edge Cases
// =============================================================================

func TestVerificationHandler_RequestPostcardVerification_InvalidJSON(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@invalidjsontest.com'")

	user := &models.User{
		Username:         "invalidjsontest",
		Email:            "user@invalidjsontest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(), "UPDATE users SET vouch_verified = TRUE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	t.Run("invalid JSON body returns 400", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader([]byte("not json")))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestVerificationHandler_VerifyCode_InvalidJSON(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@verifyjsontest.com'")

	user := &models.User{
		Username:         "verifyjsontest",
		Email:            "user@verifyjsontest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierUnverified,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer suite.cleanup(user.ID)

	t.Run("invalid JSON body returns 400", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader([]byte("not json")))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierUnverified,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.VerifyCode(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestVerificationHandler_GetStatus_PostcardVerifiedUser(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@statuspctest.com'")

	user := &models.User{
		Username:         "statuspctest",
		Email:            "user@statuspctest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierPostcard,
		PostcardVerified: true,
		VouchVerified:    true,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	t.Run("postcard verified user shows correct tier", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/verification/status", nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierPostcard,
			PostcardVerified: true,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetStatus(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		postcardVerified, ok := resp["postcard_verified"].(bool)
		if !ok || !postcardVerified {
			t.Errorf("Expected postcard_verified = true, got %v", resp["postcard_verified"])
		}

		vouchVerified, ok := resp["vouch_verified"].(bool)
		if !ok || !vouchVerified {
			t.Errorf("Expected vouch_verified = true, got %v", resp["vouch_verified"])
		}
	})
}

func TestVerificationHandler_PostcardVerification_CountyNameDuplication(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@countydupetest.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%WashingtonTest%'")

	t.Run("same county name in different states creates distinct regions", func(t *testing.T) {
		user := &models.User{
			Username:         "county_dupe_user",
			Email:            "county_dupe_user@countydupetest.com",
			PasswordHash:     "$2a$12$test.hash.for.testing.only",
			VerificationTier: models.TierUnverified,
		}
		if err := suite.userRepo.Create(context.Background(), user); err != nil {
			t.Fatalf("Failed to create test user: %v", err)
		}
		defer suite.cleanup(user.ID)

		// Create two distinct states
		state1 := suite.createTestRegion("WashingtonTest State1", models.RegionTypeState, nil, user.ID)
		state2 := suite.createTestRegion("WashingtonTest State2", models.RegionTypeState, nil, user.ID)

		// Set up the mock to return the same county name for different coordinates
		// but associate each with the correct state
		suite.postgridService.Reset()
		suite.mapboxService.Reset()

		// For the first verification request (40.0, -117.0)
		suite.mapboxService.DefaultLatitude = 40.0
		suite.mapboxService.DefaultLongitude = -117.0
		suite.mapboxService.DefaultBoundaryState = "WashingtonTest State1"
		suite.mapboxService.DefaultCountyName = "Washington County"

		// Request 1: Verify user for state1/county1
		reqBody := map[string]interface{}{
			"address": map[string]string{
				"line1":       "123 County St",
				"city":        "Ellensburg",
				"state":       "WA",
				"postal_code": "98926",
			},
		}
		bodyBytes, _ := json.Marshal(reqBody)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201 for first request, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify the postcard was sent
		if len(suite.postgridService.SendPostcardCalls) == 0 {
			t.Fatal("Expected SendPostcard to be called for first request")
		}

		// Get the county region created for state1
		counties1, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "Washington County", models.RegionTypeCounty, state1.ID)
		if err != nil {
			t.Errorf("Failed to find first Washington County: %v", err)
		}
		if counties1 == nil {
			t.Fatal("Expected to find Washington County scoped to state1")
		}
		if counties1.ParentRegionID == nil || *counties1.ParentRegionID != state1.ID {
			t.Errorf("Expected county to be under state1 (ID: %s), but parent is %v", state1.ID, counties1.ParentRegionID)
		}

		// Now for the second user, request verification with different coordinates
		// that will map to state2/county2 (same county name but different state)
		user2 := &models.User{
			Username:         "county_dupe_user2",
			Email:            "county_dupe_user2@countydupetest.com",
			PasswordHash:     "$2a$12$test.hash.for.testing.only",
			VerificationTier: models.TierVouched,
		}
		if err := suite.userRepo.Create(context.Background(), user2); err != nil {
			t.Fatalf("Failed to create second test user: %v", err)
		}
		defer suite.cleanup(user2.ID)

		// Change coordinates and state to map to state2
		suite.mapboxService.DefaultLatitude = 47.0
		suite.mapboxService.DefaultLongitude = -120.0
		suite.mapboxService.DefaultBoundaryState = "WashingtonTest State2"
		suite.mapboxService.DefaultCountyName = "Washington County"

		req2Body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "456 County Ave",
				"city":        "Seattle",
				"state":       "WA",
				"postal_code": "98101",
			},
		}
		body2Bytes, _ := json.Marshal(req2Body)

		req2 := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(body2Bytes))
		req2.Header.Set("Content-Type", "application/json")

		claims2 := &middleware.Claims{
			UserID:           user2.ID,
			Email:            user2.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx2 := middleware.ContextWithUser(req2.Context(), claims2)
		req2 = req2.WithContext(ctx2)

		rec2 := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec2, req2)

		if rec2.Code != http.StatusCreated {
			t.Fatalf("Expected status 201 for second request, got %d: %s", rec2.Code, rec2.Body.String())
		}

		// Get the county region created for state2
		counties2, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "Washington County", models.RegionTypeCounty, state2.ID)
		if err != nil {
			t.Errorf("Failed to find second Washington County: %v", err)
		}
		if counties2 == nil {
			t.Fatal("Expected to find Washington County scoped to state2")
		}
		if counties2.ParentRegionID == nil || *counties2.ParentRegionID != state2.ID {
			t.Errorf("Expected county to be under state2 (ID: %s), but parent is %v", state2.ID, counties2.ParentRegionID)
		}

		// Verify the two counties are distinct
		if counties1.ID == counties2.ID {
			t.Errorf("Expected two distinct county regions, but got same ID: %s", counties1.ID)
		}

		// Verify they have different parent states
		if counties1.ParentRegionID != nil && counties2.ParentRegionID != nil {
			if *counties1.ParentRegionID == *counties2.ParentRegionID {
				t.Errorf("Expected counties to have different parents, but both are under %s", *counties1.ParentRegionID)
			}
		}
	})
}

// =============================================================================
// Mapbox Geocode Failure Test
// =============================================================================

func TestVerificationHandler_RequestPostcardVerification_MapboxFailure(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@mapboxfailtest.com'")

	user := &models.User{
		Username:         "mapboxfailtest",
		Email:            "user@mapboxfailtest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE users SET vouch_verified = TRUE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	t.Run("mapbox service failure returns 502", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()
		suite.mapboxService.ShouldFail = true

		body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadGateway {
			t.Errorf("Expected status 502, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "geocoding_failed" {
			t.Errorf("Expected error 'geocoding_failed', got %v", resp["error"])
		}

		suite.mapboxService.ShouldFail = false
	})
}

// =============================================================================
// Commercial Address Rejection Test
// =============================================================================

func TestVerificationHandler_RequestPostcardVerification_CommercialAddress(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@commercialtest.com'")

	user := &models.User{
		Username:         "commercialtest",
		Email:            "user@commercialtest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE users SET vouch_verified = TRUE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	t.Run("commercial address is rejected", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.postgridService.DefaultIsCommercial = true

		body := map[string]interface{}{
			"address": map[string]string{
				"line1":       "100 Business Park Dr",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)
		if resp["error"] != "commercial_not_allowed" {
			t.Errorf("Expected error 'commercial_not_allowed', got %v", resp["error"])
		}

		suite.postgridService.DefaultIsCommercial = false
	})
}

// =============================================================================
// GetStatus Vouch Verified Only User Test
// =============================================================================

func TestVerificationHandler_GetStatus_VouchVerifiedUser(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@statusvouchtest.com'")

	user := &models.User{
		Username:         "statusvouchtest",
		Email:            "user@statusvouchtest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
		PostcardVerified: false,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE users SET vouch_verified = TRUE, postcard_verified = FALSE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	t.Run("vouch verified user shows correct status", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/api/v1/verification/status", nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
			PostcardVerified: false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.GetStatus(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var resp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&resp)

		tier, ok := resp["verification_tier"].(float64)
		if !ok || int(tier) != int(models.TierVouched) {
			t.Errorf("Expected verification_tier = %d, got %v", models.TierVouched, resp["verification_tier"])
		}

		vouchVerified, ok := resp["vouch_verified"].(bool)
		if !ok || !vouchVerified {
			t.Errorf("Expected vouch_verified = true, got %v", resp["vouch_verified"])
		}

		postcardVerified, ok := resp["postcard_verified"].(bool)
		if !ok || postcardVerified {
			t.Errorf("Expected postcard_verified = false, got %v", resp["postcard_verified"])
		}
	})
}

// =============================================================================
// RequestPostcardVerification Region Not Found Test
// =============================================================================

// =============================================================================
// Full Integration Flow Test - traces data through Postgrid + Mapbox mocks
// =============================================================================

func TestVerificationHandler_FullFlow_ServiceInteraction(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@fullflowtest.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%FullFlow%'")

	user := &models.User{
		Username:         "fullflowtest",
		Email:            "user@fullflowtest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE users SET vouch_verified = TRUE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	region := suite.createTestRegion("FullFlow Test Region", models.RegionTypeCity, nil, user.ID)
	defer suite.cleanupRegions(region.ID)

	t.Run("custom mocks trace exact address through service chain", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()

		// Track which address was validated and sent
		var validatedAddress *models.Address
		var sentAddress *models.Address
		var sentVerificationCode string
		var geocodedAddress *models.Address

		suite.postgridService.ValidateAddressFunc = func(ctx context.Context, address *models.Address) (*services.AddressValidationResult, error) {
			validatedAddress = address
			return &services.AddressValidationResult{
				IsDeliverable:       true,
				Deliverability:      "deliverable",
				IsPOBox:             false,
				IsCMRA:              false,
				IsCommercial:        false,
				AddressType:         "residential",
				StandardizedAddress: address,
			}, nil
		}

		suite.postgridService.SendPostcardFunc = func(ctx context.Context, address *models.Address, verificationCode, postcardRef string) (string, error) {
			sentAddress = address
			sentVerificationCode = verificationCode
			return "postcard_flow_test_001", nil
		}

		suite.mapboxService.GeocodeAddressFunc = func(ctx context.Context, address *models.Address) (*services.GeocodeResult, error) {
			geocodedAddress = address
			return &services.GeocodeResult{
				Latitude:      37.7749,
				Longitude:     -122.4194,
				BoundaryType:  "city",
				BoundaryName:  "San Francisco",
				BoundaryState: "California",
				PlaceID:       "place.test_flow",
				CountyName:    "San Francisco County",
			}, nil
		}

		inputAddress := map[string]string{
			"line1":       "742 Evergreen Terrace",
			"city":        "San Francisco",
			"state":       "CA",
			"postal_code": "94102",
		}

		body := map[string]interface{}{
			"region_id": region.ID,
			"address":   inputAddress,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify the exact address flowed through ValidateAddress
		if validatedAddress == nil {
			t.Fatal("ValidateAddress was not called")
		}
		if validatedAddress.Line1 != "742 Evergreen Terrace" {
			t.Errorf("ValidateAddress received wrong line1: %s", validatedAddress.Line1)
		}

		// Verify the exact address flowed through GeocodeAddress
		if geocodedAddress == nil {
			t.Fatal("GeocodeAddress was not called")
		}
		if geocodedAddress.City != "San Francisco" {
			t.Errorf("GeocodeAddress received wrong city: %s", geocodedAddress.City)
		}

		// Verify the address flowed through SendPostcard
		if sentAddress == nil {
			t.Fatal("SendPostcard was not called")
		}
		if sentAddress.Line1 != "742 Evergreen Terrace" {
			t.Errorf("SendPostcard received wrong line1: %s", sentAddress.Line1)
		}

		// Verify a verification code was generated
		if sentVerificationCode == "" {
			t.Error("SendPostcard received empty verification code")
		}
		// Verification codes should be 16 hex chars (8 random bytes)
		if len(sentVerificationCode) != 16 {
			t.Errorf("Expected 16-char verification code, got %d chars: %s", len(sentVerificationCode), sentVerificationCode)
		}

		// Clean up verification request
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE user_id = ?", user.ID)

		// Reset custom functions
		suite.postgridService.ValidateAddressFunc = nil
		suite.postgridService.SendPostcardFunc = nil
		suite.mapboxService.GeocodeAddressFunc = nil
	})

	t.Run("validate address failure prevents geocode and postcard send", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()

		geocodeCalled := false
		sendPostcardCalled := false

		suite.postgridService.ValidateAddressFunc = func(ctx context.Context, address *models.Address) (*services.AddressValidationResult, error) {
			return nil, fmt.Errorf("postgrid service unavailable")
		}

		suite.mapboxService.GeocodeAddressFunc = func(ctx context.Context, address *models.Address) (*services.GeocodeResult, error) {
			geocodeCalled = true
			return nil, fmt.Errorf("should not be called")
		}

		suite.postgridService.SendPostcardFunc = func(ctx context.Context, address *models.Address, verificationCode, postcardRef string) (string, error) {
			sendPostcardCalled = true
			return "", fmt.Errorf("should not be called")
		}

		body := map[string]interface{}{
			"region_id": region.ID,
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusBadGateway {
			t.Errorf("Expected status 502, got %d: %s", rec.Code, rec.Body.String())
		}

		// Verify the service call chain was short-circuited
		if geocodeCalled {
			t.Error("GeocodeAddress should not be called when ValidateAddress fails")
		}
		if sendPostcardCalled {
			t.Error("SendPostcard should not be called when ValidateAddress fails")
		}

		// Reset custom functions
		suite.postgridService.ValidateAddressFunc = nil
		suite.postgridService.SendPostcardFunc = nil
		suite.mapboxService.GeocodeAddressFunc = nil
	})
}

func TestVerificationHandler_RequestPostcardVerification_RegionNotFound(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@regionnotfound.com'")

	user := &models.User{
		Username:         "regionnotfound",
		Email:            "user@regionnotfound.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	_, _ = suite.db.ExecContext(context.Background(),
		"UPDATE users SET vouch_verified = TRUE WHERE id = ?", user.ID)
	defer suite.cleanup(user.ID)

	t.Run("nonexistent region_id returns 404", func(t *testing.T) {
		suite.postgridService.Reset()
		suite.mapboxService.Reset()

		body := map[string]interface{}{
			"region_id": "nonexistent-region-id-12345",
			"address": map[string]string{
				"line1":       "123 Main St",
				"city":        "San Francisco",
				"state":       "CA",
				"postal_code": "94102",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			VerificationTier: models.TierVouched,
			VouchVerified:    true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.RequestPostcardVerification(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestCreateCityRegionWithNoGeometry(t *testing.T) {
	suite := setupVerificationTestSuite(t)
	user := suite.createTestUser("testuser", models.TierUnverified)

	geocodeResult := &services.GeocodeResult{
		Latitude:      37.7749,
		Longitude:     -122.4194,
		BoundaryType:  "city",
		BoundaryName:  "San Francisco",
		BoundaryState: "California",
		PlaceID:       "test_place",
	}

	// Mock GetCityBoundary to return empty GeoJSON (both lookups failed)
	suite.mapboxService.GetCityBoundaryFunc = func(
		ctx context.Context, lat, lng float64,
		gr *services.GeocodeResult, addr *models.Address,
	) (*services.CityBoundary, error) {
		return &services.CityBoundary{
			PlaceID: gr.PlaceID,
			Name:    gr.BoundaryName,
			State:   gr.BoundaryState,
			Type:    gr.BoundaryType,
			GeoJSON: "",
			Center:  [2]float64{lng, lat},
		}, nil
	}

	stateRegion := suite.createTestRegion("California", models.RegionTypeState, nil, user.ID)

	ctx := context.Background()
	cityID, err := suite.handler.getOrCreateCityRegion(
		ctx,
		geocodeResult,
		&models.Address{City: "San Francisco", State: "California"},
		stateRegion.ID,
		user.ID,
	)

	if err != nil {
		t.Fatalf("Expected no error creating city region, got: %v", err)
	}

	if cityID == "" {
		t.Fatal("Expected city ID")
	}

	var geometryValue interface{}
	err = suite.db.QueryRowContext(ctx, `SELECT geometry FROM geographic_regions WHERE id = ?`, cityID).Scan(&geometryValue)
	if err != nil {
		t.Fatalf("Failed to query city region: %v", err)
	}

	if geometryValue != nil {
		t.Errorf("Expected NULL geometry for city with no boundary, got: %v", geometryValue)
	}

	city, err := suite.regionRepo.GetByID(ctx, cityID)
	if err != nil {
		t.Fatalf("Failed to get city region: %v", err)
	}

	if city == nil {
		t.Fatal("Expected city region")
	}

	if city.Name != "San Francisco, California" {
		t.Errorf("Expected city name 'San Francisco, California', got '%s'", city.Name)
	}

	if city.RegionType != models.RegionTypeCity {
		t.Errorf("Expected region type city, got %s", city.RegionType)
	}
}

// =============================================================================
// County Name Tests - Verification Privacy & Accuracy
// =============================================================================

func TestVerificationHandler_CountyFromGeocodeResult_DoesNotCallGetCountyForCoordinates(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@countytestverif.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%CountyVerifTest%'")

	user := &models.User{
		Username:         "county_test_user",
		Email:            "county_test_user@countytestverif.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer suite.cleanup(user.ID)

	suite.postgridService.Reset()
	suite.mapboxService.Reset()

	// Create test state region
	testState := suite.createTestRegion("CountyVerifTest State", models.RegionTypeState, nil, user.ID)

	// Set up the mock to return CountyName from geocodeResult
	suite.mapboxService.DefaultLatitude = 42.0
	suite.mapboxService.DefaultLongitude = -121.0
	suite.mapboxService.DefaultBoundaryState = "CountyVerifTest State"
	suite.mapboxService.DefaultCountyName = "CountyVerifTest County"
	suite.mapboxService.GetCountyForCoordinatesFunc = func(ctx context.Context, lat, lng float64, stateName string) (*services.CountyBoundary, error) {
		// This should NOT be called during verification
		t.Error("GetCountyForCoordinates was called during verification - violates privacy requirement")
		return nil, fmt.Errorf("should not be called")
	}

	reqBody := map[string]interface{}{
		"address": map[string]string{
			"line1":       "123 County St",
			"city":        "CountyVerifTest City",
			"state":       "CA",
			"postal_code": "94102",
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")

	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify county was created with the right name from geocodeResult
	county, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "CountyVerifTest County", models.RegionTypeCounty, testState.ID)
	if err != nil {
		t.Errorf("Failed to find county region: %v", err)
	}
	if county == nil {
		t.Error("Expected to find CountyVerifTest County region created from geocodeResult.CountyName")
	}
}

func TestVerificationHandler_DistrictNameFallback_ReverseGeocodeSuppliesCountyName(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@districttest.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%DistrictTest%'")

	user := &models.User{
		Username:         "district_test_user",
		Email:            "district_test_user@districttest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer suite.cleanup(user.ID)

	suite.postgridService.Reset()
	suite.mapboxService.Reset()

	// Create test state region
	testState := suite.createTestRegion("DistrictTest State", models.RegionTypeState, nil, user.ID)

	// Set up the mock: CountyName is empty, but ReverseGeocode returns DistrictName
	suite.mapboxService.DefaultLatitude = 43.0
	suite.mapboxService.DefaultLongitude = -122.5
	suite.mapboxService.DefaultBoundaryState = "DistrictTest State"
	suite.mapboxService.DefaultCountyName = "" // Empty - will trigger ReverseGeocode
	suite.mapboxService.DefaultDistrictName = "DistrictTest County" // ReverseGeocode should provide this
	suite.mapboxService.DefaultBoundaryName = "DistrictTest City" // ReverseGeocode returns city as BoundaryName

	reqBody := map[string]interface{}{
		"address": map[string]string{
			"line1":       "456 District Ave",
			"city":        "DistrictTest City",
			"state":       "CA",
			"postal_code": "94102",
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")

	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify county was created with DistrictName from ReverseGeocode fallback
	county, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "DistrictTest County", models.RegionTypeCounty, testState.ID)
	if err != nil {
		t.Errorf("Failed to find county region: %v", err)
	}
	if county == nil {
		t.Error("Expected to find DistrictTest County region created from ReverseGeocode.DistrictName")
	}
}

func TestVerificationHandler_CountyBoundaryFailure_CreatesWithNULLGeometry(t *testing.T) {
	suite := setupVerificationTestSuite(t)

	// Clean up test data
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE email LIKE '%@boundarytest.com'")
	_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM geographic_regions WHERE name LIKE '%BoundaryTest%'")

	user := &models.User{
		Username:         "boundary_test_user",
		Email:            "boundary_test_user@boundarytest.com",
		PasswordHash:     "$2a$12$test.hash.for.testing.only",
		VerificationTier: models.TierVouched,
	}
	if err := suite.userRepo.Create(context.Background(), user); err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	defer suite.cleanup(user.ID)

	suite.postgridService.Reset()
	suite.mapboxService.Reset()

	// Create test state region
	testState := suite.createTestRegion("BoundaryTest State", models.RegionTypeState, nil, user.ID)

	// Set up the mock: GetCountyBoundary fails but we still create the county
	suite.mapboxService.DefaultLatitude = 44.0
	suite.mapboxService.DefaultLongitude = -123.0
	suite.mapboxService.DefaultBoundaryState = "BoundaryTest State"
	suite.mapboxService.DefaultCountyName = "BoundaryTest County"
	suite.mapboxService.GetCountyBoundaryFunc = func(ctx context.Context, countyName, stateName string, lat, lng float64) (*services.CountyBoundary, error) {
		if countyName == "BoundaryTest County" {
			// Boundary search fails, but verification should succeed with NULL geometry
			return nil, fmt.Errorf("boundary not found")
		}
		// For other counties, return default behavior
		return &services.CountyBoundary{
			Name:    countyName,
			State:   stateName,
			GeoJSON: `{"type":"Polygon","coordinates":[[[-120,38],[-116,38],[-116,42],[-120,42],[-120,38]]]}`,
		}, nil
	}

	reqBody := map[string]interface{}{
		"address": map[string]string{
			"line1":       "789 Boundary St",
			"city":        "BoundaryTest City",
			"state":       "CA",
			"postal_code": "94102",
		},
	}
	bodyBytes, _ := json.Marshal(reqBody)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")

	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RequestPostcardVerification(rec, req)

	// Verification should succeed despite boundary lookup failure
	if rec.Code != http.StatusCreated {
		t.Errorf("Expected status 201 (verification succeeds with NULL geometry), got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify county was created with NULL geometry
	county, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "BoundaryTest County", models.RegionTypeCounty, testState.ID)
	if err != nil {
		t.Errorf("Failed to find county region: %v", err)
	}
	if county == nil {
		t.Error("Expected to find BoundaryTest County region created with NULL geometry")
	} else {
		// Check that geometry is NULL
		var geometryValue interface{}
		err = suite.db.QueryRowContext(context.Background(),
			"SELECT ST_AsGeoJSON(geometry) FROM geographic_regions WHERE id = ?",
			county.ID).Scan(&geometryValue)
		if err != nil {
			t.Fatalf("Failed to check geometry: %v", err)
		}
		if geometryValue != nil {
			t.Errorf("Expected NULL geometry for county with failed boundary lookup, got: %v", geometryValue)
		}
	}
}

// Regression tests for privacy-policy v2: verify city boundary lookup failure handling
// Covers: no coordinate persistence when boundary lookup fails, sanitized error responses,
// successful authoritative geometry persistence

// TestVerificationHandler_SuccessfulCityBoundaryPersistence_WithGeometry_NonTransactional
// verifies that successful city boundary lookup persists the authoritative geometry
// in the non-transactional path (h.db == nil). Per policy/privacy-policy-v2-draft.md,
// we persist place names and authoritative boundaries—never coordinates or synthetic geometries.
// Uses isolated synthetic coordinates to avoid collision with other test fixtures.
func TestVerificationHandler_SuccessfulCityBoundaryPersistence_WithGeometry_NonTransactional(t *testing.T) {
	suite := setupVerificationTestSuite(t)
	testID := uuid.New().String()[:8]
	user := suite.createTestUser("city_boundary_nontx_"+testID, models.TierVouched)

	// Use isolated synthetic coordinates (middle of ocean, away from real regions)
	// to ensure GetRegionsContainingPoint doesn't find existing fixtures
	// Coordinates strictly inside the polygon (not on boundary where ST_Contains excludes them)
	lat, lng := -50.2, 100.5
	geocodeResult := &services.GeocodeResult{
		Latitude:      lat,
		Longitude:     lng,
		BoundaryType:  "city",
		BoundaryName:  "TestCity" + testID,
		BoundaryState: "TestState" + testID,
		CountyName:    "TestCounty" + testID,
		PlaceID:       "test_city_nontx_" + testID,
	}

	// Authoritative city boundary geometry from OSM
	validCityGeoJSON := `{"type":"Polygon","coordinates":[[[100.0,-50.5],[101.0,-50.5],[101.0,-49.5],[100.0,-49.5],[100.0,-50.5]]]}`

	// Mock GetCityBoundary to return valid authoritative geometry
	suite.mapboxService.GetCityBoundaryFunc = func(
		ctx context.Context, lat, lng float64,
		gr *services.GeocodeResult, addr *models.Address,
	) (*services.CityBoundary, error) {
		return &services.CityBoundary{
			PlaceID: "osm_testcity_nontx_" + testID,
			Name:    "TestCity" + testID,
			State:   "TestState" + testID,
			Type:    "city",
			GeoJSON: validCityGeoJSON,
		}, nil
	}

	suite.mapboxService.GetStateBoundaryFunc = func(ctx context.Context, stateName string, lat, lng float64) (*services.StateBoundary, error) {
		return &services.StateBoundary{
			PlaceID: "osm_teststate_nontx_" + testID,
			Name:    "TestState" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[99.0,-51.0],[102.0,-51.0],[102.0,-49.0],[99.0,-49.0],[99.0,-51.0]]]}`,
		}, nil
	}

	suite.mapboxService.GetCountyBoundaryFunc = func(ctx context.Context, countyName, stateName string, lat, lng float64) (*services.CountyBoundary, error) {
		return &services.CountyBoundary{
			PlaceID: "osm_testcounty_nontx_" + testID,
			Name:    "TestCounty" + testID,
			State:   "TestState" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[100.0,-50.5],[101.0,-50.5],[101.0,-49.5],[100.0,-49.5],[100.0,-50.5]]]}`,
		}, nil
	}

	suite.mapboxService.GeocodeAddressFunc = func(ctx context.Context, addr *models.Address) (*services.GeocodeResult, error) {
		return geocodeResult, nil
	}

	suite.postgridService.ValidateAddressFunc = func(ctx context.Context, addr *models.Address) (*services.AddressValidationResult, error) {
		return &services.AddressValidationResult{IsDeliverable: true}, nil
	}

	suite.postgridService.SendPostcardFunc = func(ctx context.Context, addr *models.Address, code, ref string) (string, error) {
		return "postgrid_ref_nontx_" + testID, nil
	}

	// Create request
	body := bytes.NewBufferString(`{
		"address": {
			"line1": "123 Test St",
			"city": "TestCity` + testID + `",
			"state": "TS",
			"postal_code": "12345",
			"country": "US"
		}
	}`)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", body)
	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	// Handler should succeed and create region with authoritative geometry
	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusCreated {
		var errResp map[string]interface{}
		if err := json.NewDecoder(rec.Body).Decode(&errResp); err == nil {
			t.Fatalf("Expected status 201, got %d: %v", rec.Code, errResp)
		} else {
			t.Fatalf("Expected status 201, got %d", rec.Code)
		}
	}

	queryCtx := context.Background()

	// Clean up created regions after test completes
	t.Cleanup(func() {
		cleanupCityBoundaryFixtures(t, suite, user.ID)
	})

	// Look up the state first to get its ID
	state, err := suite.regionRepo.GetByNameAndType(queryCtx, "TestState"+testID, models.RegionTypeState)
	if err != nil {
		t.Fatalf("Failed to find state region: %v", err)
	}
	if state == nil {
		t.Fatal("Expected state region to be created")
	}

	// Look up the county with correct parent state ID (handler persists county name without state suffix)
	county, err := suite.regionRepo.GetByNameTypeAndParent(queryCtx, "TestCounty"+testID, models.RegionTypeCounty, state.ID)
	if err != nil {
		t.Fatalf("Failed to find county region: %v", err)
	}
	if county == nil {
		t.Fatal("Expected county region to be created")
	}

	// Query city with the correct parent ID (not empty string)
	city, err := suite.regionRepo.GetByNameTypeAndParent(queryCtx, "TestCity"+testID+", TestState"+testID, models.RegionTypeCity, county.ID)
	if err != nil {
		t.Fatalf("Failed to query city region: %v", err)
	}
	if city == nil {
		t.Fatal("Expected city region to be created")
	}

	// Verify CreatedBy is set to the user
	if city.CreatedBy == nil || *city.CreatedBy != user.ID {
		t.Errorf("Expected CreatedBy to be set to user %s, got %v", user.ID, city.CreatedBy)
	}

	// Verify geometry was persisted with the authoritative polygon (using ST_Equals)
	var geometryEquals sql.NullBool
	err = suite.db.QueryRowContext(queryCtx,
		"SELECT ST_Equals(geometry, ST_GeomFromGeoJSON(?)) FROM geographic_regions WHERE id = ?",
		validCityGeoJSON, city.ID).Scan(&geometryEquals)
	if err != nil {
		t.Fatalf("Failed to check city geometry equality: %v", err)
	}
	if !geometryEquals.Valid || !geometryEquals.Bool {
		t.Error("Expected city region to have authoritative geometry persisted (not synthesized)")
	}

	// Verify response does not include verification coordinates (policy requirement)
	respStr := rec.Body.String()
	if strings.Contains(respStr, fmt.Sprintf("%.1f", lat)) || strings.Contains(respStr, fmt.Sprintf("%.1f", lng)) {
		t.Error("Response should not contain verification coordinates (policy: zero-address/coordinate-storage)")
	}
}

// TestVerificationHandler_SuccessfulCityBoundaryPersistence_WithGeometry_Transactional
// verifies the same behavior in the transactional path (h.db != nil).
// Uses isolated synthetic coordinates to avoid collision with other test fixtures.
func TestVerificationHandler_SuccessfulCityBoundaryPersistence_WithGeometry_Transactional(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	testID := uuid.New().String()[:8]
	user := suite.createTestUser("city_boundary_tx_"+testID, models.TierVouched)

	// Use different isolated synthetic coordinates from the non-transactional test
	// to ensure each test is independent
	// Coordinates strictly inside the polygon (not on boundary where ST_Contains excludes them)
	lat, lng := -55.2, 110.5
	geocodeResult := &services.GeocodeResult{
		Latitude:      lat,
		Longitude:     lng,
		BoundaryType:  "city",
		BoundaryName:  "TestCityTx" + testID,
		BoundaryState: "TestStateTx" + testID,
		CountyName:    "TestCountyTx" + testID,
		PlaceID:       "test_city_tx_" + testID,
	}

	validCityGeoJSON := `{"type":"Polygon","coordinates":[[[110.0,-55.5],[111.0,-55.5],[111.0,-54.5],[110.0,-54.5],[110.0,-55.5]]]}`

	suite.mapboxService.GetCityBoundaryFunc = func(
		ctx context.Context, lat, lng float64,
		gr *services.GeocodeResult, addr *models.Address,
	) (*services.CityBoundary, error) {
		return &services.CityBoundary{
			PlaceID: "osm_testcity_tx_" + testID,
			Name:    "TestCityTx" + testID,
			State:   "TestStateTx" + testID,
			Type:    "city",
			GeoJSON: validCityGeoJSON,
		}, nil
	}

	suite.mapboxService.GetStateBoundaryFunc = func(ctx context.Context, stateName string, lat, lng float64) (*services.StateBoundary, error) {
		return &services.StateBoundary{
			PlaceID: "osm_teststate_tx_" + testID,
			Name:    "TestStateTx" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[109.0,-56.0],[112.0,-56.0],[112.0,-54.0],[109.0,-54.0],[109.0,-56.0]]]}`,
		}, nil
	}

	suite.mapboxService.GetCountyBoundaryFunc = func(ctx context.Context, countyName, stateName string, lat, lng float64) (*services.CountyBoundary, error) {
		return &services.CountyBoundary{
			PlaceID: "osm_testcounty_tx_" + testID,
			Name:    "TestCountyTx" + testID,
			State:   "TestStateTx" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[110.0,-55.5],[111.0,-55.5],[111.0,-54.5],[110.0,-54.5],[110.0,-55.5]]]}`,
		}, nil
	}

	suite.mapboxService.GeocodeAddressFunc = func(ctx context.Context, addr *models.Address) (*services.GeocodeResult, error) {
		return geocodeResult, nil
	}

	suite.postgridService.ValidateAddressFunc = func(ctx context.Context, addr *models.Address) (*services.AddressValidationResult, error) {
		return &services.AddressValidationResult{IsDeliverable: true}, nil
	}

	suite.postgridService.SendPostcardFunc = func(ctx context.Context, addr *models.Address, code, ref string) (string, error) {
		return "postgrid_ref_tx_" + testID, nil
	}

	body := bytes.NewBufferString(`{
		"address": {
			"line1": "456 Test Ave",
			"city": "TestCityTx` + testID + `",
			"state": "TT",
			"postal_code": "54321",
			"country": "US"
		}
	}`)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", body)
	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusCreated {
		var errResp map[string]interface{}
		if err := json.NewDecoder(rec.Body).Decode(&errResp); err == nil {
			t.Fatalf("Expected status 201, got %d: %v", rec.Code, errResp)
		} else {
			t.Fatalf("Expected status 201, got %d", rec.Code)
		}
	}

	queryCtx := context.Background()

	// Clean up created regions after test completes
	t.Cleanup(func() {
		cleanupCityBoundaryFixtures(t, suite, user.ID)
	})

	// Look up the state first to get its ID
	state, err := suite.regionRepo.GetByNameAndType(queryCtx, "TestStateTx"+testID, models.RegionTypeState)
	if err != nil {
		t.Fatalf("Failed to find state region: %v", err)
	}
	if state == nil {
		t.Fatal("Expected state region to be created")
	}

	// Look up county with correct parent state ID (handler persists county name without state suffix)
	county, err := suite.regionRepo.GetByNameTypeAndParent(queryCtx, "TestCountyTx"+testID, models.RegionTypeCounty, state.ID)
	if err != nil {
		t.Fatalf("Failed to find county region: %v", err)
	}
	if county == nil {
		t.Fatal("Expected county region to be created")
	}

	// Query city with correct parent
	city, err := suite.regionRepo.GetByNameTypeAndParent(queryCtx, "TestCityTx"+testID+", TestStateTx"+testID, models.RegionTypeCity, county.ID)
	if err != nil {
		t.Fatalf("Failed to query city region: %v", err)
	}
	if city == nil {
		t.Fatal("Expected city region to be created")
	}

	// Verify CreatedBy is set to the user
	if city.CreatedBy == nil || *city.CreatedBy != user.ID {
		t.Errorf("Expected CreatedBy to be set to user %s, got %v", user.ID, city.CreatedBy)
	}

	// Verify geometry persisted with authoritative polygon (using ST_Equals)
	var geometryEquals sql.NullBool
	err = suite.db.QueryRowContext(queryCtx,
		"SELECT ST_Equals(geometry, ST_GeomFromGeoJSON(?)) FROM geographic_regions WHERE id = ?",
		validCityGeoJSON, city.ID).Scan(&geometryEquals)
	if err != nil {
		t.Fatalf("Failed to check city geometry equality: %v", err)
	}
	if !geometryEquals.Valid || !geometryEquals.Bool {
		t.Error("Expected city region to have authoritative geometry persisted (not synthesized)")
	}

	// Verify response does not include verification coordinates
	respStr := rec.Body.String()
	if strings.Contains(respStr, fmt.Sprintf("%.1f", lat)) || strings.Contains(respStr, fmt.Sprintf("%.1f", lng)) {
		t.Error("Response should not contain verification coordinates (policy: zero-address/coordinate-storage)")
	}
}

// TestVerificationHandler_CityBoundaryLookupFailure_NonTransactional verifies that
// when city boundary lookup fails, no fabricated city or city membership is persisted.
// Per the spec, ancestor region rollback is out of scope; we only verify that city
// and user_regions entries don't exist. References policy/privacy-policy-v2-draft.md
// zero-address and coordinate-storage promises. Uses isolated synthetic coordinates.
func TestVerificationHandler_CityBoundaryLookupFailure_NonTransactional(t *testing.T) {
	suite := setupVerificationTestSuite(t)
	testID := uuid.New().String()[:8]
	user := suite.createTestUser("city_fail_nontx_"+testID, models.TierVouched)

	// Use isolated synthetic coordinates
	lat, lng := -60.0, 120.0
	geocodeResult := &services.GeocodeResult{
		Latitude:      lat,
		Longitude:     lng,
		BoundaryType:  "city",
		BoundaryName:  "UnknownCity" + testID,
		BoundaryState: "TestFailState" + testID,
		CountyName:    "TestFailCounty" + testID,
		PlaceID:       "test_nontx_fail_" + testID,
	}

	// Mock GetCityBoundary to fail
	suite.mapboxService.GetCityBoundaryFunc = func(
		ctx context.Context, lat, lng float64,
		gr *services.GeocodeResult, addr *models.Address,
	) (*services.CityBoundary, error) {
		return nil, fmt.Errorf("no city boundary found")
	}

	suite.mapboxService.GetStateBoundaryFunc = func(ctx context.Context, stateName string, lat, lng float64) (*services.StateBoundary, error) {
		return &services.StateBoundary{
			PlaceID: "osm_testfailstate_nontx_" + testID,
			Name:    "TestFailState" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[119.0,-61.0],[121.0,-61.0],[121.0,-59.0],[119.0,-59.0],[119.0,-61.0]]]}`,
		}, nil
	}

	suite.mapboxService.GetCountyBoundaryFunc = func(ctx context.Context, countyName, stateName string, lat, lng float64) (*services.CountyBoundary, error) {
		return &services.CountyBoundary{
			PlaceID: "osm_testfailcounty_nontx_" + testID,
			Name:    "TestFailCounty" + testID,
			State:   "TestFailState" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[119.5,-60.0],[120.5,-60.0],[120.5,-59.5],[119.5,-59.5],[119.5,-60.0]]]}`,
		}, nil
	}

	suite.mapboxService.GeocodeAddressFunc = func(ctx context.Context, addr *models.Address) (*services.GeocodeResult, error) {
		return geocodeResult, nil
	}

	suite.postgridService.ValidateAddressFunc = func(ctx context.Context, addr *models.Address) (*services.AddressValidationResult, error) {
		return &services.AddressValidationResult{IsDeliverable: true}, nil
	}

	suite.postgridService.SendPostcardFunc = func(ctx context.Context, addr *models.Address, code, ref string) (string, error) {
		return "postgrid_ref_nontx_" + testID, nil
	}

	body := bytes.NewBufferString(`{
		"address": {
			"line1": "789 Unknown St",
			"city": "UnknownCity` + testID + `",
			"state": "TF",
			"postal_code": "99999",
			"country": "US"
		}
	}`)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", body)
	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	// Handler should fail with sanitized error
	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("Expected status 500 when city lookup fails, got %d", rec.Code)
	}

	// Verify no synthesized geometry in error response (policy requirement)
	assertSanitizedCityFailureResponse(t, rec.Body.Bytes(), lat, lng)

	queryCtx := context.Background()

	// Clean up any created regions
	t.Cleanup(func() {
		cleanupCityBoundaryFixtures(t, suite, user.ID)
	})

	// Verify no city region was created by this user
	var cityCount int
	err := suite.db.QueryRowContext(queryCtx,
		"SELECT COUNT(*) FROM geographic_regions WHERE created_by = ? AND region_type = ?",
		user.ID, models.RegionTypeCity).Scan(&cityCount)
	if err != nil {
		t.Fatalf("Failed to query city regions: %v", err)
	}
	if cityCount > 0 {
		t.Error("Expected no city region to be created when city lookup fails")
	}

	// Verify no user_regions membership was created
	var membershipCount int
	err = suite.db.QueryRowContext(queryCtx,
		"SELECT COUNT(*) FROM user_regions WHERE user_id = ?",
		user.ID).Scan(&membershipCount)
	if err != nil {
		t.Fatalf("Failed to query user_regions: %v", err)
	}
	if membershipCount > 0 {
		t.Error("Expected no user_regions entry to be created when city lookup fails")
	}
}

// TestVerificationHandler_CityBoundaryLookupFailure_Transactional verifies the same
// behavior in the transactional path. Uses isolated synthetic coordinates.
func TestVerificationHandler_CityBoundaryLookupFailure_Transactional(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	testID := uuid.New().String()[:8]
	user := suite.createTestUser("city_fail_tx_"+testID, models.TierVouched)

	// Use different isolated synthetic coordinates from non-transactional test
	lat, lng := -65.0, 130.0
	geocodeResult := &services.GeocodeResult{
		Latitude:      lat,
		Longitude:     lng,
		BoundaryType:  "city",
		BoundaryName:  "UnknownCityTx" + testID,
		BoundaryState: "TestFailStateTx" + testID,
		CountyName:    "TestFailCountyTx" + testID,
		PlaceID:       "test_tx_fail_" + testID,
	}

	suite.mapboxService.GetCityBoundaryFunc = func(
		ctx context.Context, lat, lng float64,
		gr *services.GeocodeResult, addr *models.Address,
	) (*services.CityBoundary, error) {
		return nil, fmt.Errorf("no city boundary found")
	}

	suite.mapboxService.GetStateBoundaryFunc = func(ctx context.Context, stateName string, lat, lng float64) (*services.StateBoundary, error) {
		return &services.StateBoundary{
			PlaceID: "osm_testfailstate_tx_" + testID,
			Name:    "TestFailStateTx" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[129.0,-66.0],[131.0,-66.0],[131.0,-64.0],[129.0,-64.0],[129.0,-66.0]]]}`,
		}, nil
	}

	suite.mapboxService.GetCountyBoundaryFunc = func(ctx context.Context, countyName, stateName string, lat, lng float64) (*services.CountyBoundary, error) {
		return &services.CountyBoundary{
			PlaceID: "osm_testfailcounty_tx_" + testID,
			Name:    "TestFailCountyTx" + testID,
			State:   "TestFailStateTx" + testID,
			GeoJSON: `{"type":"Polygon","coordinates":[[[129.5,-65.0],[130.5,-65.0],[130.5,-64.5],[129.5,-64.5],[129.5,-65.0]]]}`,
		}, nil
	}

	suite.mapboxService.GeocodeAddressFunc = func(ctx context.Context, addr *models.Address) (*services.GeocodeResult, error) {
		return geocodeResult, nil
	}

	suite.postgridService.ValidateAddressFunc = func(ctx context.Context, addr *models.Address) (*services.AddressValidationResult, error) {
		return &services.AddressValidationResult{IsDeliverable: true}, nil
	}

	suite.postgridService.SendPostcardFunc = func(ctx context.Context, addr *models.Address, code, ref string) (string, error) {
		return "postgrid_ref_tx_" + testID, nil
	}

	body := bytes.NewBufferString(`{
		"address": {
			"line1": "999 Error Ave",
			"city": "UnknownCityTx` + testID + `",
			"state": "TF",
			"postal_code": "88888",
			"country": "US"
		}
	}`)

	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/request", body)
	claims := &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		VerificationTier: models.TierVouched,
		VouchVerified:    true,
	}
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()

	suite.handler.RequestPostcardVerification(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("Expected status 500 when city lookup fails, got %d", rec.Code)
	}

	// Verify no synthesized geometry in error response
	assertSanitizedCityFailureResponse(t, rec.Body.Bytes(), lat, lng)

	queryCtx := context.Background()

	// Clean up any created regions
	t.Cleanup(func() {
		cleanupCityBoundaryFixtures(t, suite, user.ID)
	})

	// Verify no city region was created by this user
	var cityCount int
	err := suite.db.QueryRowContext(queryCtx,
		"SELECT COUNT(*) FROM geographic_regions WHERE created_by = ? AND region_type = ?",
		user.ID, models.RegionTypeCity).Scan(&cityCount)
	if err != nil {
		t.Fatalf("Failed to query city regions: %v", err)
	}
	if cityCount > 0 {
		t.Error("Expected no city region to be created when city lookup fails")
	}

	// Verify no user_regions membership was created
	var membershipCount int
	err = suite.db.QueryRowContext(queryCtx,
		"SELECT COUNT(*) FROM user_regions WHERE user_id = ?",
		user.ID).Scan(&membershipCount)
	if err != nil {
		t.Fatalf("Failed to query user_regions: %v", err)
	}
	if membershipCount > 0 {
		t.Error("Expected no user_regions entry to be created when city lookup fails")
	}
}

// cleanupCityBoundaryFixtures removes everything a city boundary test created for
// userID. Regions are deleted by type, child first (city, county, state), because
// parent_region_id is a non-cascading self-FK. Every error fails the test.
func cleanupCityBoundaryFixtures(t *testing.T, suite *verificationTestSuite, userID string) {
	t.Helper()
	ctx := context.Background()
	steps := []struct {
		name  string
		query string
		args  []interface{}
	}{
		{"verification_requests", "DELETE FROM verification_requests WHERE user_id = ?", []interface{}{userID}},
		{"user_regions", "DELETE FROM user_regions WHERE user_id = ?", []interface{}{userID}},
		{"city regions", "DELETE FROM geographic_regions WHERE created_by = ? AND region_type = ?", []interface{}{userID, models.RegionTypeCity}},
		{"county regions", "DELETE FROM geographic_regions WHERE created_by = ? AND region_type = ?", []interface{}{userID, models.RegionTypeCounty}},
		{"state regions", "DELETE FROM geographic_regions WHERE created_by = ? AND region_type = ?", []interface{}{userID, models.RegionTypeState}},
		{"user", "DELETE FROM users WHERE id = ?", []interface{}{userID}},
	}
	for _, step := range steps {
		if _, err := suite.db.ExecContext(ctx, step.query, step.args...); err != nil {
			t.Errorf("Failed to cleanup %s: %v", step.name, err)
		}
	}
}

// assertSanitizedCityFailureResponse checks that a failed city boundary lookup
// reaches the handler's existing sanitized 500 body and leaks neither the raw
// lookup error nor the verification coordinates.
func assertSanitizedCityFailureResponse(t *testing.T, body []byte, lat, lng float64) {
	t.Helper()
	var fields map[string]interface{}
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("Failed to decode error response: %v", err)
	}
	// Exact sanitized shape: only error and message, nothing else (e.g. no
	// validated_coordinates).
	for key := range fields {
		if key != "error" && key != "message" {
			t.Errorf("Unexpected field %q in sanitized error response: %s", key, body)
		}
	}
	if fields["error"] != "internal_error" {
		t.Errorf("Expected error code internal_error, got %v", fields["error"])
	}
	if fields["message"] != "Failed to create region" {
		t.Errorf("Expected sanitized message %q, got %v", "Failed to create region", fields["message"])
	}
	raw := string(body)
	for _, leak := range []string{"no city boundary found", "geometry", fmt.Sprintf("%.1f", lat), fmt.Sprintf("%.1f", lng), strconv.FormatFloat(lat, 'f', -1, 64), strconv.FormatFloat(lng, 'f', -1, 64)} {
		if strings.Contains(raw, leak) {
			t.Errorf("Error response must not contain %q (policy: zero-address/coordinate-storage): %s", leak, raw)
		}
	}
}

func TestVerificationHandler_VerifyCode_GraduatesProvisionalGroup(t *testing.T) {
	suite := setupVerificationTestSuiteWithDB(t)
	ctx := context.Background()
	groupRepo := database.NewGroupRepository(suite.db)

	creator := suite.createTestUser("verif_grad_creator", models.TierUnverified)
	joiner := suite.createTestUser("verif_grad_joiner", models.TierUnverified)
	region := suite.createTestRegion("Verify Graduation Region", models.RegionTypeCity, nil, creator.ID)
	if _, err := suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE WHERE id = ?", creator.ID); err != nil {
		t.Fatalf("Failed to mark creator verified: %v", err)
	}

	group, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Verify Graduation Group",
		RegionIDs: []string{region.ID},
	}, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	defer func() {
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", group.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM group_regions WHERE group_id = ?", group.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", group.ID)
		suite.cleanup(creator.ID, joiner.ID)
		suite.cleanupRegions(region.ID)
	}()
	if _, err := suite.db.ExecContext(ctx, "UPDATE `groups` SET founding_threshold = 2 WHERE id = ?", group.ID); err != nil {
		t.Fatalf("Failed to set threshold: %v", err)
	}
	if err := groupRepo.JoinGroupTransactional(ctx, group.ID, joiner.ID); err != nil {
		t.Fatalf("Failed to join group: %v", err)
	}

	code := "grad1234"
	suite.createVerificationRequest(joiner.ID, region.ID, code, models.VerificationStatusMailed)

	bodyBytes, _ := json.Marshal(map[string]interface{}{"verification_code": code})
	req := httptest.NewRequest("POST", "/api/v1/verification/postcard/verify", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.ContextWithUser(req.Context(), &middleware.Claims{
		UserID:           joiner.ID,
		Email:            joiner.Email,
		VerificationTier: models.TierUnverified,
	}))

	rec := httptest.NewRecorder()
	suite.handler.VerifyCode(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}

	g, err := groupRepo.GetByID(ctx, group.ID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if g.Status != models.GroupStatusActive {
		t.Errorf("Expected group status active after verification, got %q", g.Status)
	}
	m, err := groupRepo.GetMember(ctx, group.ID, joiner.ID)
	if err != nil || m == nil {
		t.Fatalf("GetMember = %v, %v", m, err)
	}
	if !m.IsAdmin {
		t.Error("Expected verified founding joiner to be admin after graduation")
	}
}
