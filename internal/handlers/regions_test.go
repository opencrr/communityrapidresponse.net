package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/mocks"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

type RegionTestSuite struct {
	t             *testing.T
	db            *database.DB
	regionRepo    *database.RegionRepository
	userRepo      *database.UserRepository
	handler       *RegionHandler
	jwtAuth       *middleware.JWTAuth
	mapboxService *mocks.MockMapboxService
}

func setupRegionTestSuite(t *testing.T) *RegionTestSuite {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping handler tests")
	}

	port := 3306
	if portStr := os.Getenv("TEST_DB_PORT"); portStr != "" {
		if p, err := strconv.Atoi(portStr); err == nil {
			port = p
		}
	}

	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     port,
		User:     os.Getenv("TEST_DB_USER"),
		Password: os.Getenv("TEST_DB_PASSWORD"),
		Name:     os.Getenv("TEST_DB_NAME"),
		Charset:  "utf8mb4",
	}

	if cfg.User == "" {
		cfg.User = "test"
	}
	if cfg.Password == "" {
		cfg.Password = "testpassword"
	}
	if cfg.Name == "" {
		cfg.Name = "communityrapidresponse_test"
	}

	db, err := database.New(cfg)
	if err != nil {
		t.Fatalf("Failed to connect to test database: %v", err)
	}

	regionRepo := database.NewRegionRepository(db)
	userRepo := database.NewUserRepository(db)
	mockMapbox := mocks.NewMockMapboxService()
	handler := NewRegionHandler(regionRepo, userRepo, mockMapbox, nil)

	jwtConfig := &config.JWTConfig{
		Secret:          "test_secret_key_at_least_32_characters_long",
		ExpirationHours: 24,
		Issuer:          "test_issuer",
	}
	jwtAuth := middleware.NewJWTAuth(jwtConfig)

	suite := &RegionTestSuite{
		t:             t,
		db:            db,
		regionRepo:    regionRepo,
		userRepo:      userRepo,
		handler:       handler,
		jwtAuth:       jwtAuth,
		mapboxService: mockMapbox,
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	return suite
}

func (s *RegionTestSuite) createTestUser(username string, tier models.VerificationTier, isSuperuser bool) (*models.User, string) {
	ctx := context.Background()
	user := &models.User{
		Username:         username,
		Email:            username + "@test.com",
		PasswordHash:     "hashedpassword",
		VerificationTier: tier,
		IsSuperuser:      isSuperuser,
	}
	err := s.userRepo.Create(ctx, user)
	if err != nil {
		s.t.Fatalf("Failed to create test user: %v", err)
	}

	// Set verification flags based on tier
	switch tier {
	case models.TierPostcard:
		_ = s.userRepo.SetPostcardVerified(ctx, user.ID, true)
		_ = s.userRepo.SetVouchVerified(ctx, user.ID, true)
	case models.TierVouched:
		_ = s.userRepo.SetVouchVerified(ctx, user.ID, true)
	}

	token, err := s.jwtAuth.GenerateToken(user)
	if err != nil {
		s.t.Fatalf("Failed to generate token: %v", err)
	}

	return user, token
}

func (s *RegionTestSuite) createTestRegion(name string, regionType models.RegionType, parentID *string) *models.GeographicRegion {
	ctx := context.Background()
	region := &models.GeographicRegion{
		Name:           name,
		RegionType:     regionType,
		ParentRegionID: parentID,
	}
	geoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.7],[-122.4,37.7],[-122.4,37.8],[-122.5,37.8],[-122.5,37.7]]]}`
	err := s.regionRepo.Create(ctx, region, geoJSON)
	if err != nil {
		s.t.Fatalf("Failed to create test region: %v", err)
	}
	return region
}

func (s *RegionTestSuite) cleanup(userIDs []string, regionIDs []string) {
	ctx := context.Background()
	for _, id := range regionIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", id)
	}
	for _, id := range userIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
	}
}

// Tests for Region Update

func TestRegionHandler_Update_Success(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user
	user, _ := suite.createTestUser("updateadmin", models.TierPostcard, false)

	// Create region
	region := suite.createTestRegion("Original Name", models.RegionTypeCity, nil)

	// Make user admin of region
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	defer suite.cleanup([]string{user.ID}, []string{region.ID})

	t.Run("admin can update region name", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/"+region.ID, bytes.NewReader([]byte(`{"name":"Updated Name"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["name"] != "Updated Name" {
			t.Errorf("Expected name 'Updated Name', got '%s'", body["name"])
		}
	})
}

