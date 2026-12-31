package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
	"github.com/opencrr/communityrapidresponse.net/internal/testutil"
)

type GroupTestSuite struct {
	t                    *testing.T
	db                   *database.DB
	groupRepo            *database.GroupRepository
	signalGroupRepo      *database.SignalGroupRepository
	regionRepo           *database.RegionRepository
	userRepo             *database.UserRepository
	auditRepo            *database.AuditRepository
	encryptedSecretRepo  *database.EncryptedSecretRepository
	handler              *GroupHandler
	jwtAuth              *middleware.JWTAuth
}

func setupGroupTestSuite(t *testing.T) *GroupTestSuite {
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

	groupRepo := database.NewGroupRepository(db)
	signalGroupRepo := database.NewSignalGroupRepository(db)
	regionRepo := database.NewRegionRepository(db)
	userRepo := database.NewUserRepository(db)
	auditRepo := database.NewAuditRepository(db)
	meshtasticChannelRepo := database.NewMeshtasticChannelRepository(db)
	encryptedSecretRepo := database.NewEncryptedSecretRepository(db)
	handler := NewGroupHandler(db, groupRepo, signalGroupRepo, meshtasticChannelRepo, regionRepo, userRepo, auditRepo, encryptedSecretRepo)
	handler.SetGroupHistoryRepository(database.NewGroupHistoryRepository(db))

	jwtConfig := &config.JWTConfig{
		Secret:          "test_secret_key_at_least_32_characters_long",
		ExpirationHours: 24,
		Issuer:          "test_issuer",
	}
	jwtAuth := middleware.NewJWTAuth(jwtConfig)

	suite := &GroupTestSuite{
		t:                   t,
		db:                  db,
		groupRepo:           groupRepo,
		signalGroupRepo:     signalGroupRepo,
		regionRepo:          regionRepo,
		userRepo:            userRepo,
		auditRepo:           auditRepo,
		encryptedSecretRepo: encryptedSecretRepo,
		handler:             handler,
		jwtAuth:             jwtAuth,
	}

	t.Cleanup(func() {
		_ = db.Close()
	})

	return suite
}

func boolPtr(b bool) *bool {
	return &b
}

func (s *GroupTestSuite) createTestUser(username string, tier models.VerificationTier, isSuperuser bool) *models.User {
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
	return user
}

func (s *GroupTestSuite) createPostcardVerifiedUser(username string) *models.User {
	ctx := context.Background()
	user := &models.User{
		Username:         username,
		Email:            username + "@test.com",
		PasswordHash:     "hashedpassword",
		VerificationTier: models.TierPostcard,
		PostcardVerified: true,
	}
	err := s.userRepo.Create(ctx, user)
	if err != nil {
		s.t.Fatalf("Failed to create postcard-verified test user: %v", err)
	}
	return user
}

func (s *GroupTestSuite) createTestRegion(name string, regionType models.RegionType, parentID *string) *models.GeographicRegion {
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

func (s *GroupTestSuite) claimsForUser(user *models.User) *middleware.Claims {
	return &middleware.Claims{
		UserID:           user.ID,
		Email:            user.Email,
		Username:         user.Username,
		VerificationTier: user.VerificationTier,
		VouchVerified:    user.VouchVerified,
		PostcardVerified: user.PostcardVerified,
		IsSuperuser:      user.IsSuperuser,
	}
}

func (s *GroupTestSuite) cleanup(userIDs, regionIDs, groupIDs []string) {
	ctx := context.Background()
	for _, id := range groupIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM topic_board_postings WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_blocks WHERE blocker_group_id = ? OR blocked_group_id = ?", id, id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_resources WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_trust_vouches WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_invite_links WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_invitations WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_topic_tags WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_regions WHERE group_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", id)
	}
	for _, id := range regionIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_regions WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", id)
	}
	for _, id := range userIDs {
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_invitations WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM group_members WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM user_regions WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM audit_log WHERE user_id = ?", id)
		_, _ = s.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id)
	}
}

// --- Create Tests ---

func TestGroupHandler_Create_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createPostcardVerifiedUser("grpcreate_ok")
	region := suite.createTestRegion("GrpTestRegion1", models.RegionTypeCity, nil)

	// Make user a member of the region
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	body := models.CreateGroupRequest{
		Name:       "Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var created models.Group
	_ = json.NewDecoder(rec.Body).Decode(&created)
	if created.ID == "" {
		t.Error("Expected group ID in response")
	}
	if created.Name != "Test Group" {
		t.Errorf("Expected name 'Test Group', got '%s'", created.Name)
	}

	// Cleanup created group
	suite.cleanup(nil, nil, []string{created.ID})
}

