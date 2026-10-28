package tests

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/audit"
	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/mocks"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func testNow() time.Time {
	return time.Now().UTC()
}

// TestIntegrationAuditRegionsDetectsMisparentedCity tests that the audit logic detects cities mis-parented across states
// with real geometries using point-on-surface containment checks
func TestIntegrationAuditRegionsDetectsMisparentedCity(t *testing.T) {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping audit regions test")
	}

	ctx := context.Background()

	// Connect to test database
	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     getIntEnvOrDefault("TEST_DB_PORT", 3306),
		User:     getEnvOrDefault("TEST_DB_USER", "test"),
		Password: getEnvOrDefault("TEST_DB_PASSWORD", "testpassword"),
		Name:     getEnvOrDefault("TEST_DB_NAME", "communityrapidresponse_test"),
		Charset:  "utf8mb4",
	}

	db, err := database.New(cfg)
	if err != nil {
		t.Fatalf("Failed to connect to test database: %v", err)
	}
	defer db.Close()

	// Create test regions - geometry will be set via the CreateWithOptionalGeometry method
	stateCA := &models.GeographicRegion{
		Name:       "California",
		RegionType: models.RegionTypeState,
		CreatedAt:  testNow(),
	}

	stateOR := &models.GeographicRegion{
		Name:       "Oregon",
		RegionType: models.RegionTypeState,
		CreatedAt:  testNow(),
	}

	// Insert state regions first
	regionRepo := database.NewRegionRepository(db)

	stateCAGeo := `{"type": "Polygon", "coordinates": [[[-125, 32], [-114, 32], [-114, 42], [-125, 42], [-125, 32]]]}`
	stateORGeo := `{"type": "Polygon", "coordinates": [[[-124, 42], [-116, 42], [-116, 46], [-124, 46], [-124, 42]]]}`

	err = regionRepo.CreateWithOptionalGeometry(ctx, stateCA, stateCAGeo)
	if err != nil {
		t.Fatalf("Failed to insert state CA: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", stateCA.ID)
	})

	err = regionRepo.CreateWithOptionalGeometry(ctx, stateOR, stateORGeo)
	if err != nil {
		t.Fatalf("Failed to insert state OR: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", stateOR.ID)
	})

	// Create county regions with correct parent references
	countyOrangeCA := &models.GeographicRegion{
		Name:           "Orange County",
		RegionType:     models.RegionTypeCounty,
		ParentRegionID: &stateCA.ID,
		CreatedAt:      testNow(),
	}

	countyOrangeOR := &models.GeographicRegion{
		Name:           "Orange County",
		RegionType:     models.RegionTypeCounty,
		ParentRegionID: &stateOR.ID,
		CreatedAt:      testNow(),
	}

	countyOrangeCAGeo := `{"type": "Polygon", "coordinates": [[[-118.5, 33], [-117, 33], [-117, 34.5], [-118.5, 34.5], [-118.5, 33]]]}`
	countyOrangeORGeo := `{"type": "Polygon", "coordinates": [[[-123, 44], [-122, 44], [-122, 45], [-123, 45], [-123, 44]]]}`

	err = regionRepo.CreateWithOptionalGeometry(ctx, countyOrangeCA, countyOrangeCAGeo)
	if err != nil {
		t.Fatalf("Failed to insert county Orange CA: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", countyOrangeCA.ID)
	})

	err = regionRepo.CreateWithOptionalGeometry(ctx, countyOrangeOR, countyOrangeORGeo)
	if err != nil {
		t.Fatalf("Failed to insert county Orange OR: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", countyOrangeOR.ID)
	})

	// Create city regions with correct parent references
	cityLACorrect := &models.GeographicRegion{
		Name:           "Los Angeles, California",
		RegionType:     models.RegionTypeCity,
		ParentRegionID: &countyOrangeCA.ID,
		CreatedAt:      testNow(),
	}

	cityLAMisparented := &models.GeographicRegion{
		Name:           "Los Angeles, California",
		RegionType:     models.RegionTypeCity,
		ParentRegionID: &countyOrangeOR.ID,
		CreatedAt:      testNow(),
	}

	cityGeo := `{"type": "Polygon", "coordinates": [[[-118.3, 33.9], [-118.1, 33.9], [-118.1, 34.1], [-118.3, 34.1], [-118.3, 33.9]]]}`

	err = regionRepo.CreateWithOptionalGeometry(ctx, cityLACorrect, cityGeo)
	if err != nil {
		t.Fatalf("Failed to insert city LA correct: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", cityLACorrect.ID)
	})

	err = regionRepo.CreateWithOptionalGeometry(ctx, cityLAMisparented, cityGeo)
	if err != nil {
		t.Fatalf("Failed to insert city LA misparented: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", cityLAMisparented.ID)
	})

	t.Run("DetectMisparentedCityGeometry", func(t *testing.T) {
		// Get initial row count to verify audit makes no writes
		var initialCount int
		err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM geographic_regions").Scan(&initialCount)
		if err != nil {
			t.Fatalf("Failed to count initial regions: %v", err)
		}

		// Run the actual audit command
		issues, counts, err := audit.Run(ctx, db)
		if err != nil {
			t.Fatalf("Audit failed: %v", err)
		}

		// Verify no writes were made
		var finalCount int
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM geographic_regions").Scan(&finalCount)
		if err != nil {
			t.Fatalf("Failed to count final regions: %v", err)
		}
		if initialCount != finalCount {
			t.Errorf("Audit made writes: initial count %d, final count %d", initialCount, finalCount)
		}

		// Verify the mis-parented city is reported (geometry in CA but parented to OR)
		foundMisparented := false
		foundCorrect := false

		for _, issue := range issues {
			if issue.RegionID == cityLAMisparented.ID {
				foundMisparented = true
				// Should be flagged for bad geometry (city in CA but parented to OR's county)
				if issue.Type != "city" {
					t.Errorf("Expected type 'city', got %s", issue.Type)
				}
			}
			if issue.RegionID == cityLACorrect.ID {
				foundCorrect = true
			}
		}

		if !foundMisparented {
			t.Error("Expected to find the mis-parented city in audit results")
		}
		if foundCorrect {
			t.Error("Should not report the correctly-parented city as an issue")
		}

		// Verify duplicate county detection works
		if counts.DuplicateCountyNames != 2 {
			t.Errorf("Expected 2 duplicate county issues (Orange County appears twice), got %d", counts.DuplicateCountyNames)
		}
	})

	t.Run("TestCityWithBadStateSuffix", func(t *testing.T) {
		// Create a city with mismatched state suffix
		cityBadSuffix := &models.GeographicRegion{
			Name:           "Portland, Oregon", // Says Oregon but parented to CA county
			RegionType:     models.RegionTypeCity,
			ParentRegionID: &countyOrangeCA.ID, // Parented to CA county
			CreatedAt:      testNow(),
		}

		cityGeoWithoutSuffix := `{"type": "Polygon", "coordinates": [[[-118.3, 33.9], [-118.1, 33.9], [-118.1, 34.1], [-118.3, 34.1], [-118.3, 33.9]]]}`
		if err := regionRepo.CreateWithOptionalGeometry(ctx, cityBadSuffix, cityGeoWithoutSuffix); err != nil {
			t.Fatalf("Failed to insert city with bad suffix: %v", err)
		}
		t.Cleanup(func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", cityBadSuffix.ID)
		})

		issues, _, err := audit.Run(ctx, db)
		if err != nil {
			t.Fatalf("Audit failed: %v", err)
		}

		// Should find an issue with the bad suffix city
		foundBadSuffix := false
		for _, issue := range issues {
			if issue.RegionID == cityBadSuffix.ID && issue.Type == "city" {
				foundBadSuffix = true
				break
			}
		}

		if !foundBadSuffix {
			t.Error("Expected to find the city with bad state suffix in audit results")
		}
	})

	t.Run("TestDuplicateCountyDetection", func(t *testing.T) {
		issues, counts, err := audit.Run(ctx, db)
		if err != nil {
			t.Fatalf("Audit failed: %v", err)
		}

		// We should find the duplicate Orange County issue
		foundOrangeCounty := false
		for _, issue := range issues {
			if issue.Type == "county" && issue.Name == "Orange County" {
				foundOrangeCounty = true
				break
			}
		}

		if !foundOrangeCounty {
			t.Error("Expected to find duplicate Orange County issue")
		}

		// Should report 2 duplicate counties (Orange County in both CA and OR)
		if counts.DuplicateCountyNames < 2 {
			t.Errorf("Expected at least 2 duplicate county issues, got %d", counts.DuplicateCountyNames)
		}
	})
}