func TestRegionHandler_Update_NotAdmin(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create non-admin user
	user, _ := suite.createTestUser("notadmin", models.TierPostcard, false)

	// Create region (user is NOT admin)
	region := suite.createTestRegion("Test Region", models.RegionTypeCity, nil)

	defer suite.cleanup([]string{user.ID}, []string{region.ID})

	t.Run("non-admin cannot update region", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/"+region.ID, bytes.NewReader([]byte(`{"name":"Hacked Name"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})
}

func TestRegionHandler_Update_RevokedAdminForbidden(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create user with both verifications
	user, _ := suite.createTestUser("revokedadmin", models.TierPostcard, false)

	// Create region and make user admin
	region := suite.createTestRegion("Test Region", models.RegionTypeCity, nil)
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	defer suite.cleanup([]string{user.ID}, []string{region.ID})

	t.Run("admin with revoked vouch cannot update region", func(t *testing.T) {
		// Revoke vouch verification (simulating what RevokeVouchVerification does)
		_ = suite.userRepo.SetVouchVerified(ctx, user.ID, false)
		_ = suite.regionRepo.ClearAdminFromAllUserRegions(ctx, user.ID)

		req := httptest.NewRequest("PUT", "/regions/"+region.ID, bytes.NewReader([]byte(`{"name":"Hacked Name"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})
}

func TestRegionHandler_Update_SuperuserBypass(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser
	user, _ := suite.createTestUser("superuserupdate", models.TierPostcard, true)

	// Create region (superuser is NOT admin but can still update)
	region := suite.createTestRegion("Super Region", models.RegionTypeCity, nil)

	defer suite.cleanup([]string{user.ID}, []string{region.ID})

	t.Run("superuser can update any region", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/"+region.ID, bytes.NewReader([]byte(`{"name":"Superuser Updated"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// Tests for Region Delete

func TestRegionHandler_Delete_SuperuserOnly(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser
	superuser, _ := suite.createTestUser("superuserdelete", models.TierPostcard, true)

	// Create regular admin
	admin, _ := suite.createTestUser("regularadmin", models.TierPostcard, false)

	// Create region
	region := suite.createTestRegion("Delete Me", models.RegionTypeCity, nil)

	// Make admin an admin of region
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)

	defer suite.cleanup([]string{superuser.ID, admin.ID}, []string{})

	t.Run("regular admin cannot delete region", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/regions/"+region.ID, nil)

		claims := &middleware.Claims{
			UserID:           admin.ID,
			Email:            admin.Email,
			Username:         admin.Username,
			VerificationTier: admin.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Delete(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d", rec.Code)
		}
	})

	t.Run("superuser can delete region", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/regions/"+region.ID, nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Delete(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// Tests for Region Type/Parent Hierarchy

func TestRegionHandler_Create_TypeHierarchy(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser to bypass admin boundary validation (this test is about type hierarchy)
	user, _ := suite.createTestUser("hierarchyuser", models.TierPostcard, true)

	// Create a city region for parent testing
	city := suite.createTestRegion("Test City", models.RegionTypeCity, nil)

	// Create a neighborhood region
	neighborhood := suite.createTestRegion("Test Neighborhood", models.RegionTypeNeighborhood, &city.ID)

	defer suite.cleanup([]string{user.ID}, []string{neighborhood.ID, city.ID})

	testCases := []struct {
		name       string
		regionType models.RegionType
		parentID   *string
		shouldFail bool
		errorMsg   string
	}{
		{
			name:       "city with city parent should fail",
			regionType: models.RegionTypeCity,
			parentID:   &city.ID,
			shouldFail: true,
			errorMsg:   "city regions must have a county parent",
		},
		{
			name:       "neighborhood without parent should fail",
			regionType: models.RegionTypeNeighborhood,
			parentID:   nil,
			shouldFail: true,
			errorMsg:   "neighborhood regions must have a city or locality parent",
		},
		{
			name:       "neighborhood with neighborhood parent should fail",
			regionType: models.RegionTypeNeighborhood,
			parentID:   &neighborhood.ID,
			shouldFail: true,
			errorMsg:   "neighborhood regions must have a city or locality parent",
		},
		{
			name:       "city_block without parent should fail",
			regionType: models.RegionTypeCityBlock,
			parentID:   nil,
			shouldFail: true,
			errorMsg:   "city block regions require parent_id of an existing neighborhood region",
		},
		{
			name:       "city_block with city parent should fail",
			regionType: models.RegionTypeCityBlock,
			parentID:   &city.ID,
			shouldFail: true,
			errorMsg:   "city block regions must have a neighborhood parent",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			reqBody := map[string]interface{}{
				"name": "Test Region",
				"type": tc.regionType,
				"geometry": map[string]interface{}{
					"type":        "Polygon",
					"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
				},
			}
			if tc.parentID != nil {
				reqBody["parent_region_id"] = *tc.parentID
			}

			bodyBytes, _ := json.Marshal(reqBody)
			req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")

			claims := &middleware.Claims{
				UserID:           user.ID,
				Email:            user.Email,
				Username:         user.Username,
				VerificationTier: user.VerificationTier,
				IsSuperuser:      true,
			}
			ctx := middleware.ContextWithUser(req.Context(), claims)
			req = req.WithContext(ctx)

			rec := httptest.NewRecorder()
			suite.handler.Create(rec, req)

			if tc.shouldFail {
				if rec.Code != http.StatusBadRequest {
					t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
				}
				var body map[string]interface{}
				_ = json.NewDecoder(rec.Body).Decode(&body)
				if msg, ok := body["message"].(string); ok {
					if msg != tc.errorMsg {
						t.Errorf("Expected error '%s', got '%s'", tc.errorMsg, msg)
					}
				}
			}
		})
	}
}

func TestRegionHandler_Create_ValidHierarchy(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser to bypass admin boundary validation (this test is about type hierarchy)
	user, _ := suite.createTestUser("validhierarchy", models.TierPostcard, true)

	defer suite.cleanup([]string{user.ID}, []string{})

	t.Run("city without parent succeeds", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "Valid City",
			"type": models.RegionTypeCity,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Cleanup created region
		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"]})
		}
	})
}

// Tests for Region Geometry in Response

func TestRegionHandler_Get_IncludesGeometry(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser (can see any region)
	superuser, _ := suite.createTestUser("getgeometrysuperuser", models.TierPostcard, true)

	// Create region
	region := suite.createTestRegion("Geometry Region", models.RegionTypeCity, nil)

	defer suite.cleanup([]string{superuser.ID}, []string{region.ID})

	t.Run("get region includes geometry", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/"+region.ID, nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["geometry"] == nil {
			t.Error("Expected geometry field in response")
		}
	})
}

func TestRegionHandler_List_IncludesGeometry(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser (can see all regions)
	superuser, _ := suite.createTestUser("listgeometrysuperuser", models.TierPostcard, true)

	// Create region
	region := suite.createTestRegion("List Geometry Region", models.RegionTypeCity, nil)

	defer suite.cleanup([]string{superuser.ID}, []string{region.ID})

	t.Run("list regions includes geometry", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions", nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.List(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		regions, ok := body["regions"].([]interface{})
		if !ok || len(regions) == 0 {
			t.Skip("No regions found to test geometry")
		}

		firstRegion := regions[0].(map[string]interface{})
		if firstRegion["geometry"] == nil {
			t.Error("Expected geometry field in region response")
		}
	})
}

// Tests for Region Access Control

func TestRegionHandler_List_RequiresAuth(t *testing.T) {
	suite := setupRegionTestSuite(t)

	t.Run("unauthenticated request fails", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions", nil)

		rec := httptest.NewRecorder()
		suite.handler.List(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_List_RegularUserSeesOwnRegions(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create regular user
	user, _ := suite.createTestUser("regularlistuser", models.TierPostcard, false)

	// Create two regions - user is member of only one
	region1 := suite.createTestRegion("User Region", models.RegionTypeCity, nil)
	region2 := suite.createTestRegion("Other Region", models.RegionTypeCity, nil)

	// Add user to region1 only
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region1.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{region1.ID, region2.ID})

	t.Run("regular user only sees their regions", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions", nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.List(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		regions, ok := body["regions"].([]interface{})
		if !ok {
			t.Fatal("Expected regions array in response")
		}

		// User should see their region and parent regions (state, county auto-created)
		// but not the other region they're not associated with
		foundOwnRegion := false
		foundOtherRegion := false
		for _, r := range regions {
			reg := r.(map[string]interface{})
			if reg["id"] == region1.ID {
				foundOwnRegion = true
			}
			if reg["id"] == region2.ID {
				foundOtherRegion = true
			}
		}

		if !foundOwnRegion {
			t.Error("Expected to find user's region in list")
		}
		if foundOtherRegion {
			t.Error("Should not see regions user is not associated with")
		}
	})
}

func TestRegionHandler_Get_RequiresAuth(t *testing.T) {
	suite := setupRegionTestSuite(t)

	region := suite.createTestRegion("Auth Test Region", models.RegionTypeCity, nil)
	defer suite.cleanup([]string{}, []string{region.ID})

	t.Run("unauthenticated request fails", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/"+region.ID, nil)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Expected status 401, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Get_RegularUserAccessControl(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create regular user
	user, _ := suite.createTestUser("getaccessuser", models.TierPostcard, false)

	// Create two regions
	memberRegion := suite.createTestRegion("Member Region", models.RegionTypeCity, nil)
	otherRegion := suite.createTestRegion("Other Region", models.RegionTypeCity, nil)

	// Add user to memberRegion only
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, memberRegion.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{memberRegion.ID, otherRegion.ID})

	t.Run("can access region user is member of", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/"+memberRegion.ID, nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", memberRegion.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cannot access region user is not member of", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/"+otherRegion.ID, nil)

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", otherRegion.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Get_SuperuserCanAccessAny(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser
	superuser, _ := suite.createTestUser("getsuperuser", models.TierPostcard, true)

	// Create region that superuser is NOT a member of
	region := suite.createTestRegion("Any Region", models.RegionTypeCity, nil)

	defer suite.cleanup([]string{superuser.ID}, []string{region.ID})

	t.Run("superuser can access any region", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/"+region.ID, nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// =============================================================================
// IsUserAdmin Hierarchy Tests
// =============================================================================

func TestRegionHandler_AdminHierarchy(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user (both postcard and vouch verified for non-superuser creation)
	adminUser, _ := suite.createTestUser("hierarchyadmin", models.TierPostcard, false)
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

	// Create region hierarchy: state -> county -> city
	stateRegion := suite.createTestRegion("Hierarchy State", models.RegionTypeState, nil)
	countyRegion := suite.createTestRegion("Hierarchy County", models.RegionTypeCounty, &stateRegion.ID)
	cityRegion := suite.createTestRegion("Hierarchy City", models.RegionTypeCity, &countyRegion.ID)

	// Create locality under city
	localityRegion := suite.createTestRegion("Hierarchy Locality", models.RegionTypeLocality, &cityRegion.ID)

	// Make user admin of city only
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, cityRegion.ID, true)

	defer suite.cleanup([]string{adminUser.ID}, []string{localityRegion.ID, cityRegion.ID, countyRegion.ID, stateRegion.ID})

	t.Run("admin of child can update parent region", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/"+countyRegion.ID, bytes.NewReader([]byte(`{"name":"Updated County Name"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", countyRegion.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("admin of child can update grandparent region", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/"+stateRegion.ID, bytes.NewReader([]byte(`{"name":"Updated State Name"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", stateRegion.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("non-superuser can create locality under city with geometry", func(t *testing.T) {
		// Create a large city region with geometry for admin region validation
		cityGeoJSON := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		adminCityRegion := suite.createTestRegionWithGeometry("Admin City", models.RegionTypeCity, &countyRegion.ID, cityGeoJSON)
		_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, adminCityRegion.ID, true)

		reqBody := map[string]interface{}{
			"name":             "Test Locality",
			"type":             models.RegionTypeLocality,
			"parent_region_id": adminCityRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.5}, {-122.3, 37.5}, {-122.3, 37.7}, {-122.5, 37.7}, {-122.5, 37.5}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Cleanup created region
		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"], adminCityRegion.ID})
		} else {
			suite.cleanup([]string{}, []string{adminCityRegion.ID})
		}
	})

	t.Run("non-superuser can create neighborhood under locality with geometry", func(t *testing.T) {
		// Create a locality region with geometry
		localityGeoJSON := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		adminLocalityRegion := suite.createTestRegionWithGeometry("Admin Locality", models.RegionTypeLocality, &cityRegion.ID, localityGeoJSON)
		_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, adminLocalityRegion.ID, true)

		reqBody := map[string]interface{}{
			"name":             "Test Neighborhood",
			"type":             models.RegionTypeNeighborhood,
			"parent_region_id": adminLocalityRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.5}, {-122.3, 37.5}, {-122.3, 37.7}, {-122.5, 37.7}, {-122.5, 37.5}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Cleanup created region
		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"], adminLocalityRegion.ID})
		} else {
			suite.cleanup([]string{}, []string{adminLocalityRegion.ID})
		}
	})
}

func TestRegionHandler_Get_SubRegionsContainment(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser
	superuser, _ := suite.createTestUser("subregionsuperuser", models.TierPostcard, true)

	ctx := context.Background()

	// Create a large parent region (state-sized, covering a wide area)
	parentRegion := &models.GeographicRegion{
		Name:       "Parent State",
		RegionType: models.RegionTypeState,
	}
	// Large polygon covering a big area
	parentGeoJSON := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,38.5],[-123.0,38.5],[-123.0,37.0]]]}`
	err := suite.regionRepo.Create(ctx, parentRegion, parentGeoJSON)
	if err != nil {
		t.Fatalf("Failed to create parent region: %v", err)
	}

	// Create a child region contained within the parent
	childRegion := &models.GeographicRegion{
		Name:       "Child City",
		RegionType: models.RegionTypeCity,
	}
	// Smaller polygon inside the parent
	childGeoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`
	err = suite.regionRepo.Create(ctx, childRegion, childGeoJSON)
	if err != nil {
		t.Fatalf("Failed to create child region: %v", err)
	}

	// Create a region outside the parent (should NOT be in sub-regions)
	outsideRegion := &models.GeographicRegion{
		Name:       "Outside Region",
		RegionType: models.RegionTypeCity,
	}
	// Polygon outside the parent
	outsideGeoJSON := `{"type":"Polygon","coordinates":[[[-120.0,35.0],[-119.0,35.0],[-119.0,36.0],[-120.0,36.0],[-120.0,35.0]]]}`
	err = suite.regionRepo.Create(ctx, outsideRegion, outsideGeoJSON)
	if err != nil {
		t.Fatalf("Failed to create outside region: %v", err)
	}

	defer suite.cleanup([]string{superuser.ID}, []string{childRegion.ID, outsideRegion.ID, parentRegion.ID})

	t.Run("sub-regions include geographically contained regions", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/"+parentRegion.ID, nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", parentRegion.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		subRegions, ok := body["sub_regions"].([]interface{})
		if !ok {
			// sub_regions might be nil/missing if empty
			if body["sub_regions"] == nil {
				subRegions = []interface{}{}
			} else {
				t.Fatalf("Expected sub_regions array in response, got: %v", body)
			}
		}

		// Should contain the child region
		foundChild := false
		foundOutside := false
		for _, sr := range subRegions {
			subRegion := sr.(map[string]interface{})
			if subRegion["id"] == childRegion.ID {
				foundChild = true
				// Verify geometry is included
				if subRegion["geometry"] == nil {
					t.Error("Expected geometry in sub-region")
				}
			}
			if subRegion["id"] == outsideRegion.ID {
				foundOutside = true
			}
		}

		if !foundChild {
			t.Error("Expected child region to be in sub-regions (geographically contained)")
		}
		if foundOutside {
			t.Error("Outside region should NOT be in sub-regions (not contained)")
		}
	})
}

