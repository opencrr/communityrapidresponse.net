package tests

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/audit"
	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func testNow() time.Time {
	return time.Now().UTC()
}

// TestAuditRegionsDetectsMisparentedCity tests that the audit logic detects cities mis-parented across states
// with real geometries using point-on-surface containment checks
func TestAuditRegionsDetectsMisparentedCity(t *testing.T) {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping audit regions test")
	}

	ctx := context.Background()

	// Connect to test database
	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     3306,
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

	// Use unique IDs to avoid collisions
	stateCAID := fmt.Sprintf("test-state-ca-%s", uuid.New().String()[:8])
	stateORID := fmt.Sprintf("test-state-or-%s", uuid.New().String()[:8])
	countyOrangeCAID := fmt.Sprintf("test-county-orange-ca-%s", uuid.New().String()[:8])
	countyOrangeORID := fmt.Sprintf("test-county-orange-or-%s", uuid.New().String()[:8])
	cityLACorrectID := fmt.Sprintf("test-city-la-correct-%s", uuid.New().String()[:8])
	cityLAMisparentedID := fmt.Sprintf("test-city-la-misparented-%s", uuid.New().String()[:8])

	// Create test regions - geometry will be set via the CreateWithOptionalGeometry method
	stateCA := &models.GeographicRegion{
		ID:         stateCAID,
		Name:       "California",
		RegionType: models.RegionTypeState,
		CreatedAt:  testNow(),
	}

	stateOR := &models.GeographicRegion{
		ID:         stateORID,
		Name:       "Oregon",
		RegionType: models.RegionTypeState,
		CreatedAt:  testNow(),
	}

	countyOrangeCA := &models.GeographicRegion{
		ID:             countyOrangeCAID,
		Name:           "Orange County",
		RegionType:     models.RegionTypeCounty,
		ParentRegionID: &stateCA.ID,
		CreatedAt:      testNow(),
	}

	countyOrangeOR := &models.GeographicRegion{
		ID:             countyOrangeORID,
		Name:           "Orange County",
		RegionType:     models.RegionTypeCounty,
		ParentRegionID: &stateOR.ID,
		CreatedAt:      testNow(),
	}

	cityLACorrect := &models.GeographicRegion{
		ID:             cityLACorrectID,
		Name:           "Los Angeles, California",
		RegionType:     models.RegionTypeCity,
		ParentRegionID: &countyOrangeCA.ID,
		CreatedAt:      testNow(),
	}

	cityLAMisparented := &models.GeographicRegion{
		ID:             cityLAMisparentedID,
		Name:           "Los Angeles, California",
		RegionType:     models.RegionTypeCity,
		ParentRegionID: &countyOrangeOR.ID,
		CreatedAt:      testNow(),
	}

	// Insert test regions with geometry
	regionRepo := database.NewRegionRepository(db)

	geometries := map[string]string{
		stateCAID:          "SRID=4326;POLYGON((-125 32, -114 32, -114 42, -125 42, -125 32))",
		stateORID:          "SRID=4326;POLYGON((-124 42, -116 42, -116 46, -124 46, -124 42))",
		countyOrangeCAID:   "SRID=4326;POLYGON((-118.5 33, -117 33, -117 34.5, -118.5 34.5, -118.5 33))",
		countyOrangeORID:   "SRID=4326;POLYGON((-123 44, -122 44, -122 45, -123 45, -123 44))",
		cityLACorrectID:    "SRID=4326;POLYGON((-118.3 33.9, -118.1 33.9, -118.1 34.1, -118.3 34.1, -118.3 33.9))",
		cityLAMisparentedID: "SRID=4326;POLYGON((-118.3 33.9, -118.1 33.9, -118.1 34.1, -118.3 34.1, -118.3 33.9))",
	}

	regions := []*models.GeographicRegion{stateCA, stateOR, countyOrangeCA, countyOrangeOR, cityLACorrect, cityLAMisparented}
	for _, region := range regions {
		err := regionRepo.CreateWithOptionalGeometry(ctx, region, geometries[region.ID])
		if err != nil {
			t.Fatalf("Failed to insert region %s: %v", region.ID, err)
		}
	}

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
			if issue.RegionID == cityLAMisparentedID {
				foundMisparented = true
				// Should be flagged for bad geometry (city in CA but parented to OR's county)
				if issue.Type != "city" {
					t.Errorf("Expected type 'city', got %s", issue.Type)
				}
			}
			if issue.RegionID == cityLACorrectID {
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
		cityBadSuffixID := fmt.Sprintf("test-city-bad-suffix-%s", uuid.New().String()[:8])
		cityBadSuffix := &models.GeographicRegion{
			ID:             cityBadSuffixID,
			Name:           "Portland, Oregon", // Says Oregon but parented to CA county
			RegionType:     models.RegionTypeCity,
			ParentRegionID: &countyOrangeCA.ID, // Parented to CA county
			CreatedAt:      testNow(),
		}

		if err := regionRepo.CreateWithOptionalGeometry(ctx, cityBadSuffix, "SRID=4326;POLYGON((-118.3 33.9, -118.1 33.9, -118.1 34.1, -118.3 34.1, -118.3 33.9))"); err != nil {
			t.Fatalf("Failed to insert city with bad suffix: %v", err)
		}

		issues, _, err := audit.Run(ctx, db)
		if err != nil {
			t.Fatalf("Audit failed: %v", err)
		}

		// Should find an issue with the bad suffix city
		foundBadSuffix := false
		for _, issue := range issues {
			if issue.RegionID == cityBadSuffixID && issue.Type == "city" {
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

// TestAuditCommandMakesNoWrites verifies that the audit command is read-only
func TestAuditCommandMakesNoWrites(t *testing.T) {
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping audit regions test")
	}

	ctx := context.Background()

	cfg := &config.DatabaseConfig{
		Host:     host,
		Port:     3306,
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

	// Get initial row count
	var initialCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM geographic_regions").Scan(&initialCount); err != nil {
		t.Fatalf("Failed to count initial regions: %v", err)
	}

	// Run the audit
	_, _, err = audit.Run(ctx, db)
	if err != nil {
		t.Fatalf("Audit failed: %v", err)
	}

	// Get final row count
	var finalCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM geographic_regions").Scan(&finalCount); err != nil {
		t.Fatalf("Failed to count final regions: %v", err)
	}

	if initialCount != finalCount {
		t.Errorf("Audit made writes: initial count %d, final count %d", initialCount, finalCount)
	}
}