// TestIntegrationAuditCommandMakesNoWrites verifies that the audit command is read-only
func TestIntegrationAuditCommandMakesNoWrites(t *testing.T) {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping audit regions test")
	}

	ctx := context.Background()

	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     getIntEnvOrDefault("TEST_DB_PORT", 3306),
		User:     getEnvOrDefault("TEST_DB_USER", "test"),
		Password: getEnvOrDefault("TEST_DB_PASSWORD", "testpassword"),
		Name:     getEnvOrDefault("TEST_DB_NAME", "communityrapidresponse_test"),
		Charset:  "utf8mb4",
	}

	db, err := database.New(cfg)
	if err != nil {
		t.Fatalf("Failed to connect to test database: %v", err)
	}
	defer db.Close()

	// Get initial checksum of geographic_regions table
	var tbl string
	var initialChecksum sql.NullInt64
	if err := db.QueryRowContext(ctx, "CHECKSUM TABLE geographic_regions").Scan(&tbl, &initialChecksum); err != nil {
		t.Fatalf("Failed to get initial checksum: %v", err)
	}

	// Run the audit
	_, _, err = audit.Run(ctx, db)
	if err != nil {
		t.Fatalf("Audit failed: %v", err)
	}

	// Verify table is unchanged by comparing checksums
	var finalChecksum sql.NullInt64
	if err := db.QueryRowContext(ctx, "CHECKSUM TABLE geographic_regions").Scan(&tbl, &finalChecksum); err != nil {
		t.Fatalf("Failed to get final checksum: %v", err)
	}

	if initialChecksum != finalChecksum {
		t.Errorf("Audit made writes: initial checksum %v, final checksum %v", initialChecksum, finalChecksum)
	}
}