// =============================================================================
// Admin Region Boundary Validation Tests
// =============================================================================

func (s *RegionTestSuite) createTestRegionWithGeometry(name string, regionType models.RegionType, parentID *string, geoJSON string) *models.GeographicRegion {
	ctx := context.Background()
	region := &models.GeographicRegion{
		Name:           name,
		RegionType:     regionType,
		ParentRegionID: parentID,
	}
	err := s.regionRepo.Create(ctx, region, geoJSON)
	if err != nil {
		s.t.Fatalf("Failed to create test region: %v", err)
	}
	return region
}

func TestRegionHandler_Create_AdminBoundaryValidation(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user (needs both postcard and vouch verification)
	adminUser, _ := suite.createTestUser("boundaryadmin", models.TierPostcard, false)
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

	// Create a large admin region (state-sized)
	// Polygon covering SF Bay Area: roughly -123 to -121 longitude, 37 to 39 latitude
	adminRegionGeoJSON := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
	adminRegion := suite.createTestRegionWithGeometry("Admin State", models.RegionTypeState, nil, adminRegionGeoJSON)

	// Make user admin of this region
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, adminRegion.ID, true)

	// County under the admin state; the user administers it directly so it is a valid explicit parent
	adminCounty := suite.createTestRegionWithGeometry("Admin County", models.RegionTypeCounty, &adminRegion.ID, adminRegionGeoJSON)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, adminCounty.ID, true)

	defer suite.cleanup([]string{adminUser.ID}, []string{adminCounty.ID, adminRegion.ID})

	t.Run("can create region inside admin region", func(t *testing.T) {
		// Create a region inside the admin region (centered in SF Bay Area)
		reqBody := map[string]interface{}{
			"name":             "Inside City",
			"type":             models.RegionTypeCity,
			"parent_region_id": adminCounty.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.3, 37.7}, {-122.3, 37.9}, {-122.5, 37.9}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Cleanup created region
		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"]})
		}
	})

	t.Run("cannot create region outside admin region", func(t *testing.T) {
		// Create a region outside the admin region (Los Angeles area)
		reqBody := map[string]interface{}{
			"name": "Outside City",
			"type": models.RegionTypeCity,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-118.5, 34.0}, {-118.3, 34.0}, {-118.3, 34.2}, {-118.5, 34.2}, {-118.5, 34.0}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["error"] != "outside_admin_regions" {
			t.Errorf("Expected error 'outside_admin_regions', got '%s'", body["error"])
		}

		// Verify admin_regions is included in error response
		if body["admin_regions"] == nil {
			t.Error("Expected admin_regions in error response")
		}
	})

	t.Run("cannot create region partially outside admin region", func(t *testing.T) {
		// Create a region that overlaps but extends outside the admin region
		reqBody := map[string]interface{}{
			"name": "Partial City",
			"type": models.RegionTypeCity,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-121.5, 38.5}, {-120.5, 38.5}, {-120.5, 39.5}, {-121.5, 39.5}, {-121.5, 38.5}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Create_SuperuserBypassesBoundaryCheck(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser
	superuser, _ := suite.createTestUser("boundarysuperuser", models.TierPostcard, true)

	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("superuser can create region anywhere", func(t *testing.T) {
		// Create a region anywhere (superuser doesn't need admin regions)
		reqBody := map[string]interface{}{
			"name": "Superuser City",
			"type": models.RegionTypeCity,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-118.5, 34.0}, {-118.3, 34.0}, {-118.3, 34.2}, {-118.5, 34.2}, {-118.5, 34.0}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		// Cleanup created region
		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"]})
		}
	})
}

func TestRegionHandler_Create_NoAdminRegions(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user without any admin regions
	adminUser, _ := suite.createTestUser("noadminregions", models.TierPostcard, false)
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

	defer suite.cleanup([]string{adminUser.ID}, []string{})

	t.Run("user with no admin regions cannot create region", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "No Admin City",
			"type": models.RegionTypeCity,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.3, 37.7}, {-122.3, 37.9}, {-122.5, 37.9}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		if body["error"] != "outside_admin_regions" {
			t.Errorf("Expected error 'outside_admin_regions', got '%s'", body["error"])
		}

		// admin_regions should be empty array
		adminRegions, ok := body["admin_regions"].([]interface{})
		if !ok {
			t.Error("Expected admin_regions array in response")
		} else if len(adminRegions) != 0 {
			t.Errorf("Expected empty admin_regions, got %d", len(adminRegions))
		}
	})
}