func TestGroupHandler_Create_UnverifiedUser(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpcreate_unverified", models.TierUnverified, false)
	region := suite.createTestRegion("GrpTestRegion2", models.RegionTypeCity, nil)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	body := models.CreateGroupRequest{
		Name:       "Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Create_MissingName(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createPostcardVerifiedUser("grpcreate_noname")
	region := suite.createTestRegion("GrpTestRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	body := map[string]interface{}{
		"name":       "ab", // too short
		"visibility": "unlisted",
		"region_ids": []string{region.ID},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Create_NoRegionIDs(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createPostcardVerifiedUser("grpcreate_noregion")

	defer suite.cleanup([]string{user.ID}, nil, nil)

	claims := suite.claimsForUser(user)
	body := map[string]interface{}{
		"name":       "Valid Name",
		"visibility": "unlisted",
		"region_ids": []string{},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Create_NotRegionMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createPostcardVerifiedUser("grpcreate_notmember")
	region := suite.createTestRegion("GrpTestRegion4", models.RegionTypeCity, nil)
	// Deliberately NOT adding user to region

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	body := models.CreateGroupRequest{
		Name:       "Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- Get Tests ---

func TestGroupHandler_Get_MemberSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpget_member", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpGetRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	// Create a group via repo
	createReq := &models.CreateGroupRequest{
		Name:       "Get Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)

	req := httptest.NewRequest("GET", "/groups/"+group.ID, nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Get(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result models.GroupWithDetails
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if result.Name != "Get Test Group" {
		t.Errorf("Expected name 'Get Test Group', got '%s'", result.Name)
	}
	if !result.IsUserMember {
		t.Error("Expected IsUserMember to be true")
	}
}

func TestGroupHandler_Get_UnlistedNonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpget_creator", models.TierVouched, false)
	creator.VouchVerified = true
	outsider := suite.createTestUser("grpget_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpGetRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Secret Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{creator.ID, outsider.ID}, []string{region.ID}, []string{group.ID})

	// Outsider tries to view unlisted group
	claims := suite.claimsForUser(outsider)

	req := httptest.NewRequest("GET", "/groups/"+group.ID, nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Get(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("Expected 404 for unlisted group non-member, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Get_ListedActiveNonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpget_listed_creator", models.TierVouched, false)
	creator.VouchVerified = true
	viewer := suite.createTestUser("grpget_listed_viewer", models.TierVouched, false)
	viewer.VouchVerified = true
	region := suite.createTestRegion("GrpGetRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Public Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Force status to active and visibility to listed for this test
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group.ID)

	defer suite.cleanup([]string{creator.ID, viewer.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(viewer)

	req := httptest.NewRequest("GET", "/groups/"+group.ID, nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Get(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Expected 200 for listed active group, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- Update Tests ---

func TestGroupHandler_Update_AdminSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpupd_admin", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpUpdRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Update Me",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)
	newName := "Updated Group Name"
	updateBody := models.UpdateGroupRequest{
		Name: &newName,
	}
	bodyBytes, _ := json.Marshal(updateBody)

	req := httptest.NewRequest("PUT", "/groups/"+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Update(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Update_NonAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpupd_creator", models.TierVouched, false)
	creator.VouchVerified = true
	outsider := suite.createTestUser("grpupd_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpUpdRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "No Touch",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{creator.ID, outsider.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(outsider)
	newName := "Hacked"
	updateBody := models.UpdateGroupRequest{Name: &newName}
	bodyBytes, _ := json.Marshal(updateBody)

	req := httptest.NewRequest("PUT", "/groups/"+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Update(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Update_ProvisionalCannotBeListed(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpupd_prov", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpUpdRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Still Provisional",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)
	listed := "listed"
	updateBody := models.UpdateGroupRequest{Visibility: &listed}
	bodyBytes, _ := json.Marshal(updateBody)

	req := httptest.NewRequest("PUT", "/groups/"+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Update(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- Delete Tests ---

func TestGroupHandler_Delete_SuperuserSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	superuser := suite.createTestUser("grpdel_super", models.TierPostcard, true)
	creator := suite.createTestUser("grpdel_creator", models.TierVouched, false)
	creator.VouchVerified = true
	region := suite.createTestRegion("GrpDelRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Delete Me",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{superuser.ID, creator.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(superuser)

	req := httptest.NewRequest("DELETE", "/groups/"+group.ID, nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Delete(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Delete_NonSuperuser(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpdel_regular", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpDelRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Cant Delete",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)

	req := httptest.NewRequest("DELETE", "/groups/"+group.ID, nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Delete(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- ListMembers Tests ---

func TestGroupHandler_ListMembers_MemberSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpmem_member", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpMemRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Members Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/members", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListMembers(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.GroupMemberWithUser
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if len(result["members"]) != 1 {
		t.Errorf("Expected 1 member, got %d", len(result["members"]))
	}
}

func TestGroupHandler_ListMembers_NonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpmem_creator", models.TierVouched, false)
	creator.VouchVerified = true
	outsider := suite.createTestUser("grpmem_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpMemRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Private Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{creator.ID, outsider.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(outsider)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/members", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListMembers(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- Leave Tests ---

func TestGroupHandler_Leave_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpleave_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpleave_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpLeaveRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Leave Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add second member
	err = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// Member leaves
	claims := suite.claimsForUser(member)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/leave", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Leave(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify member is gone
	isMember, _ := suite.groupRepo.IsUserMember(context.Background(), group.ID, member.ID)
	if isMember {
		t.Error("Expected member to no longer be in group")
	}
}

func TestGroupHandler_Leave_LastAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpleave_lastadmin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpLeaveRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Solo Admin Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/leave", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Leave(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	var body map[string]string
	_ = json.NewDecoder(rec.Body).Decode(&body)
	if body["error"] != "last_admin" {
		t.Errorf("Expected error 'last_admin', got '%s'", body["error"])
	}
}

func TestGroupHandler_Leave_NotMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpleave_creator2", models.TierVouched, false)
	creator.VouchVerified = true
	outsider := suite.createTestUser("grpleave_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpLeaveRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Not Your Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{creator.ID, outsider.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(outsider)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/leave", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Leave(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- List Tests ---

func TestGroupHandler_List_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grplist_user", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpListRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "My Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)

	req := httptest.NewRequest("GET", "/groups", nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.List(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.GroupWithDetails
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if len(result["groups"]) < 1 {
		t.Error("Expected at least 1 group in list")
	}
}

// --- Browse Tests ---

func TestGroupHandler_Browse_RegionVerifiedWithoutVouchGetsDiscoverable(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	user := suite.createPostcardVerifiedUser("grpbrowse_user")
	if user.VouchVerified {
		t.Fatal("test user must not be vouch-verified")
	}
	regionA := suite.createTestRegion("GrpBrowseRegionA", models.RegionTypeCity, nil)
	regionB := suite.createTestRegion("GrpBrowseRegionB", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, regionA.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Discoverable Browse Group",
		Visibility: "listed",
		RegionIDs:  []string{regionB.ID},
	}, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	defer suite.cleanup([]string{user.ID}, []string{regionA.ID, regionB.ID}, []string{group.ID})

	_, err = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed', discoverable_by_unverified = TRUE WHERE id = ?", group.ID)
	if err != nil {
		t.Fatalf("Failed to update group: %v", err)
	}
	sg := &models.SignalGroup{
		OwnerGroupID: &group.ID,
		GroupName:    "Open Chat",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &user.ID,
	}
	if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Failed to create open signal group: %v", err)
	}

	req := httptest.NewRequest("GET", "/groups/browse?region_id="+regionA.ID, nil)
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(user)))
	rec := httptest.NewRecorder()
	suite.handler.Browse(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result struct {
		Groups []models.GroupWithDetails `json:"groups"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	found := false
	for _, g := range result.Groups {
		if g.ID == group.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("Expected discoverable group %s in browse results for non-vouched verified member", group.ID)
	}
}

// --- CreateInviteLink Tests ---

func TestGroupHandler_CreateInviteLink_AdminSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinvlink_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpInvLinkRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Invite Link Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invite-links", nil)
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInviteLink(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var link models.GroupInviteLink
	_ = json.NewDecoder(rec.Body).Decode(&link)
	if link.Token == "" {
		t.Error("Expected non-empty token in response")
	}
	if link.GroupID != group.ID {
		t.Errorf("Expected group_id %s, got %s", group.ID, link.GroupID)
	}
}

func TestGroupHandler_CreateInviteLink_NonAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpinvlink_creator", models.TierVouched, false)
	creator.VouchVerified = true
	outsider := suite.createTestUser("grpinvlink_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpInvLinkRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "No Invite For You",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{creator.ID, outsider.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(outsider)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invite-links", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInviteLink(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- JoinViaLink Tests ---

func TestGroupHandler_JoinViaLink_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpjoin_admin", models.TierVouched, false)
	admin.VouchVerified = true
	joiner := suite.createTestUser("grpjoin_joiner", models.TierVouched, false)
	joiner.VouchVerified = true
	region := suite.createTestRegion("GrpJoinRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, joiner.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Join Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	linkReq := &models.CreateInviteLinkRequest{}
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, linkReq)
	if err != nil {
		t.Fatalf("Failed to create invite link: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, joiner.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(joiner)

	reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var joinResp struct {
		GroupID string `json:"group_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &joinResp); err != nil {
		t.Fatalf("Failed to decode join response: %v", err)
	}
	if joinResp.GroupID != group.ID {
		t.Errorf("Expected group_id %q in join response, got %q", group.ID, joinResp.GroupID)
	}

	// Verify membership
	isMember, _ := suite.groupRepo.IsUserMember(context.Background(), group.ID, joiner.ID)
	if !isMember {
		t.Error("Expected joiner to be a member of the group")
	}
}

func TestGroupHandler_JoinViaLink_UnverifiedUserCanJoin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpjoin_admin2", models.TierVouched, false)
	admin.VouchVerified = true
	unverified := suite.createTestUser("grpjoin_unverified", models.TierUnverified, false)
	region := suite.createTestRegion("GrpJoinRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Open To All",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	linkReq := &models.CreateInviteLinkRequest{}
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, linkReq)
	if err != nil {
		t.Fatalf("Failed to create invite link: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, unverified.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(unverified)

	reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify membership
	isMember, _ := suite.groupRepo.IsUserMember(context.Background(), group.ID, unverified.ID)
	if !isMember {
		t.Error("Expected unverified user to be a member after joining via invite link")
	}
}

func TestGroupHandler_JoinViaLink_AlreadyMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpjoin_admin3", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpJoinRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Already In",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	linkReq := &models.CreateInviteLinkRequest{}
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, linkReq)
	if err != nil {
		t.Fatalf("Failed to create invite link: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	// Admin is already a member, tries to join via link
	claims := suite.claimsForUser(admin)

	reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)

	if rec.Code != http.StatusConflict {
		t.Errorf("Expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_JoinViaLink_GraduationTrigger(t *testing.T) {
	suite := setupGroupTestSuite(t)

	// Set a low threshold so graduation triggers
	ctx := context.Background()
	_, _ = suite.db.ExecContext(ctx, "INSERT INTO platform_config (config_key, config_value) VALUES ('group_founding_threshold', '3') ON DUPLICATE KEY UPDATE config_value = '3'")

	admin := suite.createTestUser("grpjoin_grad_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member1 := suite.createTestUser("grpjoin_grad_m1", models.TierVouched, false)
	member1.VouchVerified = true
	member2 := suite.createTestUser("grpjoin_grad_m2", models.TierVouched, false)
	member2.VouchVerified = true
	region := suite.createTestRegion("GrpJoinGradRegion", models.RegionTypeCity, nil)
	for _, id := range []string{admin.ID, member1.ID, member2.ID} {
		if _, err := suite.db.ExecContext(context.Background(), "UPDATE users SET postcard_verified = TRUE WHERE id = ?", id); err != nil {
			t.Fatalf("Failed to mark user postcard verified: %v", err)
		}
	}

	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member1.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member2.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Graduation Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add member1 directly (now 2 members: admin + member1)
	err = suite.groupRepo.AddMember(ctx, group.ID, member1.ID, false, true)
	if err != nil {
		t.Fatalf("Failed to add member1: %v", err)
	}

	linkReq := &models.CreateInviteLinkRequest{}
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, linkReq)
	if err != nil {
		t.Fatalf("Failed to create invite link: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member1.ID, member2.ID}, []string{region.ID}, []string{group.ID})

	// member2 joins via link (3rd member = threshold)
	claims := suite.claimsForUser(member2)

	reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	graduated, ok := result["graduated"].(bool)
	if !ok || !graduated {
		t.Errorf("Expected graduated=true, got %v", result["graduated"])
	}

	// Verify group is now active
	updatedGroup, _ := suite.groupRepo.GetByID(context.Background(), group.ID)
	if updatedGroup.Status != models.GroupStatusActive {
		t.Errorf("Expected group status 'active', got '%s'", updatedGroup.Status)
	}
}

func TestGroupHandler_JoinViaLink_MissingToken(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpjoin_missing_token", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpJoinMissingTokenRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	claims := suite.claimsForUser(user)

	// Send request with missing token in body
	reqBody, _ := json.Marshal(map[string]string{"token": ""})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for missing token, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_JoinViaLink_InvalidToken(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpjoin_invalid_token", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpJoinInvalidTokenRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	claims := suite.claimsForUser(user)

	// Send request with invalid token
	reqBody, _ := json.Marshal(map[string]string{"token": "invalid-token-that-does-not-exist"})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("Expected 404 for invalid token, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_OldPathRouteReturns404(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())

	user := suite.createTestUser("grp_old_path_user", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpOldPathRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Old Path Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	admin := suite.createTestUser("grp_old_path_admin", models.TierVouched, false)
	admin.VouchVerified = true
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	linkReq := &models.CreateInviteLinkRequest{}
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, linkReq)
	if err != nil {
		t.Fatalf("Failed to create invite link: %v", err)
	}

	defer suite.cleanup([]string{user.ID, admin.ID}, []string{region.ID}, []string{group.ID})

	// Test that the old path-based route /api/v1/groups/join/{token} returns 404
	// by calling the router's handleGroupByID directly with the old path format
	claims := suite.claimsForUser(user)
	oldPathReq := httptest.NewRequest("POST", "/api/v1/groups/join/"+link.Token, nil)
	oldPathReq = oldPathReq.WithContext(middleware.ContextWithUser(oldPathReq.Context(), claims))

	// Create a minimal router to test routing behavior
	router := &Router{groups: suite.handler}
	rec := httptest.NewRecorder()
	router.handleGroupByID(rec, oldPathReq)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("Expected 404 for old path route, got %d: %s", rec.Code, rec.Body.String())
	}

	// Also test that GET to old path returns 404
	oldPathGetReq := httptest.NewRequest("GET", "/api/v1/groups/join/"+link.Token, nil)
	oldPathGetReq = oldPathGetReq.WithContext(middleware.ContextWithUser(oldPathGetReq.Context(), claims))
	recGet := httptest.NewRecorder()
	router.handleGroupByID(recGet, oldPathGetReq)

	if recGet.Code != http.StatusNotFound {
		t.Fatalf("Expected 404 for GET to old path route, got %d: %s", recGet.Code, recGet.Body.String())
	}
}

// --- CreateInvitation Tests ---

func TestGroupHandler_CreateInvitation_AdminSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinv_admin", models.TierVouched, false)
	admin.VouchVerified = true
	target := suite.createTestUser("grpinv_target", models.TierVouched, false)
	target.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Invitation Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, target.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	targetID := target.ID
	invBody := models.CreateGroupInvitationRequest{UserID: &targetID}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var invitation models.GroupInvitation
	_ = json.NewDecoder(rec.Body).Decode(&invitation)
	if invitation.UserID != target.ID {
		t.Errorf("Expected user_id %s, got %s", target.ID, invitation.UserID)
	}
}

func TestGroupHandler_CreateInvitation_NonAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	creator := suite.createTestUser("grpinv_creator2", models.TierVouched, false)
	creator.VouchVerified = true
	outsider := suite.createTestUser("grpinv_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	target := suite.createTestUser("grpinv_target2", models.TierVouched, false)
	target.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "No Invite For Outsider",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, creator.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{creator.ID, outsider.ID, target.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(outsider)
	targetID2 := target.ID
	invBody := models.CreateGroupInvitationRequest{UserID: &targetID2}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateInvitation_AlreadyMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinv_admin3", models.TierVouched, false)
	admin.VouchVerified = true
	existingMember := suite.createTestUser("grpinv_existing", models.TierVouched, false)
	existingMember.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Already Member Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add existing member
	err = suite.groupRepo.AddMember(ctx, group.ID, existingMember.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, existingMember.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	existingMemberID := existingMember.ID
	invBody := models.CreateGroupInvitationRequest{UserID: &existingMemberID}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusConflict {
		t.Errorf("Expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateInvitation_ByUsernameSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinv_admin_username", models.TierVouched, false)
	admin.VouchVerified = true
	target := suite.createTestUser("grpinv_target_username", models.TierVouched, false)
	target.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion_Username", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Username Invitation Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, target.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	invBody := models.CreateGroupInvitationRequest{Username: &target.Username}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var invitation models.GroupInvitation
	_ = json.NewDecoder(rec.Body).Decode(&invitation)
	if invitation.UserID != target.ID {
		t.Errorf("Expected user_id %s, got %s", target.ID, invitation.UserID)
	}
}

func TestGroupHandler_CreateInvitation_UnknownUsername(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinv_admin_unknown", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion_Unknown", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Unknown Username Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	unknownUsername := "nonexistent_user_xyz"
	invBody := models.CreateGroupInvitationRequest{Username: &unknownUsername}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("Expected 404, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "user_not_found" {
		t.Errorf("Expected error 'user_not_found', got %v", errResp["error"])
	}
}

func TestGroupHandler_CreateInvitation_BothAndNeitherFields(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinv_admin_both", models.TierVouched, false)
	admin.VouchVerified = true
	target := suite.createTestUser("grpinv_target_both", models.TierVouched, false)
	target.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion_Both", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Both Fields Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, target.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)

	// Test with both fields
	targetID := target.ID
	targetUsername := target.Username
	invBody := models.CreateGroupInvitationRequest{UserID: &targetID, Username: &targetUsername}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for both fields, got %d: %s", rec.Code, rec.Body.String())
	}

	// Test with neither field
	invBody2 := models.CreateGroupInvitationRequest{}
	bodyBytes2, _ := json.Marshal(invBody2)

	req2 := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes2))
	req2.Header.Set("Content-Type", "application/json")
	q2 := req2.URL.Query()
	q2.Set("id", group.ID)
	req2.URL.RawQuery = q2.Encode()
	ctx2 := middleware.ContextWithUser(req2.Context(), claims)
	req2 = req2.WithContext(ctx2)

	rec2 := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec2, req2)

	if rec2.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for neither field, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestGroupHandler_CreateInvitation_BlockedUserByUsername(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpinv_admin_blocked", models.TierVouched, false)
	admin.VouchVerified = true
	blocked := suite.createTestUser("grpinv_blocked_user", models.TierVouched, false)
	blocked.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion_Blocked", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Blocked User Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Mark user as blocked
	_, _ = suite.db.ExecContext(ctx, "UPDATE users SET is_blocked = true WHERE id = ?", blocked.ID)

	defer suite.cleanup([]string{admin.ID, blocked.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	invBody := models.CreateGroupInvitationRequest{Username: &blocked.Username}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("Expected 404 for blocked user, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "user_not_found" {
		t.Errorf("Expected error 'user_not_found', got %v", errResp["error"])
	}
}

func TestGroupHandler_CreateInvitation_RateLimit(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())

	admin := suite.createTestUser("grpinv_admin_ratelimit", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpInvRegion_RateLimit", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Rate Limit Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	// Create 20 test users and send invitations (at the rate limit)
	for i := 0; i < 20; i++ {
		target := suite.createTestUser(fmt.Sprintf("grpinv_ratelimit_target_%d", i), models.TierVouched, false)
		target.VouchVerified = true
		defer func(uid string) {
			_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", uid)
		}(target.ID)

		claims := suite.claimsForUser(admin)
		invBody := models.CreateGroupInvitationRequest{Username: &target.Username}
		bodyBytes, _ := json.Marshal(invBody)

		req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		q := req.URL.Query()
		q.Set("id", group.ID)
		req.URL.RawQuery = q.Encode()
		ctx = middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(ctx)

		rec := httptest.NewRecorder()
		suite.handler.CreateInvitation(rec, req)

		if rec.Code != http.StatusCreated {
			t.Fatalf("Failed to create invitation %d: got %d: %s", i, rec.Code, rec.Body.String())
		}
	}

	// 21st request should be rate limited
	target21 := suite.createTestUser("grpinv_ratelimit_target_21", models.TierVouched, false)
	target21.VouchVerified = true
	defer func(uid string) {
		_, _ = suite.db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", uid)
	}(target21.ID)

	claims := suite.claimsForUser(admin)
	invBody := models.CreateGroupInvitationRequest{Username: &target21.Username}
	bodyBytes, _ := json.Marshal(invBody)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/invitations", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateInvitation(rec, req)

	if rec.Code != http.StatusTooManyRequests {
		t.Errorf("Expected 429 for 21st invitation, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- RespondToInvitation Tests ---

func TestGroupHandler_RespondToInvitation_Accept(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpresp_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grpresp_invitee", models.TierVouched, false)
	invitee.VouchVerified = true
	region := suite.createTestRegion("GrpRespRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Accept Invite Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(invitee)
	respondBody := models.RespondToGroupInvitationRequest{Accept: boolPtr(true)}
	bodyBytes, _ := json.Marshal(respondBody)

	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify membership
	isMember, _ := suite.groupRepo.IsUserMember(context.Background(), group.ID, invitee.ID)
	if !isMember {
		t.Error("Expected invitee to be a member of the group after accepting")
	}
}

func TestGroupHandler_RespondToInvitation_Decline(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpresp_admin2", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grpresp_invitee2", models.TierVouched, false)
	invitee.VouchVerified = true
	region := suite.createTestRegion("GrpRespRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Decline Invite Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(invitee)
	respondBody := models.RespondToGroupInvitationRequest{Accept: boolPtr(false)}
	bodyBytes, _ := json.Marshal(respondBody)

	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify NOT a member
	isMember, _ := suite.groupRepo.IsUserMember(context.Background(), group.ID, invitee.ID)
	if isMember {
		t.Error("Expected invitee to NOT be a member after declining")
	}
}

// --- ListMyInvitations Tests ---

func TestGroupHandler_ListMyInvitations_ReturnsPending(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grplistinv_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grplistinv_invitee", models.TierVouched, false)
	invitee.VouchVerified = true
	region := suite.createTestRegion("GrpListInvRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "List Invitations Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	_, err = suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(invitee)

	req := httptest.NewRequest("GET", "/groups/invitations", nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListMyInvitations(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.GroupInvitationWithDetails
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if len(result["invitations"]) != 1 {
		t.Errorf("Expected 1 invitation, got %d", len(result["invitations"]))
	}
	if result["invitations"][0].GroupName != "List Invitations Group" {
		t.Errorf("Expected group name 'List Invitations Group', got '%s'", result["invitations"][0].GroupName)
	}
}

// --- Trust Vouch Tests ---

func TestGroupHandler_VouchForMember_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpvouch_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpvouch_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpVouchRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Vouch Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add member to the group
	err = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	body := models.CreateTrustVouchRequest{UserID: member.ID}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/trust-vouches?id="+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.VouchForMember(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	vouchCount, ok := result["vouch_count"].(float64)
	if !ok || vouchCount != 1 {
		t.Errorf("Expected vouch_count 1, got %v", result["vouch_count"])
	}
}

func TestGroupHandler_VouchForMember_SelfVouch(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpvouch_selfadmin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpVouchRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Self Vouch Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	body := models.CreateTrustVouchRequest{UserID: admin.ID}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/trust-vouches?id="+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.VouchForMember(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_VouchForMember_NotTrustedOrAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpvouch_origadmin", models.TierVouched, false)
	admin.VouchVerified = true
	regularMember := suite.createTestUser("grpvouch_regular", models.TierVouched, false)
	regularMember.VouchVerified = true
	targetMember := suite.createTestUser("grpvouch_target", models.TierVouched, false)
	targetMember.VouchVerified = true
	region := suite.createTestRegion("GrpVouchRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, regularMember.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, targetMember.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "NotTrusted Vouch Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add both as regular (non-admin) members
	_ = suite.groupRepo.AddMember(ctx, group.ID, regularMember.ID, false, false)
	_ = suite.groupRepo.AddMember(ctx, group.ID, targetMember.ID, false, false)

	defer suite.cleanup([]string{admin.ID, regularMember.ID, targetMember.ID}, []string{region.ID}, []string{group.ID})

	// Regular (untrusted) member tries to vouch — should be 403
	claims := suite.claimsForUser(regularMember)
	body := models.CreateTrustVouchRequest{UserID: targetMember.ID}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/trust-vouches?id="+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.VouchForMember(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_VouchForMember_AlreadyVouched(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpvouch_dupladmin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpvouch_duplmember", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpVouchRegionDupl", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Duplicate Vouch Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add member to the group
	err = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// First vouch should succeed
	claims := suite.claimsForUser(admin)
	body := models.CreateTrustVouchRequest{UserID: member.ID}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups/"+group.ID+"/trust-vouches?id="+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.VouchForMember(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("First vouch failed: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Second vouch by same person should fail with 409
	bodyBytes2, _ := json.Marshal(body)
	req2 := httptest.NewRequest("POST", "/groups/"+group.ID+"/trust-vouches?id="+group.ID, bytes.NewReader(bodyBytes2))
	req2.Header.Set("Content-Type", "application/json")
	ctx2 := middleware.ContextWithUser(req2.Context(), claims)
	req2 = req2.WithContext(ctx2)

	rec2 := httptest.NewRecorder()
	suite.handler.VouchForMember(rec2, req2)

	if rec2.Code != http.StatusConflict {
		t.Errorf("Expected 409 Conflict, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// Check that the response contains the already_vouched error code
	var errResp map[string]interface{}
	_ = json.NewDecoder(rec2.Body).Decode(&errResp)
	if code, ok := errResp["error"].(string); !ok || code != "already_vouched" {
		t.Errorf("Expected error code 'already_vouched', got %v", errResp["error"])
	}
}

func TestGroupHandler_GetTrustVouchStatus_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpvouchst_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpvouchst_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpVouchStRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Vouch Status Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	_ = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)

	// Admin vouches for member
	err = suite.groupRepo.CreateTrustVouch(ctx, group.ID, admin.ID, member.ID)
	if err != nil {
		t.Fatalf("Failed to create trust vouch: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// Admin queries vouch status for member
	claims := suite.claimsForUser(admin)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/trust-vouches/"+member.ID+"?id="+group.ID+"&user_id="+member.ID, nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetTrustVouchStatus(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)

	vouchCount, ok := result["vouch_count"].(float64)
	if !ok || vouchCount != 1 {
		t.Errorf("Expected vouch_count 1, got %v", result["vouch_count"])
	}

	trustLevel, ok := result["trust_level"].(string)
	if !ok {
		t.Errorf("Expected trust_level string, got %v", result["trust_level"])
	}
	// With default threshold of 2 and only 1 vouch, trust_level should still be "member"
	if trustLevel != "member" {
		t.Errorf("Expected trust_level 'member', got '%s'", trustLevel)
	}

	threshold, ok := result["threshold"].(float64)
	if !ok || threshold < 1 {
		t.Errorf("Expected threshold >= 1, got %v", result["threshold"])
	}
}

func TestGroupHandler_GetTrustVouchStatus_NonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpvouchst_admin2", models.TierVouched, false)
	admin.VouchVerified = true
	nonMember := suite.createTestUser("grpvouchst_nonmem", models.TierVouched, false)
	nonMember.VouchVerified = true
	region := suite.createTestRegion("GrpVouchStRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Vouch Status NonMember Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, nonMember.ID}, []string{region.ID}, []string{group.ID})

	// Non-member tries to get vouch status — should be 403
	claims := suite.claimsForUser(nonMember)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/trust-vouches/"+admin.ID+"?id="+group.ID+"&user_id="+admin.ID, nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetTrustVouchStatus(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

// --- Signal Group Tests ---

// createActiveGroupForSignalTests creates a group, makes it active, and adds the user as admin.
func (s *GroupTestSuite) createActiveGroupForSignalTests(user *models.User, region *models.GeographicRegion) string {
	ctx := context.Background()

	req := &models.CreateGroupRequest{
		Name:       "SG Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := s.groupRepo.Create(ctx, req, user.ID)
	if err != nil {
		s.t.Fatalf("Failed to create group: %v", err)
	}

	// Force-graduate the group to active status
	_, err = s.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', graduated_at = NOW() WHERE id = ?", group.ID)
	if err != nil {
		s.t.Fatalf("Failed to activate group: %v", err)
	}

	return group.ID
}

func TestGroupHandler_CreateSignalGroup_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_create_ok", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "Test Signal Chat",
		AccessTier: "open",
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if result["id"] == nil || result["id"] == "" {
		t.Error("Expected signal group ID in response")
	}
	if result["group_name"] != "Test Signal Chat" {
		t.Errorf("Expected group_name 'Test Signal Chat', got '%v'", result["group_name"])
	}
	if result["access_tier"] != "open" {
		t.Errorf("Expected access_tier 'open', got '%v'", result["access_tier"])
	}
}

func TestGroupHandler_CreateSignalGroup_ProvisionalGroup(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_provisional", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	// Create a group but do NOT graduate it (stays provisional)
	req := &models.CreateGroupRequest{
		Name:       "Provisional SG Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, req, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "Should Fail",
		AccessTier: "member",
	}
	bodyBytes, _ := json.Marshal(body)

	httpReq := httptest.NewRequest("POST", "/api/v1/groups/"+group.ID+"/signal-groups", bytes.NewReader(bodyBytes))
	httpReq.Header.Set("Content-Type", "application/json")
	q := httpReq.URL.Query()
	q.Set("id", group.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, httpReq)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for provisional group, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateSignalGroup_NonAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_admin", models.TierVouched, false)
	admin.VouchVerified = true
	nonAdmin := suite.createTestUser("grpsg_nonadmin", models.TierVouched, false)
	nonAdmin.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, nonAdmin.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)

	// Add non-admin as regular member
	_ = suite.groupRepo.AddMember(ctx, groupID, nonAdmin.ID, false, false)
	defer suite.cleanup([]string{admin.ID, nonAdmin.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(nonAdmin)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "Should Fail",
		AccessTier: "member",
	}
	bodyBytes, _ := json.Marshal(body)

	httpReq := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	httpReq.Header.Set("Content-Type", "application/json")
	q := httpReq.URL.Query()
	q.Set("id", groupID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, httpReq)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403 for non-admin, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateSignalGroup_LimitReached(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_limit", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion4", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	// Create 5 signal groups to reach the limit
	for i := 0; i < 5; i++ {
		sg := &models.SignalGroup{
			OwnerGroupID: &groupID,
			GroupName:    "SG " + strconv.Itoa(i),
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &user.ID,
		}
		if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("Failed to create signal group %d: %v", i, err)
		}
	}

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "One Too Many",
		AccessTier: "member",
	}
	bodyBytes, _ := json.Marshal(body)

	httpReq := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	httpReq.Header.Set("Content-Type", "application/json")
	q := httpReq.URL.Query()
	q.Set("id", groupID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, httpReq)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for limit reached, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateSignalGroup_OpenTierStoresInviteLink(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_open_link", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGOpenLinkRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	inviteLink := "https://signal.group/#invitelink123"
	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "Open Chat",
		AccessTier: "open",
		InviteLink: &inviteLink,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	sgID, _ := result["id"].(string)
	if sgID == "" {
		t.Fatal("Expected signal group ID in response")
	}

	// Verify the link was persisted by reading back from the DB.
	fetched, err := suite.signalGroupRepo.GetByID(ctx, sgID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if fetched.PlaintextInviteLink == nil || *fetched.PlaintextInviteLink != inviteLink {
		t.Errorf("Expected plaintext_invite_link=%q stored in DB, got %v", inviteLink, fetched.PlaintextInviteLink)
	}
}

func TestGroupHandler_CreateSignalGroup_NonOpenWithInviteLinkRejected(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_nonopen_link", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGNonOpenRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	inviteLink := "https://signal.group/#invitelink456"
	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "Member Chat",
		AccessTier: "member",
		InviteLink: &inviteLink,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for non-open tier with invite_link, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "validation_error" {
		t.Errorf("Expected error=validation_error, got %v", errResp["error"])
	}
}

func TestGroupHandler_CreateSignalGroup_RestrictedTierWithValidBundle(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_rest_valid", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRestrictedValidRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	payload := "encrypted_payload_data"
	iv := "encryption_iv_data"
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user.ID, WrappedDEK: generateTestWrappedDEK()},
	}

	userPublicKey := generateTestRSA2048PublicKey(t)
	if err := database.NewEncryptionKeyRepository(suite.db).Create(ctx, &models.UserEncryptionKey{
		UserID: user.ID, PublicKey: userPublicKey, WrappedPrivateKey: "wrapped", KeySalt: "salt", KeyIV: "iv",
	}); err != nil {
		t.Fatalf("store encryption key: %v", err)
	}

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:        "Trusted Chat",
		AccessTier:       "trusted",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys:      wrappedKeys,
		RecipientPublicKeys: map[string]string{user.ID: userPublicKey},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201 for valid restricted-tier bundle, got %d: %s", rec.Code, rec.Body.String())
	}

	var respBody map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&respBody)
	if respBody["id"] == nil || respBody["id"] == "" {
		t.Error("Expected signal group id in response")
	}
	if respBody["access_tier"] != "trusted" {
		t.Errorf("Expected access_tier=trusted, got %v", respBody["access_tier"])
	}

	sgID, _ := respBody["id"].(string)
	secretRepo := database.NewEncryptedSecretRepository(suite.db)
	secret, err := secretRepo.GetBySignalGroupID(ctx, sgID)
	if err != nil {
		t.Fatalf("GetBySignalGroupID failed: %v", err)
	}
	if secret.EncryptedPayload != payload {
		t.Errorf("Expected encrypted_payload %q, got %q", payload, secret.EncryptedPayload)
	}
	if secret.EncryptionIV != iv {
		t.Errorf("Expected encryption_iv %q, got %q", iv, secret.EncryptionIV)
	}
	wrappedDEK, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user.ID)
	if err != nil {
		t.Fatalf("GetWrappedDEK failed: %v", err)
	}
	if wrappedDEK != wrappedKeys[0].WrappedDEK {
		t.Errorf("Expected wrapped_dek %q, got %q", wrappedKeys[0].WrappedDEK, wrappedDEK)
	}
}

func TestGroupHandler_CreateSignalGroup_RestrictedTierWrongLengthWrappedKey(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_rest_badlen", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRestrictedBadLenRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	payload := "encrypted_payload_data"
	iv := "encryption_iv_data"
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user.ID, WrappedDEK: "wrapped_dek_value"},
	}

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:        "Trusted Chat",
		AccessTier:       "trusted",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys:      wrappedKeys,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_wrapped_key") {
		t.Fatalf("Expected 400 invalid_wrapped_key, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateSignalGroup_RestrictedTierMissingBundle(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_rest_nobundle", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRestrictedNoBundleRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:  "Member Chat",
		AccessTier: "member",
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for restricted tier without bundle, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "validation_error" {
		t.Errorf("Expected error=validation_error, got %v", errResp["error"])
	}
}

func TestGroupHandler_CreateSignalGroup_RestrictedTierPartialBundle(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_rest_partial", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGRestrictedPartialRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	// Only payload and IV, missing wrapped_keys
	payload := "encrypted_payload_data"
	iv := "encryption_iv_data"

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:        "Trusted Chat",
		AccessTier:       "trusted",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for partial bundle, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "validation_error" {
		t.Errorf("Expected error=validation_error, got %v", errResp["error"])
	}
}

func TestGroupHandler_CreateSignalGroup_OpenTierWithBundleRejected(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_open_bundle", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGOpenBundleRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	payload := "encrypted_payload_data"
	iv := "encryption_iv_data"
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user.ID, WrappedDEK: generateTestWrappedDEK()},
	}

	claims := suite.claimsForUser(user)
	body := models.CreateGroupSignalGroupRequest{
		GroupName:        "Open Chat",
		AccessTier:       "open",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys:      wrappedKeys,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for open tier with bundle, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "validation_error" {
		t.Errorf("Expected error=validation_error, got %v", errResp["error"])
	}
}

func TestGroupHandler_ListSignalGroups_FilteredByAccessTier(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_list_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpsg_list_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion5", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)

	// Add member to group
	_ = suite.groupRepo.AddMember(ctx, groupID, member.ID, false, false)
	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{groupID})

	// Create signal groups at different tiers
	tiers := []models.AccessTier{models.AccessTierOpen, models.AccessTierMember, models.AccessTierAdminOnly}
	for i, tier := range tiers {
		sg := &models.SignalGroup{
			OwnerGroupID: &groupID,
			GroupName:    "SG Tier " + strconv.Itoa(i),
			AccessTier:   tier,
			CreatedBy:    &admin.ID,
		}
		if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("Failed to create signal group: %v", err)
		}
	}

	// Member should see open + member tiers (2 of 3), but NOT admin_only
	claims := suite.claimsForUser(member)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups", nil)
	q := httpReq.URL.Query()
	q.Set("id", groupID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListSignalGroups(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	signalGroups, ok := result["signal_groups"].([]interface{})
	if !ok {
		t.Fatal("Expected signal_groups array in response")
	}
	if len(signalGroups) != 2 {
		t.Errorf("Expected member to see 2 signal groups (open + member), got %d", len(signalGroups))
	}
}

func TestGroupHandler_ListSignalGroups_AdminSeesAll(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_list_alladmin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion6", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{groupID})

	// Create signal groups at every tier
	tiers := []models.AccessTier{models.AccessTierOpen, models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly}
	for i, tier := range tiers {
		sg := &models.SignalGroup{
			OwnerGroupID: &groupID,
			GroupName:    "SG All " + strconv.Itoa(i),
			AccessTier:   tier,
			CreatedBy:    &admin.ID,
		}
		if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("Failed to create signal group: %v", err)
		}
	}

	claims := suite.claimsForUser(admin)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups", nil)
	q := httpReq.URL.Query()
	q.Set("id", groupID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListSignalGroups(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	signalGroups, ok := result["signal_groups"].([]interface{})
	if !ok {
		t.Fatal("Expected signal_groups array in response")
	}
	if len(signalGroups) != 4 {
		t.Errorf("Expected admin to see all 4 signal groups, got %d", len(signalGroups))
	}
}

func TestGroupHandler_ListSignalGroups_NonMemberSeesOnlyOpen(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_list_nmmadmin", models.TierVouched, false)
	admin.VouchVerified = true
	outsider := suite.createTestUser("grpsg_list_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpSGRegion7", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)

	// Listed (discoverable) group: open-tier content is intentionally visible to
	// non-members. Unlisted groups are fully hidden from non-members — that case
	// is covered by TestGroupHandler_ListSignalGroups_UnlistedHiddenFromNonMember.
	listedGroup, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "SG NM Listed Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	// Provisional groups are forced unlisted at creation; visibility is applied on
	// graduation. Set both here to simulate a graduated, listed group.
	if _, err := suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed', graduated_at = NOW() WHERE id = ?", listedGroup.ID); err != nil {
		t.Fatalf("Failed to activate group: %v", err)
	}
	groupID := listedGroup.ID
	defer suite.cleanup([]string{admin.ID, outsider.ID}, []string{region.ID}, []string{groupID})

	// Create signal groups at different tiers
	tiers := []models.AccessTier{models.AccessTierOpen, models.AccessTierMember, models.AccessTierAdminOnly}
	for i, tier := range tiers {
		sg := &models.SignalGroup{
			OwnerGroupID: &groupID,
			GroupName:    "SG NM " + strconv.Itoa(i),
			AccessTier:   tier,
			CreatedBy:    &admin.ID,
		}
		if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("Failed to create signal group: %v", err)
		}
	}

	// Outsider (not a member of the group) should only see open tier
	claims := suite.claimsForUser(outsider)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups", nil)
	q := httpReq.URL.Query()
	q.Set("id", groupID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListSignalGroups(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)
	signalGroups, ok := result["signal_groups"].([]interface{})
	if !ok {
		t.Fatal("Expected signal_groups array in response")
	}
	if len(signalGroups) != 1 {
		t.Errorf("Expected non-member to see only 1 signal group (open), got %d", len(signalGroups))
	}
}

// --- Browse Tests ---

func TestGroupHandler_Browse_ReturnsListedGroupsWithDisclaimer(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpbrowse_listed", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpBrowseRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Listed Browse Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Force active + listed
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group.ID)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(user)

	req := httptest.NewRequest("GET", "/api/v1/groups/browse?region_id="+region.ID, nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Browse(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)

	// Check disclaimer is present
	disclaimer, ok := result["disclaimer"].([]interface{})
	if !ok || len(disclaimer) != 2 {
		t.Errorf("Expected disclaimer array with 2 entries, got %v", result["disclaimer"])
	}

	// Check groups are present
	groups, ok := result["groups"].([]interface{})
	if !ok {
		t.Fatal("Expected groups array in response")
	}

	found := false
	for _, g := range groups {
		gMap := g.(map[string]interface{})
		if gMap["name"] == "Listed Browse Group" {
			found = true
			break
		}
	}
	if !found {
		t.Error("Expected 'Listed Browse Group' in browse results")
	}
}

func TestGroupHandler_Browse_WithRegionID(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpbrowse_region", models.TierVouched, false)
	user.VouchVerified = true
	region1 := suite.createTestRegion("GrpBrowseRegionA", models.RegionTypeCity, nil)
	region2 := suite.createTestRegion("GrpBrowseRegionB", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region1.ID, false)

	// Create group in region1
	createReq1 := &models.CreateGroupRequest{
		Name:       "Region1 Group",
		Visibility: "listed",
		RegionIDs:  []string{region1.ID},
	}
	group1, err := suite.groupRepo.Create(ctx, createReq1, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group1.ID)

	// Create group in region2
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region2.ID, false)
	createReq2 := &models.CreateGroupRequest{
		Name:       "Region2 Group",
		Visibility: "listed",
		RegionIDs:  []string{region2.ID},
	}
	group2, err := suite.groupRepo.Create(ctx, createReq2, user.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group2.ID)

	defer suite.cleanup([]string{user.ID}, []string{region1.ID, region2.ID}, []string{group1.ID, group2.ID})

	// Browse with region1 filter
	claims := suite.claimsForUser(user)

	req := httptest.NewRequest("GET", "/api/v1/groups/browse?region_id="+region1.ID, nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Browse(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)

	groups, ok := result["groups"].([]interface{})
	if !ok {
		t.Fatal("Expected groups array in response")
	}

	// Region1 group should appear; Region2 group should not (unless it's discoverable)
	foundRegion1 := false
	foundRegion2 := false
	for _, g := range groups {
		gMap := g.(map[string]interface{})
		if gMap["name"] == "Region1 Group" {
			foundRegion1 = true
		}
		if gMap["name"] == "Region2 Group" {
			foundRegion2 = true
		}
	}
	if !foundRegion1 {
		t.Error("Expected 'Region1 Group' in browse results for region1")
	}
	if foundRegion2 {
		t.Error("Expected 'Region2 Group' NOT in browse results for region1")
	}
}

func TestGroupHandler_Browse_UnverifiedUserSeesOnlyDiscoverable(t *testing.T) {
	suite := setupGroupTestSuite(t)

	// Admin creates groups
	admin := suite.createTestUser("grpbrowse_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpBrowseRegionU", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	// Create a listed active group (non-discoverable)
	createReq := &models.CreateGroupRequest{
		Name:       "Normal Listed Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}
	normalGroup, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", normalGroup.ID)

	// Create a discoverable group with an open signal group
	createReq2 := &models.CreateGroupRequest{
		Name:       "Discoverable Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}
	discoverableGroup, err := suite.groupRepo.Create(ctx, createReq2, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed', discoverable_by_unverified = TRUE WHERE id = ?", discoverableGroup.ID)

	// Add an open-tier signal group
	sg := &models.SignalGroup{
		OwnerGroupID: &discoverableGroup.ID,
		GroupName:     "Open Chat",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &admin.ID,
	}
	if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Failed to create signal group: %v", err)
	}

	// Unverified user browsing without region_id
	unverified := suite.createTestUser("grpbrowse_unv", models.TierUnverified, false)
	defer suite.cleanup([]string{admin.ID, unverified.ID}, []string{region.ID}, []string{normalGroup.ID, discoverableGroup.ID})

	claims := suite.claimsForUser(unverified)

	req := httptest.NewRequest("GET", "/api/v1/groups/browse", nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Browse(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)

	groups, ok := result["groups"].([]interface{})
	if !ok {
		t.Fatal("Expected groups array in response")
	}

	// Only discoverable group should appear
	foundNormal := false
	foundDiscoverable := false
	for _, g := range groups {
		gMap := g.(map[string]interface{})
		if gMap["name"] == "Normal Listed Group" {
			foundNormal = true
		}
		if gMap["name"] == "Discoverable Group" {
			foundDiscoverable = true
		}
	}
	if foundNormal {
		t.Error("Expected non-discoverable group NOT in BrowseAll results")
	}
	if !foundDiscoverable {
		t.Error("Expected discoverable group in BrowseAll results")
	}
}

func TestGroupHandler_Browse_VerifiedUserWithoutRegionID(t *testing.T) {
	suite := setupGroupTestSuite(t)

	// Create verified admin
	admin := suite.createTestUser("grpbrowse_verified_admin", models.TierPostcard, false)
	admin.PostcardVerified = true
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpBrowseRegionV", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	// Create a listed active group in verified region
	createReq := &models.CreateGroupRequest{
		Name:       "Listed in Verified Region",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}
	verifiedGroup, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", verifiedGroup.ID)

	// Create a discoverable group
	createReq2 := &models.CreateGroupRequest{
		Name:       "Discoverable Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}
	discoverableGroup, err := suite.groupRepo.Create(ctx, createReq2, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_, _ = suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed', discoverable_by_unverified = TRUE WHERE id = ?", discoverableGroup.ID)

	// Add an open-tier signal group
	sg := &models.SignalGroup{
		OwnerGroupID: &discoverableGroup.ID,
		GroupName:     "Open Chat",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &admin.ID,
	}
	if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Failed to create signal group: %v", err)
	}

	// Verified user in the region
	verifiedUser := suite.createTestUser("grpbrowse_verified", models.TierPostcard, false)
	verifiedUser.PostcardVerified = true
	_ = suite.regionRepo.AddUserToRegion(ctx, verifiedUser.ID, region.ID, false)

	defer suite.cleanup([]string{admin.ID, verifiedUser.ID}, []string{region.ID}, []string{verifiedGroup.ID, discoverableGroup.ID})

	claims := suite.claimsForUser(verifiedUser)
	claims.PostcardVerified = true

	req := httptest.NewRequest("GET", "/api/v1/groups/browse", nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Browse(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&result)

	groups, ok := result["groups"].([]interface{})
	if !ok {
		t.Fatal("Expected groups array in response")
	}

	// Listed group should appear (verified user is in the region)
	foundListed := false
	foundDiscoverable := false
	for _, g := range groups {
		gMap := g.(map[string]interface{})
		if gMap["name"] == "Listed in Verified Region" {
			foundListed = true
		}
		if gMap["name"] == "Discoverable Group" {
			foundDiscoverable = true
		}
	}
	if !foundListed {
		t.Error("Expected listed group in verified region for verified user in that region")
	}
	if !foundDiscoverable {
		t.Error("Expected discoverable group in BrowseAll results for verified user")
	}
}

// --- RespondToInvitation: unverified user can accept ---

func TestGroupHandler_RespondToInvitation_UnverifiedUserCanAccept(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpresp_admin_uv", models.TierVouched, false)
	admin.VouchVerified = true
	unverifiedInvitee := suite.createTestUser("grpresp_uvinvitee", models.TierUnverified, false)
	region := suite.createTestRegion("GrpRespRegionUV", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Invite Unverified Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, unverifiedInvitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, unverifiedInvitee.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(unverifiedInvitee)
	respondBody := models.RespondToGroupInvitationRequest{Accept: boolPtr(true)}
	bodyBytes, _ := json.Marshal(respondBody)

	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify membership
	isMember, _ := suite.groupRepo.IsUserMember(context.Background(), group.ID, unverifiedInvitee.ID)
	if !isMember {
		t.Error("Expected unverified invitee to be a member after accepting invitation")
	}
}

// =============================================================================
// Resource Tests
// =============================================================================

func TestGroupHandler_CreateResource_AdminSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_cr_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpResCreateRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Handler Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	body := models.CreateResourceRequest{
		Title:       "Test Resource",
		URL:         "https://resource.example.com",
		Description: "A helpful link",
		AccessTier:  "member",
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/resources?id="+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateResource(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var created models.GroupResource
	_ = json.NewDecoder(rec.Body).Decode(&created)
	if created.ID == "" {
		t.Error("Expected resource ID in response")
	}
	if created.Title != "Test Resource" {
		t.Errorf("Expected title 'Test Resource', got %q", created.Title)
	}
}

func TestGroupHandler_CreateResource_MemberCanCreate(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_cr_na_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpres_cr_na_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpResNonAdminRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource NonAdmin Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	// Add member as non-admin
	_ = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(member)
	body := models.CreateResourceRequest{
		Title:      "Member Resource",
		URL:        "https://member-created.example.com",
		AccessTier: "member",
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/resources?id="+group.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.CreateResource(rec, req)

	if rec.Code != http.StatusCreated {
		t.Errorf("Expected 201 for member creating resource, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_CreateResource_RejectsNonHTTPURL(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_xss_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpResXSSRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource XSS Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	badURLs := []string{
		"javascript:alert(document.cookie)",
		"data:text/html,<script>alert(1)</script>",
		"  javascript:alert(1)", // leading whitespace must not bypass
		"vbscript:msgbox(1)",
		"notaurl",
		"/relative/path",
	}
	for _, badURL := range badURLs {
		body := models.CreateResourceRequest{
			Title:      "Bad Resource",
			URL:        badURL,
			AccessTier: "member",
		}
		bodyBytes, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/resources?id="+group.ID, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

		rec := httptest.NewRecorder()
		suite.handler.CreateResource(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("URL %q: expected 400, got %d: %s", badURL, rec.Code, rec.Body.String())
		}
	}

	// A valid https URL still succeeds.
	okBody, _ := json.Marshal(models.CreateResourceRequest{
		Title: "Good Resource", URL: "https://example.com/help", AccessTier: "member",
	})
	req := httptest.NewRequest("POST", "/resources?id="+group.ID, bytes.NewReader(okBody))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
	rec := httptest.NewRecorder()
	suite.handler.CreateResource(rec, req)
	if rec.Code != http.StatusCreated {
		t.Errorf("valid https URL: expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_ListSignalGroups_UnlistedHiddenFromNonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpls_unl_admin", models.TierVouched, false)
	admin.VouchVerified = true
	outsider := suite.createTestUser("grpls_unl_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpLsUnlistedRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	// Outsider is a verified resident of the region but NOT a member of the group.
	_ = suite.regionRepo.AddUserToRegion(ctx, outsider.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Unlisted Signal Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, outsider.ID}, []string{region.ID}, []string{group.ID})

	// Non-member (even a region resident) must not learn the unlisted group exists.
	req := httptest.NewRequest("GET", "/signal-groups?id="+group.ID, nil)
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(outsider)))
	rec := httptest.NewRecorder()
	suite.handler.ListSignalGroups(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for non-member listing unlisted group, got %d: %s", rec.Code, rec.Body.String())
	}

	// The admin (a member) can list normally.
	req2 := httptest.NewRequest("GET", "/signal-groups?id="+group.ID, nil)
	req2 = req2.WithContext(middleware.ContextWithUser(req2.Context(), suite.claimsForUser(admin)))
	rec2 := httptest.NewRecorder()
	suite.handler.ListSignalGroups(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Errorf("expected 200 for member listing unlisted group, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

// TestGroupHandler_JoinViaLink_RateLimited verifies the per-user join_via_link
// limit fires once a rate limiter is wired (regression for the limiter never
// being attached in main.go). The rate-limit check runs before token validation,
// so bogus tokens still consume the budget.
func TestGroupHandler_JoinViaLink_RateLimited(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())

	user := suite.createTestUser("grp_join_rl", models.TierVouched, false)
	user.VouchVerified = true
	defer suite.cleanup([]string{user.ID}, nil, nil)

	claims := suite.claimsForUser(user)

	call := func() int {
		reqBody, _ := json.Marshal(map[string]string{"token": "bogus-token"})
		req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
		rec := httptest.NewRecorder()
		suite.handler.JoinViaLink(rec, req)
		return rec.Code
	}

	// First joinViaLinkLimit calls consume the budget (each 404 for bogus token,
	// but the limiter increments before validation).
	for i := 0; i < joinViaLinkLimit; i++ {
		if code := call(); code == http.StatusTooManyRequests {
			t.Fatalf("hit rate limit early at attempt %d", i+1)
		}
	}

	// The next call must be rejected with 429.
	if code := call(); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after exhausting join_via_link limit, got %d", code)
	}
}

// TestGroupHandler_BlockedUserCannotRejoin verifies the per-group user ban
// (issue #7): an admin blocks a member, which removes them, and the blocked user
// can no longer join via an invite link.
func TestGroupHandler_BlockedUserCannotRejoin(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())
	ctx := context.Background()

	admin := suite.createTestUser("grp_ban_admin", models.TierVouched, false)
	admin.VouchVerified = true
	target := suite.createTestUser("grp_ban_target", models.TierVouched, false)
	target.VouchVerified = true
	region := suite.createTestRegion("GrpBanRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Ban Test Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, target.ID}, []string{region.ID}, []string{group.ID})

	// target joins as a member.
	if err := suite.groupRepo.AddMember(ctx, group.ID, target.ID, false, false); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	// Admin bans target via the handler.
	banBody, _ := json.Marshal(map[string]string{"user_id": target.ID, "reason": "abuse"})
	banReq := httptest.NewRequest("POST", "/api/v1/groups/"+group.ID+"/blocked-users?id="+group.ID, bytes.NewReader(banBody))
	banReq = banReq.WithContext(middleware.ContextWithUser(banReq.Context(), suite.claimsForUser(admin)))
	banRec := httptest.NewRecorder()
	suite.handler.BlockMember(banRec, banReq)
	if banRec.Code != http.StatusOK {
		t.Fatalf("BlockMember expected 200, got %d: %s", banRec.Code, banRec.Body.String())
	}

	// target should no longer be a member.
	if isMember, _ := suite.groupRepo.IsUserMember(ctx, group.ID, target.ID); isMember {
		t.Error("blocked user should have been removed from the group")
	}

	// target tries to rejoin via an invite link → 403 blocked.
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("CreateInviteLink failed: %v", err)
	}
	reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
	joinReq := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	joinReq.Header.Set("Content-Type", "application/json")
	joinReq = joinReq.WithContext(middleware.ContextWithUser(joinReq.Context(), suite.claimsForUser(target)))
	joinRec := httptest.NewRecorder()
	suite.handler.JoinViaLink(joinRec, joinReq)
	if joinRec.Code != http.StatusForbidden {
		t.Fatalf("blocked user join expected 403, got %d: %s", joinRec.Code, joinRec.Body.String())
	}
}

// TestGroupHandler_GroupBanSurvivesDeletionAndReregistration verifies that a
// group ban outlives account deletion and re-attaches when the same email
// (after normalization) registers again, so the new account still cannot rejoin
// via invite link or invitation.
func TestGroupHandler_GroupBanSurvivesDeletionAndReregistration(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())
	ctx := context.Background()

	authHandler := NewAuthHandler(suite.userRepo, testJWTAuth())
	authHandler.SetBlockedEmailKeySource("01234567890123456789012345678901", "test_secret_key_at_least_32_characters_long")
	_, _ = suite.db.ExecContext(ctx, "DELETE FROM users WHERE username LIKE 'grprereg%'")

	register := func(username, email string) int {
		body, _ := json.Marshal(map[string]string{"username": username, "email": email, "password": "securepassword123"})
		req := httptest.NewRequest("POST", "/api/v1/auth/register", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		authHandler.Register(rec, req)
		return rec.Code
	}
	userIDByName := func(username string) string {
		var id string
		_ = suite.db.QueryRowContext(ctx, "SELECT id FROM users WHERE username = ?", username).Scan(&id)
		return id
	}

	admin := suite.createTestUser("grprereg_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpReregRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Rereg Ban Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	if code := register("grprereg_target", "grprereg_target@rereg.example.com"); code != http.StatusCreated {
		t.Fatalf("register target: expected 201, got %d", code)
	}
	targetID := userIDByName("grprereg_target")
	defer suite.cleanup([]string{admin.ID, targetID}, []string{region.ID}, []string{group.ID})
	defer func() {
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM group_blocked_users WHERE group_id = ?", group.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM users WHERE username LIKE 'grprereg%'")
	}()

	if err := suite.groupRepo.BlockUser(ctx, group.ID, targetID, &admin.ID, nil); err != nil {
		t.Fatalf("BlockUser failed: %v", err)
	}

	// Delete the account through the repository with the handler's fingerprint.
	if err := suite.userRepo.Delete(ctx, targetID, authHandler.blockedEmailFingerprint("grprereg_target@rereg.example.com")); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	// Re-register with a spelling that only matches after normalization.
	if code := register("grprereg_again", "GrpRereg_Target@REREG.example.com"); code != http.StatusCreated {
		t.Fatalf("re-register: expected 201, got %d", code)
	}
	newID := userIDByName("grprereg_again")
	if newID == "" || newID == targetID {
		t.Fatalf("expected a new account, got id %q", newID)
	}

	var fp sql.NullString
	var orphanedAt sql.NullTime
	if err := suite.db.QueryRowContext(ctx,
		"SELECT email_fingerprint, orphaned_at FROM group_blocked_users WHERE group_id = ? AND user_id = ?", group.ID, newID).
		Scan(&fp, &orphanedAt); err != nil {
		t.Fatalf("ban should have re-attached to the new account: %v", err)
	}
	if fp.Valid || orphanedAt.Valid {
		t.Errorf("re-attached ban should clear fingerprint and orphaned_at, got fp=%v orphaned_at=%v", fp, orphanedAt)
	}
	newUser, err := suite.userRepo.GetByID(ctx, newID)
	if err != nil {
		t.Fatal(err)
	}

	// Invite link join → 403.
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("CreateInviteLink failed: %v", err)
	}
	joinBody, _ := json.Marshal(map[string]string{"token": link.Token})
	joinReq := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(joinBody))
	joinReq.Header.Set("Content-Type", "application/json")
	joinReq = joinReq.WithContext(middleware.ContextWithUser(joinReq.Context(), suite.claimsForUser(newUser)))
	joinRec := httptest.NewRecorder()
	suite.handler.JoinViaLink(joinRec, joinReq)
	if joinRec.Code != http.StatusForbidden {
		t.Errorf("invite link join expected 403, got %d: %s", joinRec.Code, joinRec.Body.String())
	}

	// Invitation accept → 403.
	inv, err := suite.groupRepo.CreateInvitation(ctx, group.ID, newID, admin.ID)
	if err != nil {
		t.Fatalf("CreateInvitation failed: %v", err)
	}
	acceptBody, _ := json.Marshal(models.RespondToGroupInvitationRequest{Accept: boolPtr(true)})
	acceptReq := httptest.NewRequest("POST", "/groups/invitations/"+inv.ID+"/respond", bytes.NewReader(acceptBody))
	acceptReq.Header.Set("Content-Type", "application/json")
	q := acceptReq.URL.Query()
	q.Set("id", inv.ID)
	acceptReq.URL.RawQuery = q.Encode()
	acceptReq = acceptReq.WithContext(middleware.ContextWithUser(acceptReq.Context(), suite.claimsForUser(newUser)))
	acceptRec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(acceptRec, acceptReq)
	if acceptRec.Code != http.StatusForbidden {
		t.Errorf("invitation accept expected 403, got %d: %s", acceptRec.Code, acceptRec.Body.String())
	}

	// A different email gets no ban.
	if code := register("grprereg_other", "grprereg_other@rereg.example.com"); code != http.StatusCreated {
		t.Fatalf("register other: expected 201, got %d", code)
	}
	otherID := userIDByName("grprereg_other")
	if blocked, _ := suite.groupRepo.IsUserBlockedFromGroup(ctx, group.ID, otherID); blocked {
		t.Error("a different email must not inherit the ban")
	}
}

// TestGroupHandler_BlockAdminSuperuserOnly verifies that only superusers can
// block group admins; regular admins get a 403 when attempting to block a peer admin.
func TestGroupHandler_BlockAdminSuperuserOnly(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())
	ctx := context.Background()

	admin1 := suite.createTestUser("block_admin_a", models.TierVouched, false)
	admin1.VouchVerified = true
	admin2 := suite.createTestUser("block_admin_b", models.TierVouched, false)
	admin2.VouchVerified = true
	superuser := suite.createTestUser("block_admin_su", models.TierVouched, true)
	superuser.VouchVerified = true
	regularMember := suite.createTestUser("block_admin_regular", models.TierVouched, false)
	regularMember.VouchVerified = true
	region := suite.createTestRegion("BlockAdminRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin1.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block Admin Test", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin1.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin1.ID, admin2.ID, superuser.ID, regularMember.ID}, []string{region.ID}, []string{group.ID})

	// Add admin2, superuser, and regularMember as members.
	if err := suite.groupRepo.AddMember(ctx, group.ID, admin2.ID, true, false); err != nil {
		t.Fatalf("AddMember admin2 failed: %v", err)
	}
	if err := suite.groupRepo.AddMember(ctx, group.ID, superuser.ID, true, false); err != nil {
		t.Fatalf("AddMember superuser failed: %v", err)
	}
	if err := suite.groupRepo.AddMember(ctx, group.ID, regularMember.ID, false, false); err != nil {
		t.Fatalf("AddMember regularMember failed: %v", err)
	}

	// Test 1: admin1 tries to block admin2 (another admin) → 403 cannot_block_admin
	banBody, _ := json.Marshal(map[string]string{"user_id": admin2.ID, "reason": "test"})
	banReq := httptest.NewRequest("POST", "/api/v1/groups/"+group.ID+"/blocked-users?id="+group.ID, bytes.NewReader(banBody))
	banReq = banReq.WithContext(middleware.ContextWithUser(banReq.Context(), suite.claimsForUser(admin1)))
	banRec := httptest.NewRecorder()
	suite.handler.BlockMember(banRec, banReq)
	if banRec.Code != http.StatusForbidden {
		t.Fatalf("admin blocks admin expected 403, got %d: %s", banRec.Code, banRec.Body.String())
	}
	var errResp struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(banRec.Body.Bytes(), &errResp); err != nil {
		t.Fatalf("failed to decode error response: %v", err)
	}
	if errResp.Error != "cannot_block_admin" {
		t.Errorf("expected cannot_block_admin error code, got %s", errResp.Error)
	}

	// Verify admin2 is still a member and admin, and NOT blocked.
	isMember, _ := suite.groupRepo.IsUserMember(ctx, group.ID, admin2.ID)
	if !isMember {
		t.Error("admin2 should still be a member after failed block attempt")
	}
	isAdmin, _ := suite.groupRepo.IsUserAdmin(ctx, group.ID, admin2.ID)
	if !isAdmin {
		t.Error("admin2 should still be an admin after failed block attempt")
	}
	isBlocked, _ := suite.groupRepo.IsUserBlockedFromGroup(ctx, group.ID, admin2.ID)
	if isBlocked {
		t.Error("admin2 should not be blocked after failed block attempt")
	}

	// Test 2: superuser blocks admin2 → 200 OK
	banReq2 := httptest.NewRequest("POST", "/api/v1/groups/"+group.ID+"/blocked-users?id="+group.ID, bytes.NewReader(banBody))
	banReq2 = banReq2.WithContext(middleware.ContextWithUser(banReq2.Context(), suite.claimsForUser(superuser)))
	banRec2 := httptest.NewRecorder()
	suite.handler.BlockMember(banRec2, banReq2)
	if banRec2.Code != http.StatusOK {
		t.Fatalf("superuser blocks admin expected 200, got %d: %s", banRec2.Code, banRec2.Body.String())
	}

	// Verify admin2 is no longer a member.
	isMember, _ = suite.groupRepo.IsUserMember(ctx, group.ID, admin2.ID)
	if isMember {
		t.Error("admin2 should have been removed after superuser block")
	}

	// Test 3: admin1 blocks regularMember (non-admin) → 200 OK
	memberBody, _ := json.Marshal(map[string]string{"user_id": regularMember.ID, "reason": "test"})
	blockReq := httptest.NewRequest("POST", "/api/v1/groups/"+group.ID+"/blocked-users?id="+group.ID, bytes.NewReader(memberBody))
	blockReq = blockReq.WithContext(middleware.ContextWithUser(blockReq.Context(), suite.claimsForUser(admin1)))
	blockRec := httptest.NewRecorder()
	suite.handler.BlockMember(blockRec, blockReq)
	if blockRec.Code != http.StatusOK {
		t.Fatalf("admin blocks regular member expected 200, got %d: %s", blockRec.Code, blockRec.Body.String())
	}

	// Verify regularMember is no longer a member.
	isMember, _ = suite.groupRepo.IsUserMember(ctx, group.ID, regularMember.ID)
	if isMember {
		t.Error("regularMember should have been removed after block")
	}
}

// TestGroupHandler_RespondToInvitation_RejectedAcceptStaysPending verifies that a
// failed accept (blocked invitee or departed inviter) does NOT mark the invitation
// accepted — it remains pending so it isn't silently consumed.
func TestGroupHandler_RespondToInvitation_RejectedAcceptStaysPending(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("grp_inv_pend_admin", models.TierVouched, false)
	admin.VouchVerified = true
	inviter := suite.createTestUser("grp_inv_pend_inviter", models.TierVouched, false)
	inviter.VouchVerified = true
	blockedUser := suite.createTestUser("grp_inv_pend_blocked", models.TierVouched, false)
	blockedUser.VouchVerified = true
	staleUser := suite.createTestUser("grp_inv_pend_stale", models.TierVouched, false)
	staleUser.VouchVerified = true
	region := suite.createTestRegion("GrpInvPendRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Inv Pending Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	_ = suite.groupRepo.AddMember(ctx, group.ID, inviter.ID, false, false)
	defer suite.cleanup([]string{admin.ID, inviter.ID, blockedUser.ID, staleUser.ID}, []string{region.ID}, []string{group.ID})

	respondAccept := func(invitationID string, u *models.User) int {
		body, _ := json.Marshal(models.RespondToGroupInvitationRequest{Accept: boolPtr(true)})
		req := httptest.NewRequest("POST", "/api/v1/group-invitations/"+invitationID+"/respond?id="+invitationID, bytes.NewReader(body))
		req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(u)))
		rec := httptest.NewRecorder()
		suite.handler.RespondToInvitation(rec, req)
		return rec.Code
	}
	invitationStatus := func(invitationID string) string {
		inv, gErr := suite.groupRepo.GetInvitation(ctx, invitationID)
		if gErr != nil {
			t.Fatalf("GetInvitation failed: %v", gErr)
		}
		return string(inv.Status)
	}

	// Case 1: blocked invitee.
	inv1, err := suite.groupRepo.CreateInvitation(ctx, group.ID, blockedUser.ID, admin.ID)
	if err != nil {
		t.Fatalf("CreateInvitation failed: %v", err)
	}
	if err := suite.groupRepo.BlockUser(ctx, group.ID, blockedUser.ID, &admin.ID, nil); err != nil {
		t.Fatalf("BlockUser failed: %v", err)
	}
	if code := respondAccept(inv1.ID, blockedUser); code != http.StatusForbidden {
		t.Errorf("blocked invitee accept: expected 403, got %d", code)
	}
	if s := invitationStatus(inv1.ID); s != "pending" {
		t.Errorf("blocked invitee: invitation should remain pending, got %q", s)
	}

	// Case 2: stale inviter (inviter leaves before invitee accepts).
	inv2, err := suite.groupRepo.CreateInvitation(ctx, group.ID, staleUser.ID, inviter.ID)
	if err != nil {
		t.Fatalf("CreateInvitation failed: %v", err)
	}
	// Delete the membership with SQL so the invitation stays pending and the 409 path is covered.
	if _, err := suite.db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group.ID, inviter.ID); err != nil {
		t.Fatalf("delete inviter membership failed: %v", err)
	}
	if code := respondAccept(inv2.ID, staleUser); code != http.StatusConflict {
		t.Errorf("stale inviter accept: expected 409, got %d", code)
	}
	if s := invitationStatus(inv2.ID); s != "pending" {
		t.Errorf("stale inviter: invitation should remain pending, got %q", s)
	}

	// Case 3: RemoveMember cancels the inviter's pending invitation, so accepting it is a 404.
	_ = suite.groupRepo.AddMember(ctx, group.ID, inviter.ID, false, false)
	if err := suite.groupRepo.RemoveMember(ctx, group.ID, inviter.ID); err != nil {
		t.Fatalf("RemoveMember failed: %v", err)
	}
	if code := respondAccept(inv2.ID, staleUser); code != http.StatusNotFound {
		t.Errorf("cancelled invitation accept: expected 404, got %d", code)
	}
	if s := invitationStatus(inv2.ID); s != "cancelled" {
		t.Errorf("RemoveMember: invitation should be cancelled, got %q", s)
	}
}

// TestGroupHandler_RespondToInvitation_InsertFailureRollsBack verifies the accept
// is transactional: if the membership insert fails (here the invitee is already a
// member, so the unique key rejects the insert), the invitation is NOT consumed —
// it remains pending and the handler returns 409.
func TestGroupHandler_RespondToInvitation_InsertFailureRollsBack(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("grp_inv_tx_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grp_inv_tx_invitee", models.TierVouched, false)
	invitee.VouchVerified = true
	region := suite.createTestRegion("GrpInvTxRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Inv Tx Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	inv, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("CreateInvitation failed: %v", err)
	}
	// Invitee is already a member via another path — the accept's INSERT will hit
	// the unique key and the whole transaction must roll back.
	if err := suite.groupRepo.AddMember(ctx, group.ID, invitee.ID, false, false); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	body, _ := json.Marshal(models.RespondToGroupInvitationRequest{Accept: boolPtr(true)})
	req := httptest.NewRequest("POST", "/api/v1/group-invitations/"+inv.ID+"/respond?id="+inv.ID, bytes.NewReader(body))
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(invitee)))
	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for already-member accept, got %d: %s", rec.Code, rec.Body.String())
	}
	got, err := suite.groupRepo.GetInvitation(ctx, inv.ID)
	if err != nil {
		t.Fatalf("GetInvitation failed: %v", err)
	}
	if string(got.Status) != "pending" {
		t.Errorf("failed accept must roll back; invitation should stay pending, got %q", got.Status)
	}
}

// TestGroupHandler_RespondToInvitation_MissingAcceptReturns400 verifies that an empty body or missing accept field returns 400.
func TestGroupHandler_RespondToInvitation_MissingAcceptReturns400(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("grpmissing_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grpmissing_invitee", models.TierVouched, false)
	invitee.VouchVerified = true
	region := suite.createTestRegion("GrpMissingRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Missing Accept Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(invitee)

	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for missing accept field, got %d: %s", rec.Code, rec.Body.String())
	}

	got, err := suite.groupRepo.GetInvitation(ctx, invitation.ID)
	if err != nil {
		t.Fatalf("GetInvitation failed: %v", err)
	}
	if string(got.Status) != "pending" {
		t.Errorf("missing accept must not change invitation; should stay pending, got %q", got.Status)
	}
}

// TestGroupHandler_RespondToInvitation_WrongFieldFormatReturns400 verifies that action field returns 400.
func TestGroupHandler_RespondToInvitation_WrongFieldFormatReturns400(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("grpwrongfmt_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grpwrongfmt_invitee", models.TierVouched, false)
	invitee.VouchVerified = true
	region := suite.createTestRegion("GrpWrongFmtRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Wrong Format Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(invitee)

	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader([]byte(`{"action":"accept"}`)))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for wrong field format, got %d: %s", rec.Code, rec.Body.String())
	}

	got, err := suite.groupRepo.GetInvitation(ctx, invitation.ID)
	if err != nil {
		t.Fatalf("GetInvitation failed: %v", err)
	}
	if string(got.Status) != "pending" {
		t.Errorf("wrong format must not change invitation; should stay pending, got %q", got.Status)
	}
}

// TestGroupHandler_JoinViaLink_DisallowedJoinDoesNotBurnUse verifies blocked and
// already-member join attempts do not increment the invite link's use_count.
func TestGroupHandler_JoinViaLink_DisallowedJoinDoesNotBurnUse(t *testing.T) {
	suite := setupGroupTestSuite(t)
	suite.handler.SetRateLimiter(services.NewInMemoryRateLimiter())
	ctx := context.Background()

	admin := suite.createTestUser("grp_burn_admin", models.TierVouched, false)
	admin.VouchVerified = true
	blockedUser := suite.createTestUser("grp_burn_blocked", models.TierVouched, false)
	blockedUser.VouchVerified = true
	memberUser := suite.createTestUser("grp_burn_member", models.TierVouched, false)
	memberUser.VouchVerified = true
	region := suite.createTestRegion("GrpBurnRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Burn Test Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, blockedUser.ID, memberUser.ID}, []string{region.ID}, []string{group.ID})

	_ = suite.groupRepo.BlockUser(ctx, group.ID, blockedUser.ID, &admin.ID, nil)
	_ = suite.groupRepo.AddMember(ctx, group.ID, memberUser.ID, false, false)

	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("CreateInviteLink failed: %v", err)
	}

	join := func(u *models.User) int {
		reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
		req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(u)))
		rec := httptest.NewRecorder()
		suite.handler.JoinViaLink(rec, req)
		return rec.Code
	}
	useCount := func() int {
		l, gErr := suite.groupRepo.GetInviteLinkByToken(ctx, link.Token)
		if gErr != nil {
			t.Fatalf("GetInviteLinkByToken failed: %v", gErr)
		}
		return l.UseCount
	}

	if uc := useCount(); uc != 0 {
		t.Fatalf("precondition: expected use_count 0, got %d", uc)
	}

	if code := join(blockedUser); code != http.StatusForbidden {
		t.Errorf("blocked join: expected 403, got %d", code)
	}
	if uc := useCount(); uc != 0 {
		t.Errorf("blocked join must not burn a use; use_count=%d", uc)
	}

	if code := join(memberUser); code != http.StatusConflict {
		t.Errorf("already-member join: expected 409, got %d", code)
	}
	if uc := useCount(); uc != 0 {
		t.Errorf("already-member join must not burn a use; use_count=%d", uc)
	}

	// Sanity: an allowed join DOES consume one use.
	newUser := suite.createTestUser("grp_burn_ok", models.TierVouched, false)
	newUser.VouchVerified = true
	defer suite.cleanup([]string{newUser.ID}, nil, nil)
	if code := join(newUser); code != http.StatusOK {
		t.Fatalf("allowed join: expected 200, got %d", code)
	}
	if uc := useCount(); uc != 1 {
		t.Errorf("allowed join should increment use_count to 1, got %d", uc)
	}
}

func TestGroupHandler_ListResources_FilteredByAccessTier(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_ls_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpres_ls_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpResListRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource List Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	// Add member as non-admin
	_ = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)

	// Create resources with different tiers
	_, _ = suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "Open Resource", URL: "https://open.example.com", AccessTier: "open",
	})
	_, _ = suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "Member Resource", URL: "https://member.example.com", AccessTier: "member",
	})
	_, _ = suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "Admin Resource", URL: "https://admin.example.com", AccessTier: "admin_only",
	})

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// Member should see open + member but NOT admin_only
	memberClaims := suite.claimsForUser(member)
	req := httptest.NewRequest("GET", "/resources?id="+group.ID, nil)
	ctx = middleware.ContextWithUser(req.Context(), memberClaims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListResources(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var response map[string][]models.GroupResource
	_ = json.NewDecoder(rec.Body).Decode(&response)

	resources := response["resources"]
	if len(resources) != 2 {
		t.Fatalf("Expected 2 resources for member, got %d", len(resources))
	}

	for _, r := range resources {
		if r.AccessTier == models.AccessTierAdminOnly {
			t.Error("Member should not see admin_only resources")
		}
	}
}

func TestGroupHandler_UpdateResource_AdminSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_upd_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpResUpdateRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Update Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	resource, err := suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "Original", URL: "https://orig.example.com", AccessTier: "member",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	newTitle := "Updated"
	updateBody := models.UpdateResourceRequest{Title: &newTitle}
	bodyBytes, _ := json.Marshal(updateBody)

	req := httptest.NewRequest("PUT", "/resources?id="+group.ID+"&rid="+resource.ID, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.UpdateResource(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify update
	updated, _ := suite.groupRepo.GetResource(ctx, resource.ID)
	if updated.Title != "Updated" {
		t.Errorf("Expected title 'Updated', got %q", updated.Title)
	}
}

func TestGroupHandler_DeleteResource_AdminSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_del_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpResDeleteRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Delete Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	resource, err := suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "To Delete", URL: "https://delete.example.com", AccessTier: "member",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	req := httptest.NewRequest("DELETE", "/resources?id="+group.ID+"&rid="+resource.ID, nil)
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.DeleteResource(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify deleted
	_, err = suite.groupRepo.GetResource(ctx, resource.ID)
	if err != database.ErrResourceNotFound {
		t.Errorf("Expected ErrResourceNotFound after delete, got %v", err)
	}
}

// --- Group Blocking: Repository Tests ---

func TestGroupRepo_BlockGroup(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("blk_repo_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("BlkRepoRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block Repo Group A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block Repo Group B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	// Block
	err := suite.groupRepo.BlockGroup(ctx, groupA.ID, groupB.ID)
	if err != nil {
		t.Fatalf("BlockGroup failed: %v", err)
	}

	// IsGroupBlocked
	blocked, err := suite.groupRepo.IsGroupBlocked(ctx, groupA.ID, groupB.ID)
	if err != nil {
		t.Fatalf("IsGroupBlocked failed: %v", err)
	}
	if !blocked {
		t.Error("Expected group to be blocked")
	}

	// Not blocked in reverse direction
	blockedReverse, err := suite.groupRepo.IsGroupBlocked(ctx, groupB.ID, groupA.ID)
	if err != nil {
		t.Fatalf("IsGroupBlocked reverse failed: %v", err)
	}
	if blockedReverse {
		t.Error("Expected reverse direction to not be blocked")
	}

	// List blocked
	blockedGroups, err := suite.groupRepo.ListBlockedGroups(ctx, groupA.ID)
	if err != nil {
		t.Fatalf("ListBlockedGroups failed: %v", err)
	}
	if len(blockedGroups) != 1 {
		t.Fatalf("Expected 1 blocked group, got %d", len(blockedGroups))
	}
	if blockedGroups[0].ID != groupB.ID {
		t.Errorf("Expected blocked group ID %s, got %s", groupB.ID, blockedGroups[0].ID)
	}

	// Duplicate block
	err = suite.groupRepo.BlockGroup(ctx, groupA.ID, groupB.ID)
	if err != database.ErrGroupAlreadyBlocked {
		t.Errorf("Expected ErrGroupAlreadyBlocked, got %v", err)
	}

	// Self-block
	err = suite.groupRepo.BlockGroup(ctx, groupA.ID, groupA.ID)
	if err != database.ErrCannotBlockSelf {
		t.Errorf("Expected ErrCannotBlockSelf, got %v", err)
	}

	// Unblock
	err = suite.groupRepo.UnblockGroup(ctx, groupA.ID, groupB.ID)
	if err != nil {
		t.Fatalf("UnblockGroup failed: %v", err)
	}

	// Verify unblocked
	blocked, _ = suite.groupRepo.IsGroupBlocked(ctx, groupA.ID, groupB.ID)
	if blocked {
		t.Error("Expected group to be unblocked")
	}

	// Unblock nonexistent
	err = suite.groupRepo.UnblockGroup(ctx, groupA.ID, groupB.ID)
	if err != database.ErrGroupNotFound {
		t.Errorf("Expected ErrGroupNotFound for unblocking non-blocked, got %v", err)
	}
}

// --- Group Blocking: Handler Tests ---

func TestGroupHandler_BlockGroup_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("blk_h_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("BlkHandlerRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block Handler A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block Handler B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	claims := suite.claimsForUser(admin)
	body, _ := json.Marshal(map[string]string{"group_id": groupB.ID})
	req := httptest.NewRequest("POST", "/blocks?id="+groupA.ID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.BlockGroup(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify blocked
	blocked, _ := suite.groupRepo.IsGroupBlocked(ctx, groupA.ID, groupB.ID)
	if !blocked {
		t.Error("Expected group to be blocked after handler call")
	}
}

func TestGroupHandler_UnblockGroup_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("unblk_h_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("UnblkHandlerRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Unblock Handler A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Unblock Handler B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	// Block first
	_ = suite.groupRepo.BlockGroup(ctx, groupA.ID, groupB.ID)

	claims := suite.claimsForUser(admin)
	req := httptest.NewRequest("DELETE", "/blocks?id="+groupA.ID+"&gid="+groupB.ID, nil)
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.UnblockGroup(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify unblocked
	blocked, _ := suite.groupRepo.IsGroupBlocked(ctx, groupA.ID, groupB.ID)
	if blocked {
		t.Error("Expected group to be unblocked after handler call")
	}
}

func TestGroupHandler_ListBlockedGroups_Success(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("lstblk_h_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("LstBlkHandlerRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "List Block Handler A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "List Block Handler B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	_ = suite.groupRepo.BlockGroup(ctx, groupA.ID, groupB.ID)

	claims := suite.claimsForUser(admin)
	req := httptest.NewRequest("GET", "/blocks?id="+groupA.ID, nil)
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.ListBlockedGroups(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var body map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&body)
	blockedGroups := body["blocked_groups"].([]interface{})
	if len(blockedGroups) != 1 {
		t.Fatalf("Expected 1 blocked group, got %d", len(blockedGroups))
	}
}

func TestGroupHandler_BlockGroup_NonAdminRejected(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("blk_admin_ok", models.TierVouched, false)
	admin.VouchVerified = true
	nonAdmin := suite.createTestUser("blk_nonadmin", models.TierVouched, false)
	nonAdmin.VouchVerified = true
	region := suite.createTestRegion("BlkNonAdminRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, nonAdmin.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block NonAdmin A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block NonAdmin B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	// Add nonAdmin as regular member
	_ = suite.groupRepo.AddMember(ctx, groupA.ID, nonAdmin.ID, false, false)

	defer suite.cleanup([]string{admin.ID, nonAdmin.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	claims := suite.claimsForUser(nonAdmin)
	body, _ := json.Marshal(map[string]string{"group_id": groupB.ID})
	req := httptest.NewRequest("POST", "/blocks?id="+groupA.ID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.BlockGroup(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_BlockGroup_SelfBlockRejected(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("blk_self_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("BlkSelfRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Block Self Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{groupA.ID})

	claims := suite.claimsForUser(admin)
	body, _ := json.Marshal(map[string]string{"group_id": groupA.ID})
	req := httptest.NewRequest("POST", "/blocks?id="+groupA.ID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.BlockGroup(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
	}
}

// =============================================================================
// Topic Board Handler Tests
// =============================================================================

func TestGroupHandler_TopicBoard_CreatePosting(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("tb_h_create", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("TBHandlerRegion", models.RegionTypeState, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	groupReq := &models.CreateGroupRequest{
		Name: "TB Handler Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, groupReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	t.Run("admin can create posting", func(t *testing.T) {
		claims := suite.claimsForUser(admin)
		body, _ := json.Marshal(models.CreateTopicBoardPostingRequest{
			Description: "Looking for mutual aid partners nearby",
			Tags:        []string{"mutual-aid", "safety"},
		})
		req := httptest.NewRequest("POST", "/topic-board?id="+group.ID, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		reqCtx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(reqCtx)

		rec := httptest.NewRecorder()
		suite.handler.CreateOrUpdatePosting(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var posting models.TopicBoardPostingWithTags
		_ = json.NewDecoder(rec.Body).Decode(&posting)
		if posting.ID == "" {
			t.Error("Expected posting ID")
		}
		if posting.Description != "Looking for mutual aid partners nearby" {
			t.Errorf("Unexpected description: %s", posting.Description)
		}
		if len(posting.Tags) != 2 {
			t.Errorf("Expected 2 tags, got %d", len(posting.Tags))
		}
	})
}

func TestGroupHandler_TopicBoard_CreatePosting_NonAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("tb_h_nonadm_a", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("tb_h_nonadm_m", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("TBNonAdminRegion", models.RegionTypeState, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "TB NonAdmin Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Add member as non-admin
	_ = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(member)
	body, _ := json.Marshal(models.CreateTopicBoardPostingRequest{
		Description: "Non-admin trying to post something",
		Tags:        []string{"test"},
	})
	req := httptest.NewRequest("POST", "/topic-board?id="+group.ID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.CreateOrUpdatePosting(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_TopicBoard_BrowseByTag(t *testing.T) {
	suite := setupGroupTestSuite(t)

	adminA := suite.createTestUser("tb_h_br_a", models.TierVouched, false)
	adminA.VouchVerified = true
	adminB := suite.createTestUser("tb_h_br_b", models.TierVouched, false)
	adminB.VouchVerified = true
	region := suite.createTestRegion("TBBrowseRegion", models.RegionTypeState, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, adminA.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminB.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "TB Browse A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, adminA.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "TB Browse B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, adminB.ID)

	defer suite.cleanup([]string{adminA.ID, adminB.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	// Create postings
	_, _ = suite.groupRepo.CreateOrUpdatePosting(ctx, groupB.ID, &models.CreateTopicBoardPostingRequest{
		Description: "Group B is ready for mutual aid",
		Tags:        []string{"mutual-aid"},
	})

	t.Run("browse returns matching postings", func(t *testing.T) {
		claims := suite.claimsForUser(adminA)
		req := httptest.NewRequest("GET", "/topic-board?tag=mutual-aid&group_id="+groupA.ID, nil)
		reqCtx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(reqCtx)

		rec := httptest.NewRecorder()
		suite.handler.BrowsePostings(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var result map[string][]models.TopicBoardPostingWithTags
		_ = json.NewDecoder(rec.Body).Decode(&result)
		postings := result["postings"]
		if len(postings) != 1 {
			t.Fatalf("Expected 1 posting, got %d", len(postings))
		}
		if postings[0].GroupID != groupB.ID {
			t.Errorf("Expected group B, got %s", postings[0].GroupID)
		}
	})

	t.Run("browse without tag returns all postings", func(t *testing.T) {
		claims := suite.claimsForUser(adminA)
		req := httptest.NewRequest("GET", "/topic-board?group_id="+groupA.ID, nil)
		reqCtx := middleware.ContextWithUser(req.Context(), claims)
		req = req.WithContext(reqCtx)

		rec := httptest.NewRecorder()
		suite.handler.BrowsePostings(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestGroupHandler_TopicBoard_BrowseExcludesBlocked(t *testing.T) {
	suite := setupGroupTestSuite(t)

	adminA := suite.createTestUser("tb_h_blk_a", models.TierVouched, false)
	adminA.VouchVerified = true
	adminB := suite.createTestUser("tb_h_blk_b", models.TierVouched, false)
	adminB.VouchVerified = true
	region := suite.createTestRegion("TBBlockRegion", models.RegionTypeState, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, adminA.ID, region.ID, false)
	_ = suite.regionRepo.AddUserToRegion(ctx, adminB.ID, region.ID, false)

	groupA, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "TB Block A", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, adminA.ID)
	groupB, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "TB Block B", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, adminB.ID)

	defer suite.cleanup([]string{adminA.ID, adminB.ID}, []string{region.ID}, []string{groupA.ID, groupB.ID})

	// Create posting for group B
	_, _ = suite.groupRepo.CreateOrUpdatePosting(ctx, groupB.ID, &models.CreateTopicBoardPostingRequest{
		Description: "Group B offers mutual aid services",
		Tags:        []string{"mutual-aid"},
	})

	// Block group B from group A
	_ = suite.groupRepo.BlockGroup(ctx, groupA.ID, groupB.ID)

	claims := suite.claimsForUser(adminA)
	req := httptest.NewRequest("GET", "/topic-board?tag=mutual-aid&group_id="+groupA.ID, nil)
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.BrowsePostings(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.TopicBoardPostingWithTags
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if len(result["postings"]) != 0 {
		t.Errorf("Expected 0 postings (blocked group excluded), got %d", len(result["postings"]))
	}
}

func TestGroupHandler_TopicBoard_RemovePosting(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("tb_h_remove", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("TBRemoveRegion", models.RegionTypeState, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, _ := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "TB Remove Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)

	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	// Create posting
	_, _ = suite.groupRepo.CreateOrUpdatePosting(ctx, group.ID, &models.CreateTopicBoardPostingRequest{
		Description: "Posting that will be removed later",
		Tags:        []string{"test"},
	})

	claims := suite.claimsForUser(admin)
	req := httptest.NewRequest("DELETE", "/topic-board?id="+group.ID, nil)
	reqCtx := middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(reqCtx)

	rec := httptest.NewRecorder()
	suite.handler.RemovePosting(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify posting is gone
	_, err := suite.groupRepo.GetPosting(ctx, group.ID)
	if err == nil {
		t.Error("Expected posting to be removed")
	}
}

// --- Verification Simplification Tests ---

func TestGroupHandler_Create_PostcardVerifiedSuccess(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createPostcardVerifiedUser("grpcreate_pcard_ok")
	region := suite.createTestRegion("GrpPcardRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	body := models.CreateGroupRequest{
		Name:       "Postcard Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("Expected 201, got %d: %s", rec.Code, rec.Body.String())
	}

	var created models.Group
	_ = json.NewDecoder(rec.Body).Decode(&created)
	if created.ID == "" {
		t.Error("Expected group ID in response")
	}

	suite.cleanup(nil, nil, []string{created.ID})
}

func TestGroupHandler_Create_VouchOnlyCannotCreate(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpcreate_vouchonly", models.TierVouched, false)
	user.VouchVerified = true
	// PostcardVerified is false by default
	region := suite.createTestRegion("GrpVouchOnlyRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	body := models.CreateGroupRequest{
		Name:       "Should Fail",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403 for vouch-only user, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_Create_RejectsSchoolID(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createPostcardVerifiedUser("grpcreate_schoolid_reject")
	region := suite.createTestRegion("GrpSchoolIDRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, false)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, nil)

	claims := suite.claimsForUser(user)
	schoolID := "some-school-id"
	body := models.CreateGroupRequest{
		Name:       "Should Fail",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
		SchoolID:   &schoolID,
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.Create(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 when school_id is provided, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "school_id_not_allowed" {
		t.Errorf("Expected error 'school_id_not_allowed', got '%v'", errResp["error"])
	}

	// Verify no group was created
	groups, err := suite.groupRepo.ListByUser(context.Background(), user.ID)
	if err != nil {
		t.Fatalf("Failed to list groups: %v", err)
	}
	for _, g := range groups {
		if g.Name == "Should Fail" {
			t.Error("Expected no group to be created when school_id is provided")
		}
	}
}

func TestGroupHandler_ListMembers_AddressVerifiedVisible(t *testing.T) {
	suite := setupGroupTestSuite(t)

	// Create postcard-verified user (will show address_verified = true)
	admin := suite.createPostcardVerifiedUser("grpmem_addrvis_admin")
	member := suite.createPostcardVerifiedUser("grpmem_addrvis_member")
	region := suite.createTestRegion("GrpAddrVisRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Address Visible Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// show_address_verification defaults to true
	err = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// Member (non-admin) lists members
	claims := suite.claimsForUser(member)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/members", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListMembers(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.GroupMemberWithUser
	_ = json.NewDecoder(rec.Body).Decode(&result)
	members := result["members"]
	if len(members) != 2 {
		t.Fatalf("Expected 2 members, got %d", len(members))
	}

	// Both members are postcard-verified, so address_verified should be true
	for _, m := range members {
		if !m.AddressVerified {
			t.Errorf("Expected address_verified=true for user %s, got false", m.Username)
		}
	}
}

func TestGroupHandler_ListMembers_AddressVerifiedHidden(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createPostcardVerifiedUser("grpmem_addrhid_admin")
	member := suite.createPostcardVerifiedUser("grpmem_addrhid_member")
	region := suite.createTestRegion("GrpAddrHidRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Address Hidden Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Disable show_address_verification
	showFalse := false
	err = suite.groupRepo.Update(ctx, group.ID, &models.UpdateGroupRequest{
		ShowAddressVerification: &showFalse,
	})
	if err != nil {
		t.Fatalf("Failed to update group: %v", err)
	}

	err = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// Non-admin member lists members -- address_verified should be hidden
	claims := suite.claimsForUser(member)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/members", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListMembers(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.GroupMemberWithUser
	_ = json.NewDecoder(rec.Body).Decode(&result)
	members := result["members"]
	if len(members) != 2 {
		t.Fatalf("Expected 2 members, got %d", len(members))
	}

	// address_verified should be false for all members since setting is off and caller is non-admin
	for _, m := range members {
		if m.AddressVerified {
			t.Errorf("Expected address_verified=false for user %s when setting is off, got true", m.Username)
		}
	}
}

func TestGroupHandler_ListMembers_AddressVerifiedVisibleToAdmin(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createPostcardVerifiedUser("grpmem_addradm_admin")
	member := suite.createPostcardVerifiedUser("grpmem_addradm_member")
	region := suite.createTestRegion("GrpAddrAdmRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	createReq := &models.CreateGroupRequest{
		Name:       "Address Admin Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}
	group, err := suite.groupRepo.Create(ctx, createReq, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}

	// Disable show_address_verification
	showFalse := false
	err = suite.groupRepo.Update(ctx, group.ID, &models.UpdateGroupRequest{
		ShowAddressVerification: &showFalse,
	})
	if err != nil {
		t.Fatalf("Failed to update group: %v", err)
	}

	err = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	if err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{group.ID})

	// Admin lists members -- should still see address_verified even with setting off
	claims := suite.claimsForUser(admin)

	req := httptest.NewRequest("GET", "/groups/"+group.ID+"/members", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(req.Context(), claims)
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.ListMembers(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result map[string][]models.GroupMemberWithUser
	_ = json.NewDecoder(rec.Body).Decode(&result)
	members := result["members"]
	if len(members) != 2 {
		t.Fatalf("Expected 2 members, got %d", len(members))
	}

	// Admin should see the real address_verified values (both true since postcard-verified)
	for _, m := range members {
		if !m.AddressVerified {
			t.Errorf("Expected address_verified=true for admin view of user %s, got false", m.Username)
		}
	}
}

// --- Get Signal Group Secret Tests ---

func (s *GroupTestSuite) createSignalGroupWithEncryptedSecret(groupID, creatorID string, accessTier models.AccessTier) (*models.SignalGroup, *models.EncryptedSecret) {
	ctx := context.Background()
	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Encrypted SG",
		AccessTier:   accessTier,
		CreatedBy:    &creatorID,
	}
	if err := s.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		s.t.Fatalf("Failed to create signal group: %v", err)
	}

	encryptedSecretRepo := database.NewEncryptedSecretRepository(s.db)
	secret := &models.EncryptedSecret{
		SecretType:       "signal_group_invite",
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "test_payload_encrypted",
		EncryptionIV:     "test_iv",
		UpdatedBy:        creatorID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: creatorID, WrappedDEK: "test_wrapped_dek_for_creator"},
	}
	if err := encryptedSecretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		s.t.Fatalf("Failed to create encrypted secret: %v", err)
	}
	return sg, secret
}

func TestGroupHandler_GetSignalGroupSecret_EntitledMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_secret_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpsg_secret_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRegion1", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	_ = suite.groupRepo.AddMember(ctx, groupID, member.ID, false, false)

	sg, secret := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierMember)

	// Add wrapped DEK for member
	if err := testutil.InsertSecretKey(ctx, suite.db, secret.ID, 1, member.ID, "test_wrapped_dek_for_member", false); err != nil {
		suite.t.Fatalf("insert wrapped key: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(member)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusOK {
		t.Fatalf("Expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var result models.EncryptedSecretResponse
	_ = json.NewDecoder(rec.Body).Decode(&result)
	if result.SecretID != secret.ID {
		t.Errorf("Expected SecretID %s, got %s", secret.ID, result.SecretID)
	}
	if result.EncryptedPayload != "test_payload_encrypted" {
		t.Errorf("Expected encrypted payload, got %s", result.EncryptedPayload)
	}
	if result.WrappedDEK != "test_wrapped_dek_for_member" {
		t.Errorf("Expected wrapped DEK for member, got %s", result.WrappedDEK)
	}
}

func TestGroupHandler_GetSignalGroupSecret_UnderTierCaller(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_secret_admin2", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpsg_secret_member2", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRegion2", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	_ = suite.groupRepo.AddMember(ctx, groupID, member.ID, false, false)

	sg, secret := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierAdminOnly)

	// Add wrapped DEK for member (but they're not an admin)
	if err := testutil.InsertSecretKey(ctx, suite.db, secret.ID, 1, member.ID, "test_wrapped_dek_for_member", false); err != nil {
		suite.t.Fatalf("insert wrapped key: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(member)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403 for under-tier caller, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_GetSignalGroupSecret_NonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_secret_admin3", models.TierVouched, false)
	admin.VouchVerified = true
	outsider := suite.createTestUser("grpsg_secret_outsider", models.TierVouched, false)
	outsider.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRegion3", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, outsider.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	sg, _ := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierOpen)

	defer suite.cleanup([]string{admin.ID, outsider.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(outsider)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403 for non-member, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_GetSignalGroupSecret_UnknownSignalGroupID(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_secret_unknown", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRegion4", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)

	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(user)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/unknown-sg-id/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", "unknown-sg-id")
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusNotFound {
		t.Errorf("Expected 404 for unknown signal group, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_GetSignalGroupSecret_NoWrappedDEK(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_secret_admin4", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpsg_secret_member4", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRegion5", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	_ = suite.groupRepo.AddMember(ctx, groupID, member.ID, false, false)

	sg, _ := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierMember)

	// Do NOT add wrapped DEK for member

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(member)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusForbidden {
		t.Errorf("Expected 403 for member with no wrapped DEK, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_GetSignalGroupSecret_SuperuserBypass(t *testing.T) {
	suite := setupGroupTestSuite(t)

	superuser := suite.createTestUser("grpsg_secret_superuser", models.TierUnverified, true)
	admin := suite.createTestUser("grpsg_secret_admin5", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRegion6", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	sg, secret := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierAdminOnly)

	// Add wrapped DEK for superuser even though they're not in the group
	if err := testutil.InsertSecretKey(ctx, suite.db, secret.ID, 1, superuser.ID, "test_wrapped_dek_for_superuser", false); err != nil {
		suite.t.Fatalf("insert wrapped key: %v", err)
	}

	defer suite.cleanup([]string{superuser.ID, admin.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(superuser)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	// Superusers hold no wrapped DEKs; a leftover row must not be served
	if rec.Code != http.StatusForbidden {
		t.Fatalf("Expected 403 for superuser, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "wrapped_dek") || strings.Contains(rec.Body.String(), "test_wrapped_dek_for_superuser") {
		t.Errorf("Response must not contain a wrapped DEK: %s", rec.Body.String())
	}
	var errResp ErrorResponse
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp.Error != ErrCodeSuperuserNoKey {
		t.Errorf("Expected error %q, got %q", ErrCodeSuperuserNoKey, errResp.Error)
	}
}

func TestGroupHandler_GetSignalGroupSecret_KeyPendingPlaceholder(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_secret_keyping_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpsg_secret_keyping_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretKeyPingRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	_ = suite.groupRepo.AddMember(ctx, groupID, member.ID, false, false)

	sg, secret := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierMember)

	// Add placeholder wrapped DEK for member (empty wrapped_dek, rekey_needed=TRUE)
	if err := testutil.InsertSecretKey(ctx, suite.db, secret.ID, 1, member.ID, "", true); err != nil {
		suite.t.Fatalf("insert wrapped key: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(member)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusConflict {
		t.Errorf("Expected 409 for key_pending placeholder, got %d: %s", rec.Code, rec.Body.String())
	}

	var errResp map[string]interface{}
	_ = json.NewDecoder(rec.Body).Decode(&errResp)
	if errResp["error"] != "key_pending" {
		t.Errorf("Expected error code 'key_pending', got %v", errResp["error"])
	}
}

func TestGroupHandler_GetSignalGroupSecret_KeyPendingAfterRekey(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpsg_secret_rekey_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grpsg_secret_rekey_member", models.TierVouched, false)
	member.VouchVerified = true
	region := suite.createTestRegion("GrpSGSecretRekeyRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)

	groupID := suite.createActiveGroupForSignalTests(admin, region)
	_ = suite.groupRepo.AddMember(ctx, groupID, member.ID, false, false)

	sg, secret := suite.createSignalGroupWithEncryptedSecret(groupID, admin.ID, models.AccessTierMember)

	// Add placeholder wrapped DEK for member
	if err := testutil.InsertSecretKey(ctx, suite.db, secret.ID, 1, member.ID, "", true); err != nil {
		suite.t.Fatalf("insert wrapped key: %v", err)
	}

	defer suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, []string{groupID})

	// First request: should get 409 key_pending
	claims := suite.claimsForUser(member)
	httpReq := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q := httpReq.URL.Query()
	q.Set("id", sg.ID)
	httpReq.URL.RawQuery = q.Encode()
	ctx = middleware.ContextWithUser(httpReq.Context(), claims)
	httpReq = httpReq.WithContext(ctx)

	rec := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec, httpReq)

	if rec.Code != http.StatusConflict {
		t.Errorf("Expected 409 before rekey, got %d", rec.Code)
	}

	// Perform rekey using the actual SubmitRekey repo method (the handler would call this)
	wrappedDEK := base64.StdEncoding.EncodeToString(make([]byte, 256))
	if err := suite.encryptedSecretRepo.SubmitRekey(ctx, secret.ID, admin.ID, member.ID, wrappedDEK); err != nil {
		t.Fatalf("SubmitRekey failed: %v", err)
	}

	// Second request: should now succeed
	httpReq2 := httptest.NewRequest("GET", "/api/v1/groups/"+groupID+"/signal-groups/"+sg.ID+"/secret", nil)
	q2 := httpReq2.URL.Query()
	q2.Set("id", sg.ID)
	httpReq2.URL.RawQuery = q2.Encode()
	ctx2 := middleware.ContextWithUser(httpReq2.Context(), claims)
	httpReq2 = httpReq2.WithContext(ctx2)

	rec2 := httptest.NewRecorder()
	suite.handler.GetSignalGroupSecret(rec2, httpReq2)

	if rec2.Code != http.StatusOK {
		t.Errorf("Expected 200 after rekey, got %d: %s", rec2.Code, rec2.Body.String())
	}

	var result models.EncryptedSecretResponse
	_ = json.NewDecoder(rec2.Body).Decode(&result)
	if result.WrappedDEK != wrappedDEK {
		t.Errorf("Expected wrapped DEK %s after rekey, got %s", wrappedDEK, result.WrappedDEK)
	}
}

func TestGroupHandler_CreateResource_RejectsURLWithProblems(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_url_admin", models.TierVouched, false)
	admin.VouchVerified = true
	region := suite.createTestRegion("GrpResURLRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource URL Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(admin)
	badURLs := []string{
		"javascript:alert(document.cookie)",
		"data:text/html,<script>alert(1)</script>",
		"  javascript:alert(1)",
		"vbscript:msgbox(1)",
		"notaurl",
		"/relative/path",
		"https://example.com/path with spaces",
		"https://example.com/path\twith\ttabs",
		`https://example.com/path"with"quotes`,
	}
	for _, badURL := range badURLs {
		body := models.CreateResourceRequest{
			Title:      "Bad Resource",
			URL:        badURL,
			AccessTier: "member",
		}
		bodyBytes, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/resources?id="+group.ID, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

		rec := httptest.NewRecorder()
		suite.handler.CreateResource(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("URL %q: expected 400, got %d: %s", badURL, rec.Code, rec.Body.String())
		}

		var errResp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&errResp)
		if code, ok := errResp["error"].(string); !ok || code != "invalid_url" {
			t.Errorf("URL %q: expected error code 'invalid_url', got %v", badURL, errResp["error"])
		}
	}

	validURLs := []string{
		"https://example.com/help",
		"http://example.com/path",
		"https://example.com:8443/secure/path",
		"https://subdomain.example.com/path?query=value",
	}
	for _, validURL := range validURLs {
		body := models.CreateResourceRequest{
			Title:      "Good Resource",
			URL:        validURL,
			AccessTier: "member",
		}
		bodyBytes, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/resources?id="+group.ID, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

		rec := httptest.NewRecorder()
		suite.handler.CreateResource(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("valid URL %q: expected 201, got %d: %s", validURL, rec.Code, rec.Body.String())
		}
	}
}

func TestGroupHandler_CreateSignalGroup_InvalidInviteLink(t *testing.T) {
	suite := setupGroupTestSuite(t)

	user := suite.createTestUser("grpsg_invite_link_test", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGInviteLinkRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	claims := suite.claimsForUser(user)

	badInviteLinks := []string{
		"http://signal.group/#invitelink123",
		"https://example.com/#invitelink123",
		"https://signal.invalid/#invitelink123",
		"javascript:alert(1)",
		"data:text/html,<script>alert(1)</script>",
		"https://signal.group/#link with spaces",
		`https://signal.group/#link"with"quotes`,
		"https://signal.group",
		"https://signal.me/path",
	}

	for _, badLink := range badInviteLinks {
		body := models.CreateGroupSignalGroupRequest{
			GroupName:  "Test Chat",
			AccessTier: "open",
			InviteLink: &badLink,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		q := req.URL.Query()
		q.Set("id", groupID)
		req.URL.RawQuery = q.Encode()
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

		rec := httptest.NewRecorder()
		suite.handler.CreateSignalGroup(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("invite link %q: expected 400, got %d: %s", badLink, rec.Code, rec.Body.String())
		}

		var errResp map[string]interface{}
		_ = json.NewDecoder(rec.Body).Decode(&errResp)
		if code, ok := errResp["error"].(string); !ok || code != "invalid_invite_link" {
			t.Errorf("invite link %q: expected error code 'invalid_invite_link', got %v", badLink, errResp["error"])
		}
	}

	validInviteLinks := []string{
		"https://signal.group/#invitelink123",
		"https://signal.me/#invitelink456",
		"https://signal.group/#",
		"https://signal.me/#key123",
	}

	for i, validLink := range validInviteLinks {
		body := models.CreateGroupSignalGroupRequest{
			GroupName:  "Test Chat " + strconv.Itoa(i),
			AccessTier: "open",
			InviteLink: &validLink,
		}
		bodyBytes, _ := json.Marshal(body)

		req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		q := req.URL.Query()
		q.Set("id", groupID)
		req.URL.RawQuery = q.Encode()
		req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))

		rec := httptest.NewRecorder()
		suite.handler.CreateSignalGroup(rec, req)

		if rec.Code != http.StatusCreated {
			t.Errorf("valid invite link %q: expected 201, got %d: %s", validLink, rec.Code, rec.Body.String())
		}
	}
}

func TestGroupHandler_CreateSignalGroup_ResidentIneligibleRecipientRejected(t *testing.T) {
	suite := setupGroupTestSuite(t)

	// The admin is not postcard-verified, so they are not an eligible Resident recipient.
	user := suite.createTestUser("grpsg_res_inelig", models.TierVouched, false)
	user.VouchVerified = true
	region := suite.createTestRegion("GrpSGResidentIneligRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, user.ID, region.ID, true)

	groupID := suite.createActiveGroupForSignalTests(user, region)
	defer suite.cleanup([]string{user.ID}, []string{region.ID}, []string{groupID})

	payload := "encrypted_payload_data"
	iv := "encryption_iv_data"
	body := models.CreateGroupSignalGroupRequest{
		GroupName:        "Resident Chat",
		AccessTier:       "resident",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys:      []models.WrappedKeyEntry{{UserID: user.ID, WrappedDEK: generateTestWrappedDEK()}},
	}
	bodyBytes, _ := json.Marshal(body)

	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(user)))

	rec := httptest.NewRecorder()
	suite.handler.CreateSignalGroup(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("Expected 400 for ineligible Resident recipient, got %d: %s", rec.Code, rec.Body.String())
	}

	var count int
	if err := suite.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM signal_groups WHERE owner_group_id = ?", groupID).Scan(&count); err != nil {
		t.Fatalf("count signal groups: %v", err)
	}
	if count != 0 {
		t.Errorf("Expected nothing stored, found %d signal groups", count)
	}
}

func TestGroupHandler_CreateSignalGroup_IneligibleRecipientRejectedForEveryRestrictedTier(t *testing.T) {
	for _, tier := range []string{"trusted", "admin_only"} {
		t.Run(tier, func(t *testing.T) {
			suite := setupGroupTestSuite(t)

			admin := suite.createTestUser("grpsg_inelig_adm_"+tier, models.TierVouched, false)
			admin.VouchVerified = true
			plain := suite.createTestUser("grpsg_inelig_plain_"+tier, models.TierVouched, false)
			region := suite.createTestRegion("GrpSGIneligRegion_"+tier, models.RegionTypeCity, nil)

			ctx := context.Background()
			_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)

			groupID := suite.createActiveGroupForSignalTests(admin, region)
			defer suite.cleanup([]string{admin.ID, plain.ID}, []string{region.ID}, []string{groupID})
			if err := suite.groupRepo.AddMember(ctx, groupID, plain.ID, false, false); err != nil {
				t.Fatalf("AddMember failed: %v", err)
			}

			payload := "encrypted_payload_data"
			iv := "encryption_iv_data"
			body := models.CreateGroupSignalGroupRequest{
				GroupName:        "Restricted Chat",
				AccessTier:       tier,
				EncryptedPayload: &payload,
				EncryptionIV:     &iv,
				WrappedKeys: []models.WrappedKeyEntry{
					{UserID: admin.ID, WrappedDEK: generateTestWrappedDEK()},
					{UserID: plain.ID, WrappedDEK: generateTestWrappedDEK()},
				},
			}
			bodyBytes, _ := json.Marshal(body)

			req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
			req.Header.Set("Content-Type", "application/json")
			q := req.URL.Query()
			q.Set("id", groupID)
			req.URL.RawQuery = q.Encode()
			req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(admin)))

			rec := httptest.NewRecorder()
			suite.handler.CreateSignalGroup(rec, req)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("Expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
			var errResp map[string]interface{}
			_ = json.NewDecoder(rec.Body).Decode(&errResp)
			if errResp["error"] != "invalid_recipient" {
				t.Errorf("Expected invalid_recipient, got %v", errResp["error"])
			}
		})
	}
}

func TestGroupHandler_NonMemberVerifiedResident_SeesNoRestrictedItems(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpres_nmres_admin", models.TierVouched, false)
	admin.VouchVerified = true
	resident := suite.createTestUser("grpres_nmres_resident", models.TierVouched, false)
	region := suite.createTestRegion("GrpNMResidentRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, true)
	// The resident is postcard-verified and verified in the group's region, but is not a group member.
	_ = suite.regionRepo.AddUserToRegion(ctx, resident.ID, region.ID, false)
	if _, err := suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE WHERE id = ?", resident.ID); err != nil {
		t.Fatalf("Failed to mark resident postcard verified: %v", err)
	}
	resident.PostcardVerified = true

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "NM Resident Group",
		Visibility: "listed",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	if _, err := suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed', graduated_at = NOW() WHERE id = ?", group.ID); err != nil {
		t.Fatalf("Failed to activate group: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, resident.ID}, []string{region.ID}, []string{group.ID})

	if _, err := suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "Resident Resource", URL: "https://resident.example.com", AccessTier: "resident",
	}); err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}
	if _, err := suite.groupRepo.CreateResource(ctx, group.ID, admin.ID, &models.CreateResourceRequest{
		Title: "Member Resource", URL: "https://member.example.com", AccessTier: "member",
	}); err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}
	for name, tier := range map[string]models.AccessTier{"NM Resident Chat": models.AccessTierResident, "NM Open Chat": models.AccessTierOpen} {
		sg := &models.SignalGroup{OwnerGroupID: &group.ID, GroupName: name, AccessTier: tier, CreatedBy: &admin.ID}
		if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("Failed to create signal group: %v", err)
		}
	}

	newReq := func(path string) *http.Request {
		req := httptest.NewRequest("GET", path, nil)
		q := req.URL.Query()
		q.Set("id", group.ID)
		req.URL.RawQuery = q.Encode()
		return req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(resident)))
	}

	rec := httptest.NewRecorder()
	suite.handler.ListResources(rec, newReq("/api/v1/groups/"+group.ID+"/resources"))
	if rec.Code != http.StatusOK {
		t.Fatalf("ListResources expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resResp map[string][]models.GroupResource
	_ = json.NewDecoder(rec.Body).Decode(&resResp)
	if len(resResp["resources"]) != 0 {
		t.Errorf("Expected no resources for a non-member resident, got %+v", resResp["resources"])
	}

	rec = httptest.NewRecorder()
	suite.handler.ListSignalGroups(rec, newReq("/api/v1/groups/"+group.ID+"/signal-groups"))
	if rec.Code != http.StatusOK {
		t.Fatalf("ListSignalGroups expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	var sgResp map[string]interface{}
	_ = json.Unmarshal([]byte(body), &sgResp)
	sgs, ok := sgResp["signal_groups"].([]interface{})
	if !ok {
		t.Fatalf("Expected signal_groups array, got %v", sgResp)
	}
	if len(sgs) != 1 {
		t.Fatalf("Expected only the open chat for a non-member resident, got %d chats", len(sgs))
	}
	if strings.Contains(body, "NM Resident Chat") || !strings.Contains(body, "NM Open Chat") {
		t.Errorf("Resident chat must be hidden and open chat visible: %s", body)
	}

	// A resident who is a member of the group still sees the Resident resource.
	member := suite.createTestUser("grpres_nmres_member", models.TierVouched, false)
	defer suite.cleanup([]string{member.ID}, nil, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, member.ID, region.ID, false)
	if _, err := suite.db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE WHERE id = ?", member.ID); err != nil {
		t.Fatalf("Failed to mark member postcard verified: %v", err)
	}
	member.PostcardVerified = true
	if _, err := suite.db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (UUID(), ?, ?, FALSE)", group.ID, member.ID); err != nil {
		t.Fatalf("Failed to add member: %v", err)
	}
	req := httptest.NewRequest("GET", "/api/v1/groups/"+group.ID+"/resources", nil)
	q := req.URL.Query()
	q.Set("id", group.ID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(member)))
	rec = httptest.NewRecorder()
	suite.handler.ListResources(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ListResources for a resident member expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Resident Resource") {
		t.Errorf("A resident member must see the Resident resource: %s", rec.Body.String())
	}
}

// pv3NewGroup creates a group in region owned by owner. When listed, the group is
// made active and listed (Create always stores an unlisted group).
func pv3NewGroup(t *testing.T, suite *GroupTestSuite, name string, regionID, ownerID string, listed bool) *models.Group {
	t.Helper()
	ctx := context.Background()
	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       name,
		Visibility: "unlisted",
		RegionIDs:  []string{regionID},
	}, ownerID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	if listed {
		if _, err := suite.db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group.ID); err != nil {
			t.Fatalf("make group listed failed: %v", err)
		}
	}
	return group
}

// pv3AddTierResources creates the five tier resources in the group.
func pv3AddTierResources(t *testing.T, suite *GroupTestSuite, groupID, creatorID string) {
	t.Helper()
	tiers := []struct{ title, tier string }{
		{"open", "open"}, {"resident", "resident"}, {"member", "member"},
		{"trusted", "trusted"}, {"admin_only", "admin_only"},
	}
	for _, tr := range tiers {
		if _, err := suite.groupRepo.CreateResource(context.Background(), groupID, creatorID, &models.CreateResourceRequest{
			Title: tr.title, URL: "https://" + tr.title + ".example.com", AccessTier: tr.tier,
		}); err != nil {
			t.Fatalf("CreateResource %s failed: %v", tr.title, err)
		}
	}
}

// pv3ListTitles calls ListResources and returns the status, sorted titles and recorder.
func pv3ListTitles(suite *GroupTestSuite, caller *models.User, groupID string) (int, []string, *httptest.ResponseRecorder) {
	req := httptest.NewRequest("GET", "/resources?id="+groupID, nil)
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(caller)))
	rec := httptest.NewRecorder()
	suite.handler.ListResources(rec, req)
	var response map[string][]models.GroupResource
	_ = json.Unmarshal(rec.Body.Bytes(), &response)
	titles := []string{}
	for _, res := range response["resources"] {
		titles = append(titles, res.Title)
	}
	sort.Strings(titles)
	return rec.Code, titles, rec
}

func pv3ExpectList(t *testing.T, label string, suite *GroupTestSuite, caller *models.User, groupID string, want ...string) {
	t.Helper()
	code, titles, rec := pv3ListTitles(suite, caller, groupID)
	if code != http.StatusOK {
		t.Errorf("%s: expected 200, got %d: %s", label, code, rec.Body.String())
		return
	}
	sort.Strings(want)
	if strings.Join(titles, ",") != strings.Join(want, ",") {
		t.Errorf("%s: expected resources %v, got %v", label, want, titles)
	}
}

// pv3CheckError decodes an ErrorResponse and checks status, error and message.
func pv3CheckError(t *testing.T, label string, rec *httptest.ResponseRecorder, status int, errCode, message string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("%s: expected %d, got %d: %s", label, status, rec.Code, rec.Body.String())
	}
	var er ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &er); err != nil {
		t.Errorf("%s: body does not decode: %v", label, err)
		return
	}
	if er.Error != errCode || er.Message != message {
		t.Errorf("%s: expected error %q message %q, got %q %q", label, errCode, message, er.Error, er.Message)
	}
}

func pv3Update(suite *GroupTestSuite, caller *models.User, groupID, resourceID string, body map[string]string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("PUT", "/resources?id="+groupID+"&rid="+resourceID, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(caller)))
	rec := httptest.NewRecorder()
	suite.handler.UpdateResource(rec, req)
	return rec
}

// pv3CheckUnchanged reads the resource back and compares it with the original.
func pv3CheckUnchanged(t *testing.T, label string, suite *GroupTestSuite, orig *models.GroupResource) {
	t.Helper()
	got, err := suite.groupRepo.GetResource(context.Background(), orig.ID)
	if err != nil {
		t.Errorf("%s: GetResource failed: %v", label, err)
		return
	}
	if got.Title != orig.Title || got.URL != orig.URL || got.AccessTier != orig.AccessTier {
		t.Errorf("%s: resource changed: title %q url %q tier %q", label, got.Title, got.URL, got.AccessTier)
	}
	if got.Description == nil || orig.Description == nil {
		t.Errorf("%s: description is nil", label)
	} else if *got.Description != *orig.Description {
		t.Errorf("%s: description changed to %q", label, *got.Description)
	}
}

// pv3UpdateGroup is a group with an Admins-only and an Open resource.
type pv3UpdateGroup struct {
	group     *models.Group
	adminOnly *models.GroupResource
	open      *models.GroupResource
}

func pv3NewUpdateGroup(t *testing.T, suite *GroupTestSuite, name, regionID string, owner, openCreator *models.User, listed bool) pv3UpdateGroup {
	t.Helper()
	ctx := context.Background()
	group := pv3NewGroup(t, suite, name, regionID, owner.ID, listed)
	adminOnly, err := suite.groupRepo.CreateResource(ctx, group.ID, owner.ID, &models.CreateResourceRequest{
		Title: name + " admin res", URL: "https://adminres.example.com/" + group.ID, Description: name + " admin desc", AccessTier: "admin_only",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}
	open, err := suite.groupRepo.CreateResource(ctx, group.ID, openCreator.ID, &models.CreateResourceRequest{
		Title: name + " open res", URL: "https://openres.example.com/" + group.ID, Description: name + " open desc", AccessTier: "open",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}
	return pv3UpdateGroup{group: group, adminOnly: adminOnly, open: open}
}

// pv3ForbiddenRound sends the eight forbidden PUTs to each group.
func pv3ForbiddenRound(t *testing.T, suite *GroupTestSuite, caller *models.User, groups []pv3UpdateGroup) {
	t.Helper()
	for _, g := range groups {
		for _, res := range []*models.GroupResource{g.adminOnly, g.open} {
			tier := "member"
			if res.AccessTier == models.AccessTierAdminOnly {
				tier = "open"
			}
			bodies := []map[string]string{
				{"title": "Changed title"},
				{"url": "https://example.com/changed"},
				{"description": "Changed description"},
				{"access_tier": tier},
			}
			for _, body := range bodies {
				label := fmt.Sprintf("group %s resource %s body %v", g.group.ID, res.ID, body)
				rec := pv3Update(suite, caller, g.group.ID, res.ID, body)
				pv3CheckError(t, label, rec, http.StatusForbidden, "forbidden", "You must be an admin of this group")
				pv3CheckUnchanged(t, label, suite, res)
			}
		}
	}
}

func TestGroupHandler_ListResources_SuperuserNonMember(t *testing.T) {
	suite := setupGroupTestSuite(t)
	owner := suite.createTestUser("pv3_ls_nm_owner", models.TierVouched, false)
	superuser := suite.createTestUser("pv3_ls_nm_super", models.TierVouched, true)
	region := suite.createTestRegion("Pv3LsNmRegion", models.RegionTypeCity, nil)
	ctx := context.Background()
	if err := suite.regionRepo.AddUserToRegion(ctx, owner.ID, region.ID, false); err != nil {
		t.Fatalf("add owner to region: %v", err)
	}

	unlisted := pv3NewGroup(t, suite, "Pv3 Ls Nm Unlisted", region.ID, owner.ID, false)
	listed := pv3NewGroup(t, suite, "Pv3 Ls Nm Listed", region.ID, owner.ID, true)
	defer suite.cleanup([]string{owner.ID, superuser.ID}, []string{region.ID}, []string{unlisted.ID, listed.ID})
	pv3AddTierResources(t, suite, unlisted.ID, owner.ID)
	pv3AddTierResources(t, suite, listed.ID, owner.ID)

	pv3ExpectList(t, "unlisted", suite, superuser, unlisted.ID, "open")
	pv3ExpectList(t, "listed", suite, superuser, listed.ID, "open")
}

func TestGroupHandler_ListResources_SuperuserVerifiedResident(t *testing.T) {
	suite := setupGroupTestSuite(t)
	owner := suite.createTestUser("pv3_ls_vr_owner", models.TierVouched, false)
	superuser := suite.createTestUser("pv3_ls_vr_super", models.TierVouched, true)
	childSuper := suite.createTestUser("pv3_ls_vr_childsuper", models.TierVouched, true)
	ordinary := suite.createTestUser("pv3_ls_vr_user", models.TierVouched, false)
	region := suite.createTestRegion("Pv3LsVrRegion", models.RegionTypeCity, nil)
	childRegion := suite.createTestRegion("Pv3LsVrChildRegion", models.RegionTypeNeighborhood, &region.ID)
	ctx := context.Background()
	if err := suite.regionRepo.AddUserToRegion(ctx, owner.ID, region.ID, false); err != nil {
		t.Fatalf("add owner to region: %v", err)
	}

	group := pv3NewGroup(t, suite, "Pv3 Ls Vr Group", region.ID, owner.ID, false)
	defer suite.cleanup([]string{owner.ID, superuser.ID, childSuper.ID, ordinary.ID}, []string{childRegion.ID, region.ID}, []string{group.ID})
	pv3AddTierResources(t, suite, group.ID, owner.ID)

	// 1. Pending membership does not count.
	if _, err := suite.regionRepo.AddUserToRegionPending(ctx, superuser.ID, region.ID); err != nil {
		t.Fatalf("AddUserToRegionPending failed: %v", err)
	}
	pv3ExpectList(t, "pending", suite, superuser, group.ID, "open")

	// 2. Verified membership.
	if err := suite.regionRepo.UpgradeUserRegionToVerified(ctx, superuser.ID, region.ID, false); err != nil {
		t.Fatalf("UpgradeUserRegionToVerified failed: %v", err)
	}
	pv3ExpectList(t, "verified", suite, superuser, group.ID, "open")

	// 3. Child region membership.
	if err := suite.regionRepo.AddUserToRegion(ctx, childSuper.ID, childRegion.ID, false); err != nil {
		t.Fatalf("AddUserToRegion child failed: %v", err)
	}
	pv3ExpectList(t, "child region", suite, childSuper, group.ID, "open")

	// 4. An ordinary non-member of an unlisted group gets 404.
	if err := suite.regionRepo.AddUserToRegion(ctx, ordinary.ID, region.ID, false); err != nil {
		t.Fatalf("AddUserToRegion ordinary failed: %v", err)
	}
	code, titles, rec := pv3ListTitles(suite, ordinary, group.ID)
	pv3CheckError(t, "ordinary user", rec, http.StatusNotFound, "not_found", "Group not found")
	if code == http.StatusOK || len(titles) != 0 {
		t.Errorf("ordinary user: expected no resources, got %v", titles)
	}
}

func pv3MemberListTest(t *testing.T, prefix string, makeTrusted, makeAdmin bool, want ...string) {
	suite := setupGroupTestSuite(t)
	owner := suite.createTestUser(prefix+"_owner", models.TierVouched, false)
	superuser := suite.createTestUser(prefix+"_super", models.TierVouched, true)
	region := suite.createTestRegion("Region_"+prefix, models.RegionTypeCity, nil)
	ctx := context.Background()
	if err := suite.regionRepo.AddUserToRegion(ctx, owner.ID, region.ID, false); err != nil {
		t.Fatalf("add owner to region: %v", err)
	}

	group := pv3NewGroup(t, suite, "Group "+prefix, region.ID, owner.ID, false)
	defer suite.cleanup([]string{owner.ID, superuser.ID}, []string{region.ID}, []string{group.ID})
	pv3AddTierResources(t, suite, group.ID, owner.ID)

	if err := suite.groupRepo.AddMember(ctx, group.ID, superuser.ID, makeAdmin, false); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
	if makeTrusted {
		if _, err := suite.db.ExecContext(ctx, "UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?", group.ID, superuser.ID); err != nil {
			t.Fatalf("set trusted failed: %v", err)
		}
	}
	pv3ExpectList(t, prefix, suite, superuser, group.ID, want...)
}

func TestGroupHandler_ListResources_SuperuserMember(t *testing.T) {
	pv3MemberListTest(t, "pv3_ls_mem", false, false, "open")
}

func TestGroupHandler_ListResources_SuperuserTrustedMember(t *testing.T) {
	pv3MemberListTest(t, "pv3_ls_trust", true, false, "open")
}

func TestGroupHandler_ListResources_SuperuserGroupAdmin(t *testing.T) {
	pv3MemberListTest(t, "pv3_ls_adm", false, true, "open")
}

func TestGroupHandler_UpdateResource_SuperuserNonMemberForbidden(t *testing.T) {
	suite := setupGroupTestSuite(t)
	owner := suite.createTestUser("pv3_up_nm_owner", models.TierVouched, false)
	superuser := suite.createTestUser("pv3_up_nm_super", models.TierVouched, true)
	region := suite.createTestRegion("Pv3UpNmRegion", models.RegionTypeCity, nil)
	if err := suite.regionRepo.AddUserToRegion(context.Background(), owner.ID, region.ID, false); err != nil {
		t.Fatalf("add owner to region: %v", err)
	}

	g1 := pv3NewUpdateGroup(t, suite, "Pv3UpNmOne", region.ID, owner, superuser, false)
	g2 := pv3NewUpdateGroup(t, suite, "Pv3UpNmTwo", region.ID, owner, superuser, true)
	defer suite.cleanup([]string{owner.ID, superuser.ID}, []string{region.ID}, []string{g1.group.ID, g2.group.ID})

	pv3ForbiddenRound(t, suite, superuser, []pv3UpdateGroup{g1, g2})
}

func TestGroupHandler_UpdateResource_SuperuserMemberNotAdminForbidden(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()
	owner := suite.createTestUser("pv3_up_mem_owner", models.TierVouched, false)
	superuser := suite.createTestUser("pv3_up_mem_super", models.TierVouched, true)
	region := suite.createTestRegion("Pv3UpMemRegion", models.RegionTypeCity, nil)
	if err := suite.regionRepo.AddUserToRegion(ctx, owner.ID, region.ID, false); err != nil {
		t.Fatalf("add owner to region: %v", err)
	}

	g1 := pv3NewUpdateGroup(t, suite, "Pv3UpMemOne", region.ID, owner, superuser, false)
	g2 := pv3NewUpdateGroup(t, suite, "Pv3UpMemTwo", region.ID, owner, superuser, true)
	defer suite.cleanup([]string{owner.ID, superuser.ID}, []string{region.ID}, []string{g1.group.ID, g2.group.ID})

	for _, g := range []pv3UpdateGroup{g1, g2} {
		if err := suite.groupRepo.AddMember(ctx, g.group.ID, superuser.ID, false, false); err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}
	}
	pv3ForbiddenRound(t, suite, superuser, []pv3UpdateGroup{g1, g2})

	for _, g := range []pv3UpdateGroup{g1, g2} {
		if _, err := suite.db.ExecContext(ctx, "UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?", g.group.ID, superuser.ID); err != nil {
			t.Fatalf("set trusted failed: %v", err)
		}
	}
	pv3ForbiddenRound(t, suite, superuser, []pv3UpdateGroup{g1, g2})
}

func TestGroupHandler_UpdateResource_SuperuserGroupAdminAllowed(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()
	owner := suite.createTestUser("pv3_up_adm_owner", models.TierVouched, false)
	superuser := suite.createTestUser("pv3_up_adm_super", models.TierVouched, true)
	region := suite.createTestRegion("Pv3UpAdmRegion", models.RegionTypeCity, nil)
	if err := suite.regionRepo.AddUserToRegion(ctx, owner.ID, region.ID, false); err != nil {
		t.Fatalf("add owner to region: %v", err)
	}

	g1 := pv3NewUpdateGroup(t, suite, "Pv3UpAdmOne", region.ID, owner, owner, false)
	g2 := pv3NewUpdateGroup(t, suite, "Pv3UpAdmTwo", region.ID, owner, owner, false)
	defer suite.cleanup([]string{owner.ID, superuser.ID}, []string{region.ID}, []string{g1.group.ID, g2.group.ID})

	if err := suite.groupRepo.AddMember(ctx, g1.group.ID, superuser.ID, true, false); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	// 1. Allowed: a superuser who is a group admin can still edit.
	body, _ := json.Marshal(map[string]string{
		"title": "New title", "url": "https://example.com/new", "description": "New description", "access_tier": "member",
	})
	req := httptest.NewRequest("PUT", "/resources?id="+g1.group.ID+"&rid="+g1.adminOnly.ID, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(superuser)))
	rec := httptest.NewRecorder()
	suite.handler.UpdateResource(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed update: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got, getErr := suite.groupRepo.GetResource(ctx, g1.adminOnly.ID)
	if getErr != nil {
		t.Fatalf("GetResource failed: %v", getErr)
	}
	if got.Title != "New title" || got.URL != "https://example.com/new" || got.AccessTier != models.AccessTierMember ||
		got.Description == nil || *got.Description != "New description" {
		t.Errorf("allowed update: stored values not updated: %+v", got)
	}

	// 2. Admin of a different group only.
	rec = pv3Update(suite, superuser, g2.group.ID, g2.open.ID, map[string]string{"title": "Changed title"})
	pv3CheckError(t, "other group", rec, http.StatusForbidden, "forbidden", "You must be an admin of this group")
	pv3CheckUnchanged(t, "other group", suite, g2.open)

	second, err := suite.groupRepo.CreateResource(ctx, g2.group.ID, owner.ID, &models.CreateResourceRequest{
		Title: "Pv3UpAdmTwo second open", URL: "https://second.example.com", Description: "second desc", AccessTier: "open",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}

	// 3. Resource belongs to a different group.
	rec = pv3Update(suite, superuser, g1.group.ID, second.ID, map[string]string{"title": "Changed title"})
	pv3CheckError(t, "mismatched group", rec, http.StatusNotFound, "not_found", "Resource not found")
	pv3CheckUnchanged(t, "mismatched group", suite, second)
}

// TestGroupHandler_CreateInvitationAndLink_BannedSenderForbidden bans a member and
// an admin without removing their membership (BlockUser), then checks that creating
// an invitation or an invite link as either one is refused with 403 forbidden.
func TestGroupHandler_CreateInvitationAndLink_BannedSenderForbidden(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser("grp_ban_send_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser("grp_ban_send_member", models.TierVouched, false)
	member.VouchVerified = true
	target := suite.createTestUser("grp_ban_send_target", models.TierVouched, false)
	target.VouchVerified = true
	region := suite.createTestRegion("GrpBanSendRegion", models.RegionTypeCity, nil)
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Banned Sender Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, member.ID, target.ID}, []string{region.ID}, []string{group.ID})
	_ = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)

	for _, u := range []*models.User{member, admin} {
		if err := suite.groupRepo.BlockUser(ctx, group.ID, u.ID, nil, nil); err != nil {
			t.Fatalf("BlockUser failed: %v", err)
		}
	}

	do := func(call func(http.ResponseWriter, *http.Request), path string, body []byte, u *models.User) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		q := req.URL.Query()
		q.Set("id", group.ID)
		req.URL.RawQuery = q.Encode()
		req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(u)))
		rec := httptest.NewRecorder()
		call(rec, req)
		return rec
	}

	targetID := target.ID
	invBody, _ := json.Marshal(models.CreateGroupInvitationRequest{UserID: &targetID})
	for _, u := range []*models.User{member, admin} {
		rec := do(suite.handler.CreateInvitation, "/groups/"+group.ID+"/invitations", invBody, u)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden") {
			t.Errorf("%s invitation: expected 403 forbidden, got %d: %s", u.Username, rec.Code, rec.Body.String())
		}
	}
	for _, u := range []*models.User{member, admin} {
		rec := do(suite.handler.CreateInviteLink, "/groups/"+group.ID+"/invite-links", nil, u)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden") {
			t.Errorf("%s link: expected 403 forbidden, got %d: %s", u.Username, rec.Code, rec.Body.String())
		}
	}
}

// --- Join paths: bans and cancelled invitations ---

func TestGroupHandler_JoinViaLink_BannedUserForbidden(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpjoin_ban_admin", models.TierVouched, false)
	admin.VouchVerified = true
	joiner := suite.createTestUser("grpjoin_ban_joiner", models.TierVouched, false)
	region := suite.createTestRegion("GrpJoinBanRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Ban Join Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	link, err := suite.groupRepo.CreateInviteLink(ctx, group.ID, admin.ID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("Failed to create invite link: %v", err)
	}
	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, joiner.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}
	if err := suite.groupRepo.BlockUser(ctx, group.ID, joiner.ID, &admin.ID, nil); err != nil {
		t.Fatalf("Failed to ban: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, joiner.ID}, []string{region.ID}, []string{group.ID})

	claims := suite.claimsForUser(joiner)
	reqBody, _ := json.Marshal(map[string]string{"token": link.Token})
	req := httptest.NewRequest("POST", "/groups/join", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
	rec := httptest.NewRecorder()
	suite.handler.JoinViaLink(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "blocked") {
		t.Errorf("link join: expected 403 blocked, got %d: %s", rec.Code, rec.Body.String())
	}

	body, _ := json.Marshal(models.RespondToGroupInvitationRequest{Accept: boolPtr(true)})
	req = httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), claims))
	rec = httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "blocked") {
		t.Errorf("accept: expected 403 blocked, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_RespondToInvitation_CancelledNotFound(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpresp_cancel_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grpresp_cancel_invitee", models.TierVouched, false)
	region := suite.createTestRegion("GrpRespCancelRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Cancelled Invite Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}
	if _, err := suite.db.ExecContext(ctx, "UPDATE group_invitations SET status = 'cancelled' WHERE id = ?", invitation.ID); err != nil {
		t.Fatalf("Failed to cancel invitation: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	body, _ := json.Marshal(models.RespondToGroupInvitationRequest{Accept: boolPtr(true)})
	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(invitee)))
	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") {
		t.Errorf("expected 404 not_found, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGroupHandler_RespondToInvitation_CancelledByBanNotFound(t *testing.T) {
	suite := setupGroupTestSuite(t)

	admin := suite.createTestUser("grpresp_banc_admin", models.TierVouched, false)
	admin.VouchVerified = true
	invitee := suite.createTestUser("grpresp_banc_invitee", models.TierVouched, false)
	region := suite.createTestRegion("GrpRespBanCancelRegion", models.RegionTypeCity, nil)

	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, admin.ID, region.ID, false)
	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name: "Ban Cancelled Invite Group", Visibility: "unlisted", RegionIDs: []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	invitation, err := suite.groupRepo.CreateInvitation(ctx, group.ID, invitee.ID, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create invitation: %v", err)
	}
	if err := suite.groupRepo.BlockAndRemoveMember(ctx, group.ID, invitee.ID, &admin.ID, nil); err != nil {
		t.Fatalf("Failed to ban: %v", err)
	}
	defer suite.cleanup([]string{admin.ID, invitee.ID}, []string{region.ID}, []string{group.ID})

	body, _ := json.Marshal(models.RespondToGroupInvitationRequest{Accept: boolPtr(true)})
	req := httptest.NewRequest("POST", "/groups/invitations/"+invitation.ID+"/respond", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", invitation.ID)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), suite.claimsForUser(invitee)))
	rec := httptest.NewRecorder()
	suite.handler.RespondToInvitation(rec, req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") {
		t.Errorf("expected 404 not_found, got %d: %s", rec.Code, rec.Body.String())
	}
}