func getIntEnvOrDefault(key string, defaultValue int) int {
	if val := os.Getenv(key); val != "" {
		if intVal, err := strconv.Atoi(val); err == nil {
			return intVal
		}
	}
	return defaultValue
}

// TestIntegrationAuditRepairMisparentedCity tests that the repair logic reparents mis-parented cities
func TestIntegrationAuditRepairMisparentedCity(t *testing.T) {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping audit repair test")
	}

	ctx := context.Background()

	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     getIntEnvOrDefault("TEST_DB_PORT", 3306),
		User:     getEnvOrDefault("TEST_DB_USER", "test"),
		Password: getEnvOrDefault("TEST_DB_PASSWORD", "testpassword"),
		Name:     getEnvOrDefault("TEST_DB_NAME", "communityrapidresponse_test"),
		Charset:  "utf8mb4",
	}

	db, err := database.New(cfg)
	if err != nil {
		t.Fatalf("Failed to connect to test database: %v", err)
	}
	defer db.Close()

	// Create test regions - California and Oregon states with correct counties
	stateCA := &models.GeographicRegion{
		Name:       "California",
		RegionType: models.RegionTypeState,
		CreatedAt:  testNow(),
	}

	stateOR := &models.GeographicRegion{
		Name:       "Oregon",
		RegionType: models.RegionTypeState,
		CreatedAt:  testNow(),
	}

	regionRepo := database.NewRegionRepository(db)
	auditRepo := database.NewAuditRepository(db)

	// Use realistic state boundaries for the test
	stateCAGeo := `{"type": "Polygon", "coordinates": [[[-125, 32], [-114, 32], [-114, 42], [-125, 42], [-125, 32]]]}`
	stateORGeo := `{"type": "Polygon", "coordinates": [[[-124, 42], [-116, 42], [-116, 46], [-124, 46], [-124, 42]]]}`

	err = regionRepo.CreateWithOptionalGeometry(ctx, stateCA, stateCAGeo)
	if err != nil {
		t.Fatalf("Failed to insert state CA: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", stateCA.ID)
	})

	err = regionRepo.CreateWithOptionalGeometry(ctx, stateOR, stateORGeo)
	if err != nil {
		t.Fatalf("Failed to insert state OR: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", stateOR.ID)
	})

	// Create the incorrect (old) county in Oregon only
	// We deliberately do NOT pre-create Orange County in CA, to test that repair creates it
	countyOrangeOR := &models.GeographicRegion{
		Name:           "Orange County",
		RegionType:     models.RegionTypeCounty,
		ParentRegionID: &stateOR.ID,
		CreatedAt:      testNow(),
	}

	countyOrangeORGeo := `{"type": "Polygon", "coordinates": [[[-123, 44], [-122, 44], [-122, 45], [-123, 45], [-123, 44]]]}`

	err = regionRepo.CreateWithOptionalGeometry(ctx, countyOrangeOR, countyOrangeORGeo)
	if err != nil {
		t.Fatalf("Failed to insert county Orange OR: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", countyOrangeOR.ID)
	})

	// We'll use a variable to track the CA county that should be created by the repair
	var countyOrangeCA *models.GeographicRegion

	// Create a city with CA geometry but parented to OR county (misparented)
	cityLAMisparented := &models.GeographicRegion{
		Name:           "Los Angeles, California",
		RegionType:     models.RegionTypeCity,
		ParentRegionID: &countyOrangeOR.ID,
		CreatedAt:      testNow(),
	}

	cityGeo := `{"type": "Polygon", "coordinates": [[[-118.3, 33.9], [-118.1, 33.9], [-118.1, 34.1], [-118.3, 34.1], [-118.3, 33.9]]]}`

	err = regionRepo.CreateWithOptionalGeometry(ctx, cityLAMisparented, cityGeo)
	if err != nil {
		t.Fatalf("Failed to insert city LA misparented: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", cityLAMisparented.ID)
	})

	// Create a test user first
	testUserID := "test-user-for-deletion"
	_, err = db.ExecContext(ctx, `
		INSERT INTO users (id, email, username, password_hash, postcard_verified, vouch_verified, email_verified, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, NOW())
	`, testUserID, "test@example.com", "testuser", "$2a$12$test", true, true, true)
	if err != nil {
		t.Fatalf("Failed to create test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", testUserID)
	})

	// Create test user_region entries to verify deletion of stale ancestor rows
	userRegionID1 := uuid.New().String()
	_, err = db.ExecContext(ctx, `
		INSERT INTO user_regions (id, user_id, region_id, is_admin, verified_at)
		VALUES (?, ?, ?, 0, NOW())
	`, userRegionID1, testUserID, cityLAMisparented.ID)
	if err != nil {
		t.Fatalf("Failed to create user_region for city: %v", err)
	}

	// Create stale ancestor entries for the old county and state
	userRegionID2 := uuid.New().String()
	_, err = db.ExecContext(ctx, `
		INSERT INTO user_regions (id, user_id, region_id, is_admin, verified_at)
		VALUES (?, ?, ?, 0, NOW())
	`, userRegionID2, testUserID, countyOrangeOR.ID)
	if err != nil {
		t.Fatalf("Failed to create user_region for old county: %v", err)
	}

	userRegionID3 := uuid.New().String()
	_, err = db.ExecContext(ctx, `
		INSERT INTO user_regions (id, user_id, region_id, is_admin, verified_at)
		VALUES (?, ?, ?, 0, NOW())
	`, userRegionID3, testUserID, stateOR.ID)
	if err != nil {
		t.Fatalf("Failed to create user_region for old state: %v", err)
	}

	t.Run("DryRunMakesNoChanges", func(t *testing.T) {
		// Dry run should make no changes
		issues, _, err := audit.Run(ctx, db)
		if err != nil {
			t.Fatalf("Audit failed: %v", err)
		}

		// Should still show the misparented city
		foundMisparented := false
		for _, issue := range issues {
			if issue.RegionID == cityLAMisparented.ID && issue.Type == "city" {
				foundMisparented = true
				break
			}
		}
		if !foundMisparented {
			t.Error("Expected to find the mis-parented city in audit results")
		}

		// Verify city is still parented to OR county
		var parentID string
		err = db.QueryRowContext(ctx, "SELECT parent_region_id FROM geographic_regions WHERE id = ?", cityLAMisparented.ID).Scan(&parentID)
		if err != nil {
			t.Fatalf("Failed to query city parent: %v", err)
		}
		if parentID != countyOrangeOR.ID {
			t.Errorf("City parent changed during dry run: expected %s, got %s", countyOrangeOR.ID, parentID)
		}
	})

	t.Run("ApplyReparentsCity", func(t *testing.T) {
		// Create a mock Mapbox service for county boundary lookup
		mockMapbox := mocks.NewMockMapboxService()
		mockMapbox.DefaultCountyName = "Orange County"

		// Run repair with apply=true
		result, _, err := audit.RepairWithApply(ctx, db, auditRepo, regionRepo, mockMapbox)
		if err != nil {
			t.Fatalf("Repair failed: %v", err)
		}

		// Verify repair succeeded and no errors/skips
		if len(result.Errors) > 0 {
			t.Errorf("Expected no errors, got: %v", result.Errors)
		}
		if len(result.Skipped) > 0 {
			t.Errorf("Expected no skipped repairs, got: %v", result.Skipped)
		}
		if len(result.Repaired) != 1 {
			t.Errorf("Expected 1 repaired city, got %d", len(result.Repaired))
		}

		// Verify city is now parented to a county in CA (created by repair)
		var parentID, parentName string
		err = db.QueryRowContext(ctx, `
			SELECT c.id, c.name FROM geographic_regions c
			WHERE c.id = (SELECT parent_region_id FROM geographic_regions WHERE id = ?)
		`, cityLAMisparented.ID).Scan(&parentID, &parentName)
		if err != nil {
			t.Fatalf("Failed to query city parent: %v", err)
		}
		// Parent should be a county in CA
		var parentStateID string
		err = db.QueryRowContext(ctx, `
			SELECT parent_region_id FROM geographic_regions WHERE id = ?
		`, parentID).Scan(&parentStateID)
		if err != nil {
			t.Fatalf("Failed to query parent state: %v", err)
		}
		if parentStateID != stateCA.ID {
			t.Errorf("City parent state is incorrect: expected %s (CA), got %s", stateCA.ID, parentStateID)
		}

		// Verify new county has geometry (was created with boundary)
		var geometryNotNull bool
		err = db.QueryRowContext(ctx, `
			SELECT geometry IS NOT NULL FROM geographic_regions WHERE id = ?
		`, parentID).Scan(&geometryNotNull)
		if err != nil {
			t.Fatalf("Failed to check county geometry: %v", err)
		}
		if !geometryNotNull {
			t.Error("Expected created county to have geometry from Mapbox")
		}

		// Store the created county for cleanup
		countyOrangeCA = &models.GeographicRegion{ID: parentID}
		t.Cleanup(func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", countyOrangeCA.ID)
		})

		// Verify stale user_regions entries were deleted
		var countOldCounty int
		err = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM user_regions
			WHERE user_id = ? AND region_id = ?
		`, testUserID, countyOrangeOR.ID).Scan(&countOldCounty)
		if err != nil {
			t.Fatalf("Failed to count old county user_regions: %v", err)
		}
		if countOldCounty != 0 {
			t.Errorf("Expected stale county user_region to be deleted, but found %d", countOldCounty)
		}

		var countOldState int
		err = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM user_regions
			WHERE user_id = ? AND region_id = ?
		`, testUserID, stateOR.ID).Scan(&countOldState)
		if err != nil {
			t.Fatalf("Failed to count old state user_regions: %v", err)
		}
		if countOldState != 0 {
			t.Errorf("Expected stale state user_region to be deleted, but found %d", countOldState)
		}

		// Verify user still has entry for the city
		var countCity int
		err = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM user_regions
			WHERE user_id = ? AND region_id = ?
		`, testUserID, cityLAMisparented.ID).Scan(&countCity)
		if err != nil {
			t.Fatalf("Failed to count city user_regions: %v", err)
		}
		if countCity != 1 {
			t.Errorf("Expected city user_region to be preserved, but found %d", countCity)
		}

		// Verify audit log entry was created
		var auditCount int
		err = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM audit_log
			WHERE resource_id = ? AND action = ?
		`, cityLAMisparented.ID, "region_repaired").Scan(&auditCount)
		if err != nil {
			t.Fatalf("Failed to count audit entries: %v", err)
		}
		if auditCount != 1 {
			t.Errorf("Expected 1 audit entry for repair, got %d", auditCount)
		}
	})

	t.Run("RepairIsIdempotent", func(t *testing.T) {
		// Query for the parent county created in ApplyReparentsCity (if not already set)
		if countyOrangeCA == nil || countyOrangeCA.ID == "" {
			// This shouldn't happen if ApplyReparentsCity ran first
			t.Skip("Skipping idempotent test: parent county not created in previous test")
		}

		// Create a mock Mapbox service for county boundary lookup
		mockMapbox := mocks.NewMockMapboxService()
		mockMapbox.DefaultCountyName = "Orange County"

		// Run repair again on already-repaired city
		result, _, err := audit.RepairWithApply(ctx, db, auditRepo, regionRepo, mockMapbox)
		if err != nil {
			t.Fatalf("Second repair failed: %v", err)
		}

		// Idempotent: second run should report no repairs (city already correct)
		if len(result.Repaired) != 0 {
			t.Errorf("Expected no repairs on second run (idempotent), got %d repairs", len(result.Repaired))
		}

		// City should still be parented to the same county
		var parentID string
		err = db.QueryRowContext(ctx, "SELECT parent_region_id FROM geographic_regions WHERE id = ?", cityLAMisparented.ID).Scan(&parentID)
		if err != nil {
			t.Fatalf("Failed to query city parent: %v", err)
		}
		if parentID != countyOrangeCA.ID {
			t.Errorf("City parent changed after second repair: expected %s, got %s", countyOrangeCA.ID, parentID)
		}

		// Should only have 1 audit entry (not duplicated)
		var auditCount int
		err = db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM audit_log
			WHERE resource_id = ? AND action = ?
		`, cityLAMisparented.ID, "region_repaired").Scan(&auditCount)
		if err != nil {
			t.Fatalf("Failed to count audit entries: %v", err)
		}
		if auditCount != 1 {
			t.Errorf("Expected 1 audit entry after second repair, got %d", auditCount)
		}
	})
}