// TestCalculateGeometryCentroid tests the centroid calculation for Polygon and MultiPolygon
func TestCalculateGeometryCentroid(t *testing.T) {
	t.Run("returns zero for nil geometry", func(t *testing.T) {
		result := calculateGeometryCentroid(nil)
		if result[0] != 0 || result[1] != 0 {
			t.Errorf("Expected [0, 0], got [%f, %f]", result[0], result[1])
		}
	})

	t.Run("returns zero for nil coordinates", func(t *testing.T) {
		geom := &models.GeoJSONGeometry{
			Type:        "Polygon",
			Coordinates: nil,
		}
		result := calculateGeometryCentroid(geom)
		if result[0] != 0 || result[1] != 0 {
			t.Errorf("Expected [0, 0], got [%f, %f]", result[0], result[1])
		}
	})

	t.Run("calculates centroid for Polygon", func(t *testing.T) {
		// Simple square polygon centered at (-122.45, 37.75)
		geom := &models.GeoJSONGeometry{
			Type: "Polygon",
			Coordinates: [][][]float64{
				{
					{-122.5, 37.7},
					{-122.4, 37.7},
					{-122.4, 37.8},
					{-122.5, 37.8},
					{-122.5, 37.7}, // Close the ring
				},
			},
		}
		result := calculateGeometryCentroid(geom)

		// Average of corner points should be center
		expectedLng := (-122.5 + -122.4 + -122.4 + -122.5 + -122.5) / 5.0
		expectedLat := (37.7 + 37.7 + 37.8 + 37.8 + 37.7) / 5.0

		// Use tolerance for floating point comparison
		if abs(result[0]-expectedLng) > 0.001 {
			t.Errorf("Expected longitude ~%f, got %f", expectedLng, result[0])
		}
		if abs(result[1]-expectedLat) > 0.001 {
			t.Errorf("Expected latitude ~%f, got %f", expectedLat, result[1])
		}
	})

	t.Run("calculates centroid for MultiPolygon from JSON unmarshal", func(t *testing.T) {
		// JSON unmarshal produces []interface{} coordinates, not typed arrays
		multiPolygonJSON := `{
			"type": "MultiPolygon",
			"coordinates": [
				[
					[
						[-74.0, 40.7],
						[-74.0, 40.8],
						[-73.9, 40.8],
						[-73.9, 40.7],
						[-74.0, 40.7]
					]
				]
			]
		}`

		var geom models.GeoJSONGeometry
		if err := json.Unmarshal([]byte(multiPolygonJSON), &geom); err != nil {
			t.Fatalf("Failed to unmarshal: %v", err)
		}

		result := calculateGeometryCentroid(&geom)

		// Should calculate centroid from first polygon's outer ring
		// Average of 5 points
		expectedLng := (-74.0 + -74.0 + -73.9 + -73.9 + -74.0) / 5.0
		expectedLat := (40.7 + 40.8 + 40.8 + 40.7 + 40.7) / 5.0

		// Use tolerance for floating point comparison
		if abs(result[0]-expectedLng) > 0.001 {
			t.Errorf("Expected longitude ~%f, got %f", expectedLng, result[0])
		}
		if abs(result[1]-expectedLat) > 0.001 {
			t.Errorf("Expected latitude ~%f, got %f", expectedLat, result[1])
		}
	})

	t.Run("handles Polygon from JSON unmarshal", func(t *testing.T) {
		// JSON unmarshal produces []interface{} coordinates for Polygon too
		polygonJSON := `{
			"type": "Polygon",
			"coordinates": [
				[
					[-122.5, 37.7],
					[-122.4, 37.7],
					[-122.4, 37.8],
					[-122.5, 37.8],
					[-122.5, 37.7]
				]
			]
		}`

		var geom models.GeoJSONGeometry
		if err := json.Unmarshal([]byte(polygonJSON), &geom); err != nil {
			t.Fatalf("Failed to unmarshal: %v", err)
		}

		result := calculateGeometryCentroid(&geom)

		// Should not return zero
		if result[0] == 0 && result[1] == 0 {
			t.Error("Expected non-zero centroid for valid polygon")
		}

		// Should be in reasonable range
		if result[0] < -123 || result[0] > -122 {
			t.Errorf("Longitude %f out of expected range", result[0])
		}
		if result[1] < 37 || result[1] > 38 {
			t.Errorf("Latitude %f out of expected range", result[1])
		}
	})

	t.Run("handles real-world NYC-like MultiPolygon", func(t *testing.T) {
		// Simplified NYC-like MultiPolygon
		nycJSON := `{
			"type": "MultiPolygon",
			"coordinates": [
				[
					[
						[-74.258843, 40.498875],
						[-74.258, 40.497],
						[-73.700, 40.879],
						[-73.728, 40.889],
						[-74.258843, 40.498875]
					]
				]
			]
		}`

		var geom models.GeoJSONGeometry
		if err := json.Unmarshal([]byte(nycJSON), &geom); err != nil {
			t.Fatalf("Failed to unmarshal: %v", err)
		}

		result := calculateGeometryCentroid(&geom)

		// Should return a valid NYC-area centroid
		if result[0] == 0 && result[1] == 0 {
			t.Error("Expected non-zero centroid for NYC-like polygon")
		}

		// Should be in NYC area
		if result[0] < -75 || result[0] > -73 {
			t.Errorf("Longitude %f not in NYC area", result[0])
		}
		if result[1] < 40 || result[1] > 41 {
			t.Errorf("Latitude %f not in NYC area", result[1])
		}
	})
}

// =============================================================================
// Edge-Case Tests: Malformed Region IDs
// =============================================================================

func TestRegionHandler_Get_MalformedID(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("malformed_get_user", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	tests := []struct {
		name       string
		id         string
		wantStatus int
	}{
		{"empty ID", "", http.StatusBadRequest},
		{"whitespace ID", "   ", http.StatusNotFound},
		{"non-UUID string", "not-a-uuid-at-all", http.StatusNotFound},
		{"SQL injection", "'; DROP TABLE geographic_regions;--", http.StatusNotFound},
		{"very long string", string(make([]byte, 1000)), http.StatusNotFound},
		{"special characters", "!@#$%^&*()", http.StatusNotFound},
		{"UUID with spaces", " 550e8400-e29b-41d4-a716-446655440000 ", http.StatusNotFound},
		{"partial UUID", "550e8400-e29b", http.StatusNotFound},
		{"null bytes", "550e8400\x00-e29b-41d4-a716-446655440000", http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/regions/test", nil)

			claims := &middleware.Claims{
				UserID:           superuser.ID,
				Email:            superuser.Email,
				Username:         superuser.Username,
				VerificationTier: superuser.VerificationTier,
				IsSuperuser:      true,
			}
			ctx := middleware.ContextWithUser(req.Context(), claims)
			req = req.WithContext(ctx)

			q := req.URL.Query()
			q.Set("id", tt.id)
			req.URL.RawQuery = q.Encode()

			rec := httptest.NewRecorder()
			suite.handler.Get(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("Expected status %d, got %d: %s", tt.wantStatus, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRegionHandler_Update_MalformedID(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("malformed_update_user", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	tests := []struct {
		name string
		id   string
	}{
		{"empty ID", ""},
		{"whitespace ID", "   "},
		{"non-UUID string", "hello-world"},
		{"SQL injection", "1 OR 1=1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("PUT", "/regions/test", bytes.NewReader([]byte(`{"name":"Test"}`)))
			req.Header.Set("Content-Type", "application/json")

			claims := &middleware.Claims{
				UserID:           superuser.ID,
				Email:            superuser.Email,
				Username:         superuser.Username,
				VerificationTier: superuser.VerificationTier,
				IsSuperuser:      true,
			}
			ctx := middleware.ContextWithUser(req.Context(), claims)
			req = req.WithContext(ctx)

			q := req.URL.Query()
			q.Set("id", tt.id)
			req.URL.RawQuery = q.Encode()

			rec := httptest.NewRecorder()
			suite.handler.Update(rec, req)

			// Should get 400 (missing/invalid) or 404 (not found), not 500
			if rec.Code == http.StatusInternalServerError {
				t.Errorf("Got 500 for malformed ID %q, expected 400 or 404: %s", tt.id, rec.Body.String())
			}
		})
	}
}

func TestRegionHandler_Delete_MalformedID(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("malformed_delete_user", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("non-existent UUID returns 404", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/regions/test", nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		// Valid UUID format but doesn't exist
		q := req.URL.Query()
		q.Set("id", "00000000-0000-0000-0000-000000000000")
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Delete(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// abs returns the absolute value of x
func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

// =============================================================================
// Create Region Tests
// =============================================================================

func TestRegionHandler_Create_StateRegion(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createstatesu", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("superuser can create state region without parent", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "Test State Creation",
			"type": models.RegionTypeState,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] == "" {
			t.Error("Expected region_id in response")
		}
		if body["name"] != "Test State Creation" {
			t.Errorf("Expected name 'Test State Creation', got '%s'", body["name"])
		}

		// Cleanup created region
		suite.cleanup([]string{}, []string{body["region_id"]})
	})
}

func TestRegionHandler_Create_CountyWithStateParent(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createcountysu", models.TierPostcard, true)
	stateRegion := suite.createTestRegion("County Parent State", models.RegionTypeState, nil)
	defer suite.cleanup([]string{superuser.ID}, []string{stateRegion.ID})

	t.Run("superuser can create county with state parent", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name":             "Test County",
			"type":             models.RegionTypeCounty,
			"parent_region_id": stateRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] == "" {
			t.Error("Expected region_id in response")
		}

		suite.cleanup([]string{}, []string{body["region_id"]})
	})
}

func TestRegionHandler_Create_CityWithCountyParent(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createcitysu", models.TierPostcard, true)
	stateRegion := suite.createTestRegion("City Parent State", models.RegionTypeState, nil)
	countyRegion := suite.createTestRegion("City Parent County", models.RegionTypeCounty, &stateRegion.ID)
	defer suite.cleanup([]string{superuser.ID}, []string{countyRegion.ID, stateRegion.ID})

	t.Run("superuser can create city with county parent", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name":             "Test City",
			"type":             models.RegionTypeCity,
			"parent_region_id": countyRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		suite.cleanup([]string{}, []string{body["region_id"]})
	})
}

func TestRegionHandler_Create_NonPostcardVerifiedForbidden(t *testing.T) {
	suite := setupRegionTestSuite(t)

	unverifiedUser, _ := suite.createTestUser("createunverified", models.TierVouched, false)
	defer suite.cleanup([]string{unverifiedUser.ID}, []string{})

	t.Run("non-postcard-verified user gets 403", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "Forbidden Region",
			"type": models.RegionTypeState,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           unverifiedUser.ID,
			Email:            unverifiedUser.Email,
			Username:         unverifiedUser.Username,
			VerificationTier: unverifiedUser.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Create_PostcardOnlyForbidden(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create user with postcard but no vouch verification
	postcardOnlyUser, _ := suite.createTestUser("createpostcardonly", models.TierPostcard, false)
	// Explicitly clear vouch verification to test postcard-only case
	_ = suite.userRepo.SetVouchVerified(context.Background(), postcardOnlyUser.ID, false)
	defer suite.cleanup([]string{postcardOnlyUser.ID}, []string{})

	t.Run("postcard-only user (no vouch) gets 403", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "Forbidden Region",
			"type": models.RegionTypeState,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           postcardOnlyUser.ID,
			Email:            postcardOnlyUser.Email,
			Username:         postcardOnlyUser.Username,
			VerificationTier: postcardOnlyUser.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Create_RevokedAdminForbidden(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create user with both verifications and make them admin
	user, _ := suite.createTestUser("createrevokedadmin", models.TierPostcard, false)
	region := suite.createTestRegion("Parent Region", models.RegionTypeState, nil)
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	defer suite.cleanup([]string{user.ID}, []string{region.ID})

	t.Run("admin with revoked vouch cannot create region", func(t *testing.T) {
		// Revoke vouch verification and admin status
		_ = suite.userRepo.SetVouchVerified(ctx, user.ID, false)
		_ = suite.regionRepo.ClearAdminFromAllUserRegions(ctx, user.ID)

		reqBody := map[string]interface{}{
			"name":      "New Region",
			"type":      models.RegionTypeCity,
			"parent_id": region.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           user.ID,
			Email:            user.Email,
			Username:         user.Username,
			VerificationTier: user.VerificationTier,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Create_MissingName(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createmissingname", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("missing name returns 400", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"type": models.RegionTypeState,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if msg, ok := body["message"].(string); ok {
			if msg != "Community name is required" {
				t.Errorf("Expected 'Community name is required', got '%s'", msg)
			}
		}
	})
}

func TestRegionHandler_Create_MissingGeometry(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createmissinggeom", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("missing geometry returns 400", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "No Geometry Region",
			"type": models.RegionTypeState,
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if msg, ok := body["message"].(string); ok {
			if msg != "Community geometry is required" {
				t.Errorf("Expected 'Community geometry is required', got '%s'", msg)
			}
		}
	})
}

func TestRegionHandler_Create_InvalidParentHierarchy(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createbadhier", models.TierPostcard, true)
	stateRegion := suite.createTestRegion("Bad Hierarchy State", models.RegionTypeState, nil)
	defer suite.cleanup([]string{superuser.ID}, []string{stateRegion.ID})

	t.Run("county with non-state parent returns 400", func(t *testing.T) {
		// Create a city first (wrong parent type for county)
		cityRegion := suite.createTestRegion("Wrong Parent City", models.RegionTypeCity, nil)
		defer suite.cleanup([]string{}, []string{cityRegion.ID})

		reqBody := map[string]interface{}{
			"name":             "Bad County",
			"type":             models.RegionTypeCounty,
			"parent_region_id": cityRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if msg, ok := body["message"].(string); ok {
			if msg != "county regions must have a state parent" {
				t.Errorf("Expected 'county regions must have a state parent', got '%s'", msg)
			}
		}
	})

	t.Run("state with parent returns 400", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name":             "Bad State",
			"type":             models.RegionTypeState,
			"parent_region_id": stateRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if msg, ok := body["message"].(string); ok {
			if msg != "state regions cannot have a parent region" {
				t.Errorf("Expected 'state regions cannot have a parent region', got '%s'", msg)
			}
		}
	})

	t.Run("locality with city parent is accepted", func(t *testing.T) {
		// Create a city region
		cityRegion := suite.createTestRegion("Locality Test City", models.RegionTypeCity, &stateRegion.ID)
		defer suite.cleanup([]string{}, []string{cityRegion.ID})

		reqBody := map[string]interface{}{
			"name":             "Valid Locality",
			"type":             models.RegionTypeLocality,
			"parent_region_id": cityRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"]})
		}
	})

	t.Run("neighborhood with locality parent is accepted", func(t *testing.T) {
		// Create a city and locality for the test
		cityRegion := suite.createTestRegion("Neighborhood Test City", models.RegionTypeCity, &stateRegion.ID)
		localityRegion := suite.createTestRegion("Neighborhood Test Locality", models.RegionTypeLocality, &cityRegion.ID)
		defer suite.cleanup([]string{}, []string{localityRegion.ID, cityRegion.ID})

		reqBody := map[string]interface{}{
			"name":             "Valid Neighborhood",
			"type":             models.RegionTypeNeighborhood,
			"parent_region_id": localityRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"]})
		}
	})

	t.Run("neighborhood with city parent is still accepted", func(t *testing.T) {
		// Create a city region
		cityRegion := suite.createTestRegion("Neighborhood City Test", models.RegionTypeCity, &stateRegion.ID)
		defer suite.cleanup([]string{}, []string{cityRegion.ID})

		reqBody := map[string]interface{}{
			"name":             "Neighborhood Under City",
			"type":             models.RegionTypeNeighborhood,
			"parent_region_id": cityRegion.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["region_id"] != "" {
			suite.cleanup([]string{}, []string{body["region_id"]})
		}
	})
}

func TestRegionHandler_Create_ForeignParentRejected(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user (needs both postcard and vouch verification)
	adminUser, _ := suite.createTestUser("foreignparentadmin", models.TierPostcard, false)
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

	// Create two separate state regions with different admins
	state1GeoJSON := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
	state1 := suite.createTestRegionWithGeometry("Admin State 1", models.RegionTypeState, nil, state1GeoJSON)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, state1.ID, true)

	state2GeoJSON := `{"type":"Polygon","coordinates":[[[-119.0,35.0],[-117.0,35.0],[-117.0,37.0],[-119.0,37.0],[-119.0,35.0]]]}`
	state2 := suite.createTestRegionWithGeometry("Foreign State 2", models.RegionTypeState, nil, state2GeoJSON)

	// Create a city under state1 so we have a valid parent
	city1GeoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-121.5,37.5],[-121.5,38.5],[-122.5,38.5],[-122.5,37.5]]]}`
	city1 := suite.createTestRegionWithGeometry("City 1", models.RegionTypeCity, &state1.ID, city1GeoJSON)

	// Create a city under state2 (where user is NOT admin)
	// Foreign parent geometry contains the new shape, so only the authority check can reject it
	city2GeoJSON := `{"type":"Polygon","coordinates":[[[-122.6,37.6],[-122.1,37.6],[-122.1,37.9],[-122.6,37.9],[-122.6,37.6]]]}`
	city2 := suite.createTestRegionWithGeometry("City 2", models.RegionTypeCity, &state2.ID, city2GeoJSON)

	defer suite.cleanup([]string{adminUser.ID}, []string{state1.ID, state2.ID, city1.ID, city2.ID})

	t.Run("cannot create sub-region under foreign parent", func(t *testing.T) {
		// Create geometry inside city1 (where user is admin) but specify city2 (foreign) as parent
		// This is the security issue: user tries to claim admin of city2 by creating a sub-region under it
		reqBody := map[string]interface{}{
			"name":             "Malicious Neighborhood",
			"type":             models.RegionTypeNeighborhood,
			"parent_region_id": city2.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.3, 37.7}, {-122.2, 37.7}, {-122.2, 37.8}, {-122.3, 37.8}, {-122.3, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["error"] != "forbidden" {
			t.Errorf("Expected forbidden error, got '%s'", body["error"])
		}
	})
}

func TestRegionHandler_Create_NonContainingParentRejected(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user
	adminUser, _ := suite.createTestUser("containmentadmin", models.TierPostcard, false)
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

	// Create a state region
	stateGeoJSON := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
	state := suite.createTestRegionWithGeometry("Containment State", models.RegionTypeState, nil, stateGeoJSON)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, state.ID, true)

	// Create a city that is within the state
	cityGeoJSON := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-121.5,37.5],[-121.5,38.5],[-122.5,38.5],[-122.5,37.5]]]}`
	city := suite.createTestRegionWithGeometry("Containment City", models.RegionTypeCity, &state.ID, cityGeoJSON)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, city.ID, true)

	defer suite.cleanup([]string{adminUser.ID}, []string{state.ID, city.ID})

	t.Run("cannot create region outside parent bounds", func(t *testing.T) {
		// Create geometry inside the state (user's admin region) but outside the city parent
		// The geometry is at -121.2 which is east of the city (-122.5 to -121.5) but within the state (-123 to -121)
		reqBody := map[string]interface{}{
			"name":             "Outside City Neighborhood",
			"type":             models.RegionTypeNeighborhood,
			"parent_region_id": city.ID,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-121.2, 37.7}, {-121.1, 37.7}, {-121.1, 37.8}, {-121.2, 37.8}, {-121.2, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["error"] != "containment_error" {
			t.Errorf("Expected containment_error, got '%s'", body["error"])
		}
	})
}

func TestRegionHandler_Create_AutoCreateParentSecurityBypass(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create admin user with full verification
	adminUser, _ := suite.createTestUser("autocreateadmin", models.TierPostcard, false)
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

	// Create State A where user is admin (neighborhood in this state)
	stateAGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
	stateA := suite.createTestRegionWithGeometry("State A", models.RegionTypeState, nil, stateAGeo)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, stateA.ID, true)

	// Create neighborhood in State A
	neighborhoodGeo := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`
	neighborhood := suite.createTestRegionWithGeometry("User Neighborhood", models.RegionTypeCityBlock, nil, neighborhoodGeo)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, neighborhood.ID, true)

	// Create State B (foreign, existing state)
	stateBGeo := `{"type":"Polygon","coordinates":[[[-119.0,35.0],[-117.0,35.0],[-117.0,37.0],[-119.0,37.0],[-119.0,35.0]]]}`
	stateB := suite.createTestRegionWithGeometry("State B", models.RegionTypeState, nil, stateBGeo)
	// User is NOT admin of State B

	defer suite.cleanup([]string{adminUser.ID}, []string{stateA.ID, stateB.ID, neighborhood.ID})

	t.Run("cannot create city with auto-created county under foreign existing state", func(t *testing.T) {
		// Attack: create a city by auto-creating a county under foreign State B
		// Use state_name="State B" (existing foreign state) and a new county_name
		// The geometry is inside user's admin region (neighborhood in State A)
		// But the auto-created county will be under State B
		reqBody := map[string]interface{}{
			"name":        "Attack City",
			"type":        models.RegionTypeCity,
			"state_name":  "State B", // Foreign existing state
			"county_name": "New County Under B",
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.4, 37.6}, {-122.35, 37.6}, {-122.35, 37.65}, {-122.4, 37.65}, {-122.4, 37.6}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		// Existing foreign state resolved from state_name: caller is not its admin
		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["error"] != "forbidden" {
			t.Errorf("Expected forbidden, got '%v'", body["error"])
		}
	})

	t.Run("cannot create city under existing foreign county resolved by name", func(t *testing.T) {
		foreignCountyGeo := `{"type":"Polygon","coordinates":[[[-119.0,35.0],[-118.0,35.0],[-118.0,36.0],[-119.0,36.0],[-119.0,35.0]]]}`
		foreignCounty := suite.createTestRegionWithGeometry("Foreign County", models.RegionTypeCounty, &stateB.ID, foreignCountyGeo)
		defer suite.cleanup([]string{}, []string{foreignCounty.ID})

		reqBody := map[string]interface{}{
			"name":        "Attack City 2",
			"type":        models.RegionTypeCity,
			"state_name":  "State A",
			"county_name": "Foreign County",
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.4, 37.6}, {-122.35, 37.6}, {-122.35, 37.65}, {-122.4, 37.65}, {-122.4, 37.6}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
		}
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("cannot create county with auto-created foreign state", func(t *testing.T) {
		// Similar attack but for county creation
		// The state doesn't exist in our DB, so it will be created during the request
		// But we use a state name that would normally be in a foreign location
		// Geometry inside user's admin region, but the auto-created state won't contain it
		// For non-superusers, the state_name is ignored and reverse geocoding is used
		suite.mapboxService.GetCountyForCoordinatesFunc = func(ctx context.Context, lat, lng float64, stateName string) (*services.CountyBoundary, error) {
			// Return a county from a different state than the user's admin region
			return &services.CountyBoundary{
				Name:    "Remote County",
				State:   "Remote State",
				GeoJSON: `{"type":"Polygon","coordinates":[[[-123,37],[-121,37],[-121,39],[-123,39],[-123,37]]]}`,
			}, nil
		}

		reqBody := map[string]interface{}{
			"name":       "Attack County",
			"type":       models.RegionTypeCounty,
			"state_name": "Some Remote State",
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.4, 37.6}, {-122.35, 37.6}, {-122.35, 37.65}, {-122.4, 37.65}, {-122.4, 37.6}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		// Non-superusers may not mint new states
		if rec.Code != http.StatusForbidden {
			t.Errorf("Expected status 403, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if body["error"] != "forbidden" {
			t.Errorf("Expected forbidden, got '%v'", body["error"])
		}
	})
}

func TestRegionHandler_Create_CreatorAddedAsAdmin(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createadminadd", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("creator is added as admin of new region", func(t *testing.T) {
		reqBody := map[string]interface{}{
			"name": "Admin Verify Region",
			"type": models.RegionTypeState,
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-122.5, 37.7}, {-122.4, 37.7}, {-122.4, 37.8}, {-122.5, 37.8}, {-122.5, 37.7}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		regionID := body["region_id"]
		defer suite.cleanup([]string{}, []string{regionID})

		// Verify the creator is an admin of the region
		isAdmin, err := suite.regionRepo.IsUserAdmin(context.Background(), superuser.ID, regionID)
		if err != nil {
			t.Fatalf("Failed to check admin status: %v", err)
		}
		if !isAdmin {
			t.Error("Expected creator to be admin of the new region")
		}
	})
}

// =============================================================================
// Update Region Additional Tests
// =============================================================================

func TestRegionHandler_Update_NonexistentRegion(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("updatenonexist", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("nonexistent region returns 404", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/nonexistent-id", bytes.NewReader([]byte(`{"name":"New Name"}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", "nonexistent-uuid-that-does-not-exist")
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestRegionHandler_Update_EmptyName(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("updateemptyname", models.TierPostcard, true)
	region := suite.createTestRegion("Empty Name Test", models.RegionTypeCity, nil)
	defer suite.cleanup([]string{superuser.ID}, []string{region.ID})

	t.Run("empty name returns 400", func(t *testing.T) {
		req := httptest.NewRequest("PUT", "/regions/"+region.ID, bytes.NewReader([]byte(`{"name":""}`)))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", region.ID)
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Update(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("Expected status 400, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)
		if msg, ok := body["message"].(string); ok {
			if msg != "Community name is required" {
				t.Errorf("Expected 'Community name is required', got '%s'", msg)
			}
		}
	})
}

// =============================================================================
// Delete Region Additional Tests
// =============================================================================

func TestRegionHandler_Delete_NonexistentRegion(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("deletenonexist", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("nonexistent region returns 404", func(t *testing.T) {
		req := httptest.NewRequest("DELETE", "/regions/nonexistent-id", nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", "nonexistent-uuid-that-does-not-exist")
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Delete(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// =============================================================================
// Get Region Additional Tests
// =============================================================================

func TestRegionHandler_Get_NonexistentRegion(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("getnonexist", models.TierPostcard, true)
	defer suite.cleanup([]string{superuser.ID}, []string{})

	t.Run("nonexistent region returns 404", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions/nonexistent-id", nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		q := req.URL.Query()
		q.Set("id", "nonexistent-uuid-that-does-not-exist")
		req.URL.RawQuery = q.Encode()

		rec := httptest.NewRecorder()
		suite.handler.Get(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("Expected status 404, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

// =============================================================================
// List Region ?mine=true Tests
// =============================================================================

func TestRegionHandler_List_MineFilter(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create superuser with membership in one region
	superuser, _ := suite.createTestUser("listminesu", models.TierPostcard, true)

	memberRegion := suite.createTestRegion("Mine Region", models.RegionTypeCity, nil)
	otherRegion := suite.createTestRegion("Not Mine Region", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, superuser.ID, memberRegion.ID, false)

	defer suite.cleanup([]string{superuser.ID}, []string{memberRegion.ID, otherRegion.ID})

	t.Run("mine=true returns only user regions even for superuser", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions?mine=true", nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.List(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		regions, ok := body["regions"].([]interface{})
		if !ok {
			t.Fatal("Expected regions array in response")
		}

		foundMemberRegion := false
		foundOtherRegion := false
		for _, r := range regions {
			reg := r.(map[string]interface{})
			if reg["id"] == memberRegion.ID {
				foundMemberRegion = true
			}
			if reg["id"] == otherRegion.ID {
				foundOtherRegion = true
			}
		}

		if !foundMemberRegion {
			t.Error("Expected to find user's member region with mine=true")
		}
		if foundOtherRegion {
			t.Error("Should not see non-member regions with mine=true")
		}
	})

	t.Run("without mine=true superuser sees all regions", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/regions", nil)

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.List(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected status 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&body)

		regions, ok := body["regions"].([]interface{})
		if !ok {
			t.Fatal("Expected regions array in response")
		}

		foundOtherRegion := false
		for _, r := range regions {
			reg := r.(map[string]interface{})
			if reg["id"] == otherRegion.ID {
				foundOtherRegion = true
			}
		}

		if !foundOtherRegion {
			t.Error("Superuser should see all regions without mine=true filter")
		}
	})
}

// TestIsUserAdmin_VouchRevocationClears tests that IsUserAdmin returns false for users
// who don't have both postcard AND vouch verification, even if is_admin = TRUE in the DB
func TestIsUserAdmin_VouchRevocationClears(t *testing.T) {
	suite := setupRegionTestSuite(t)

	// Create a user with postcard verification
	user, _ := suite.createTestUser("vouchrevoke", models.TierPostcard, false)
	region := suite.createTestRegion("Test Region", models.RegionTypeState, nil)

	// Explicitly clear vouch verification to test the negative case
	err := suite.userRepo.SetVouchVerified(context.Background(), user.ID, false)
	if err != nil {
		t.Fatalf("Failed to clear vouch verified: %v", err)
	}

	// Manually add user to region as admin (simulating is_admin=TRUE but vouch_verified=FALSE)
	err = suite.regionRepo.AddUserToRegion(context.Background(), user.ID, region.ID, true)
	if err != nil {
		t.Fatalf("Failed to add user to region: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID})

	t.Run("IsUserAdmin returns false when user lacks vouch verification", func(t *testing.T) {
		// Even though is_admin = TRUE in DB, user is not vouch verified
		isAdmin, err := suite.regionRepo.IsUserAdmin(context.Background(), user.ID, region.ID)
		if err != nil {
			t.Fatalf("Failed to check IsUserAdmin: %v", err)
		}

		if isAdmin {
			t.Error("Expected IsUserAdmin to return false for user without vouch verification")
		}
	})

	t.Run("IsUserAdmin returns true when user has both verifications", func(t *testing.T) {
		// Grant vouch verification to the user
		err := suite.userRepo.SetVouchVerified(context.Background(), user.ID, true)
		if err != nil {
			t.Fatalf("Failed to set vouch verified: %v", err)
		}

		isAdmin, err := suite.regionRepo.IsUserAdmin(context.Background(), user.ID, region.ID)
		if err != nil {
			t.Fatalf("Failed to check IsUserAdmin: %v", err)
		}

		if !isAdmin {
			t.Error("Expected IsUserAdmin to return true after granting vouch verification")
		}
	})
}

func TestRegionHandler_Create_CountyNameDuplicationWithAutoParent(t *testing.T) {
	suite := setupRegionTestSuite(t)

	superuser, _ := suite.createTestUser("createcountydupsu", models.TierPostcard, true)

	t.Run("same county name in different states creates distinct regions via auto-parent", func(t *testing.T) {
		// Create two distinct states
		state1Geo := `{"type":"Polygon","coordinates":[[[-119,38],[-115,38],[-115,42],[-119,42],[-119,38]]]}`
		state1 := suite.createTestRegionWithGeometry("StateDupTest1", models.RegionTypeState, nil, state1Geo)

		state2Geo := `{"type":"Polygon","coordinates":[[[-122,46],[-118,46],[-118,48],[-122,48],[-122,46]]]}`
		state2 := suite.createTestRegionWithGeometry("StateDupTest2", models.RegionTypeState, nil, state2Geo)
		defer suite.cleanup([]string{superuser.ID}, []string{state1.ID, state2.ID})

		// Configure mapbox mock to return same county name for different coordinates
		suite.mapboxService.Reset()
		suite.mapboxService.GetCountyForCoordinatesFunc = func(ctx context.Context, lat, lng float64, stateName string) (*services.CountyBoundary, error) {
			// calculateGeometryCentroid averages all vertices including the closing point
			// For polygon [(-118, 39), (-116, 39), (-116, 41), (-118, 41), (-118, 39)]:
			// centroid = ((39+39+41+41+39)/5, (-118-116-116-118-118)/5) = (39.8, -117.2)
			if lat == 39.8 && lng == -117.2 {
				return &services.CountyBoundary{
					Name:    "DupCountyName",
					State:   "StateDupTest1",
					GeoJSON: `{"type":"Polygon","coordinates":[[[-120,38],[-116,38],[-116,42],[-120,42],[-120,38]]]}`,
				}, nil
			}
			// For polygon [(-121, 46), (-119, 46), (-119, 48), (-121, 48), (-121, 46)]:
			// centroid = ((46+46+48+48+46)/5, (-121-119-119-121-121)/5) = (46.8, -120.2)
			if lat == 46.8 && lng == -120.2 {
				return &services.CountyBoundary{
					Name:    "DupCountyName",
					State:   "StateDupTest2",
					GeoJSON: `{"type":"Polygon","coordinates":[[[-121,46],[-119,46],[-119,48],[-121,48],[-121,46]]]}`,
				}, nil
			}
			return nil, fmt.Errorf("unexpected coordinates: %f, %f", lat, lng)
		}

		// Create first city with auto-parent detection
		// Geometry centroid must be (40, -117) to match the mock
		// Rectangle vertices: [(-118, 39), (-116, 39), (-116, 41), (-118, 41)]
		reqBody1 := map[string]interface{}{
			"name":        "CityInCounty1",
			"type":        models.RegionTypeCity,
			"county_name": "DupCountyName",
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-118, 39}, {-116, 39}, {-116, 41}, {-118, 41}, {-118, 39}}},
			},
		}

		bodyBytes1, _ := json.Marshal(reqBody1)
		req1 := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes1))
		req1.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           superuser.ID,
			Email:            superuser.Email,
			Username:         superuser.Username,
			VerificationTier: superuser.VerificationTier,
			IsSuperuser:      true,
		}
		ctx1 := middleware.ContextWithUser(req1.Context(), claims)
		req1 = req1.WithContext(ctx1)

		rec1 := httptest.NewRecorder()
		suite.handler.Create(rec1, req1)

		if rec1.Code != http.StatusCreated {
			t.Fatalf("Expected status 201 for first city, got %d: %s", rec1.Code, rec1.Body.String())
		}

		var body1 map[string]string
		_ = json.NewDecoder(rec1.Body).Decode(&body1)
		cityID1 := body1["region_id"]
		if cityID1 == "" {
			t.Fatal("Expected region_id in first response")
		}
		defer suite.cleanup([]string{}, []string{cityID1})

		// Get the auto-created county for state1
		county1, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "DupCountyName", models.RegionTypeCounty, state1.ID)
		if err != nil {
			t.Fatalf("Failed to get first county: %v", err)
		}
		if county1 == nil {
			t.Fatal("Expected to find DupCountyName scoped to state1")
		}
		defer suite.cleanup([]string{}, []string{county1.ID})

		// Create second city with auto-parent detection
		// Geometry centroid must be (47, -120) to match the mock
		// Rectangle vertices: [(-121, 46), (-119, 46), (-119, 48), (-121, 48)]
		reqBody2 := map[string]interface{}{
			"name":        "CityInCounty2",
			"type":        models.RegionTypeCity,
			"county_name": "DupCountyName",
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-121, 46}, {-119, 46}, {-119, 48}, {-121, 48}, {-121, 46}}},
			},
		}

		bodyBytes2, _ := json.Marshal(reqBody2)
		req2 := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes2))
		req2.Header.Set("Content-Type", "application/json")

		ctx2 := middleware.ContextWithUser(req2.Context(), claims)
		req2 = req2.WithContext(ctx2)

		rec2 := httptest.NewRecorder()
		suite.handler.Create(rec2, req2)

		if rec2.Code != http.StatusCreated {
			t.Fatalf("Expected status 201 for second city, got %d: %s", rec2.Code, rec2.Body.String())
		}

		var body2 map[string]string
		_ = json.NewDecoder(rec2.Body).Decode(&body2)
		cityID2 := body2["region_id"]
		if cityID2 == "" {
			t.Fatal("Expected region_id in second response")
		}
		defer suite.cleanup([]string{}, []string{cityID2})

		// Get the auto-created county for state2
		county2, err := suite.regionRepo.GetByNameTypeAndParent(context.Background(), "DupCountyName", models.RegionTypeCounty, state2.ID)
		if err != nil {
			t.Fatalf("Failed to get second county: %v", err)
		}
		if county2 == nil {
			t.Fatal("Expected to find DupCountyName scoped to state2")
		}
		defer suite.cleanup([]string{}, []string{county2.ID})

		// Verify the two counties are distinct
		if county1.ID == county2.ID {
			t.Errorf("Expected two distinct county regions, but got same ID: %s", county1.ID)
		}

		// Verify they have different parent states
		if county1.ParentRegionID != nil && county2.ParentRegionID != nil {
			if *county1.ParentRegionID == *county2.ParentRegionID {
				t.Errorf("Expected counties to have different parents, but both are under %s", *county1.ParentRegionID)
			}
		}

		// Verify counties are under the correct states
		if county1.ParentRegionID == nil || *county1.ParentRegionID != state1.ID {
			t.Errorf("Expected first county to be under state1 (ID: %s), but parent is %v", state1.ID, county1.ParentRegionID)
		}
		if county2.ParentRegionID == nil || *county2.ParentRegionID != state2.ID {
			t.Errorf("Expected second county to be under state2 (ID: %s), but parent is %v", state2.ID, county2.ParentRegionID)
		}
	})

	t.Run("non-superuser caller-supplied state/county names are ignored in auto-parent city creation", func(t *testing.T) {
		// Create a non-superuser admin
		adminUser, _ := suite.createTestUser("nonsupercountytest", models.TierPostcard, false)
		ctx := context.Background()
		_, _ = suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE, vouch_verified = TRUE WHERE id = ?", adminUser.ID)

		// Create two states for our test
		state1Geo := `{"type":"Polygon","coordinates":[[[-119,38],[-114,38],[-114,42],[-119,42],[-119,38]]]}`
		state1 := suite.createTestRegionWithGeometry("NonSuperState1", models.RegionTypeState, nil, state1Geo)

		state2Geo := `{"type":"Polygon","coordinates":[[[-122,46],[-118,46],[-118,48],[-122,48],[-122,46]]]}`
		state2 := suite.createTestRegionWithGeometry("NonSuperState2", models.RegionTypeState, nil, state2Geo)

		// Add the non-superuser as admin of state1 only
		_ = suite.regionRepo.AddUserToRegion(ctx, adminUser.ID, state1.ID, true)
		defer suite.cleanup([]string{adminUser.ID}, []string{state1.ID, state2.ID})

		// Reset and configure mock: call the API with state1's centroid but claim it's in state2
		suite.mapboxService.Reset()
		suite.mapboxService.GetCountyForCoordinatesFunc = func(ctx context.Context, lat, lng float64, stateName string) (*services.CountyBoundary, error) {
			// Regardless of what caller says, return the geocoded state and county
			// For centroid (39.8, -117.2), return a county from state1
			if lat == 39.8 && lng == -117.2 {
				return &services.CountyBoundary{
					Name:    "NonSuperCounty",
					State:   "NonSuperState1",
					GeoJSON: `{"type":"Polygon","coordinates":[[[-120,38],[-114,38],[-114,42],[-120,42],[-120,38]]]}`,
				}, nil
			}
			return nil, fmt.Errorf("unexpected coordinates: %f, %f", lat, lng)
		}
		// The auto-created county takes its stored geometry from GetCountyBoundary;
		// it must strictly contain the city polygon and lie within state1.
		suite.mapboxService.GetCountyBoundaryFunc = func(ctx context.Context, countyName, stateName string, lat, lng float64) (*services.CountyBoundary, error) {
			return &services.CountyBoundary{
				Name:    "NonSuperCounty",
				State:   "NonSuperState1",
				GeoJSON: `{"type":"Polygon","coordinates":[[[-118.5,38.5],[-115.5,38.5],[-115.5,41.5],[-118.5,41.5],[-118.5,38.5]]]}`,
			}, nil
		}

		// Create city as non-superuser: try to trick it by supplying state2 name (which user is NOT admin of)
		// But the geometry's centroid is in state1 (which user IS admin of)
		// Expected: geocoder wins, city is created under state1/county found from coordinates
		reqBody := map[string]interface{}{
			"name":        "CityNonSuper",
			"type":        models.RegionTypeCity,
			"state_name":  "NonSuperState2", // Caller tries to use state2 (not admin)
			"county_name": "FakeDupCounty",  // Caller provides fake name
			"geometry": map[string]interface{}{
				"type":        "Polygon",
				"coordinates": [][][]float64{{{-118, 39}, {-116, 39}, {-116, 41}, {-118, 41}, {-118, 39}}},
			},
		}

		bodyBytes, _ := json.Marshal(reqBody)
		req := httptest.NewRequest("POST", "/regions", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")

		claims := &middleware.Claims{
			UserID:           adminUser.ID,
			Email:            adminUser.Email,
			Username:         adminUser.Username,
			VerificationTier: adminUser.VerificationTier,
			PostcardVerified: true,
			VouchVerified:    true,
			IsSuperuser:      false,
		}
		ctx = middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.Create(rec, req)

		// Request should succeed: geocoder-derived state/county are used (state1, NonSuperCounty)
		if rec.Code != http.StatusCreated {
			t.Fatalf("Expected status 201, got %d: %s", rec.Code, rec.Body.String())
		}

		var body map[string]string
		_ = json.NewDecoder(rec.Body).Decode(&body)
		cityID := body["region_id"]
		if cityID == "" {
			t.Fatal("Expected region_id in response")
		}
		defer suite.cleanup([]string{}, []string{cityID})

		// Verify county was created under state1 (geocoder result), not state2 (caller's attempt)
		county, err := suite.regionRepo.GetByNameTypeAndParent(ctx, "NonSuperCounty", models.RegionTypeCounty, state1.ID)
		if err != nil {
			t.Fatalf("Failed to get county: %v", err)
		}
		if county == nil {
			t.Fatal("Expected to find NonSuperCounty scoped to state1 (geocoder result)")
		}
		defer suite.cleanup([]string{}, []string{county.ID})

		// Verify there is NO county under state2 with this name (caller's attempt was ignored)
		countyState2, _ := suite.regionRepo.GetByNameTypeAndParent(ctx, "NonSuperCounty", models.RegionTypeCounty, state2.ID)
		if countyState2 != nil {
			t.Errorf("Expected NO county under state2, but found one: %s", countyState2.ID)
		}
	})
}
