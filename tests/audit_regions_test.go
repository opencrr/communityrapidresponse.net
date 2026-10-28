package tests

import (
	"context"
	"database/sql"
	"fmt"
	"math"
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
	"github.com/opencrr/communityrapidresponse.net/internal/services"
	"github.com/opencrr/communityrapidresponse.net/internal/testutil"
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

// repairFixture is a self-contained cross-state mis-parent scenario. Geometry
// lives in an area no other fixture uses (offset by n) so state lookups are
// unambiguous even in a shared test database.
type repairFixture struct {
	stateRight, stateWrong *models.GeographicRegion
	countyWrong            *models.GeographicRegion
	city                   *models.GeographicRegion
	otherCityWrong         *models.GeographicRegion
	cityLng, cityLat       float64
}

func seedRepairFixture(t *testing.T, db *database.DB, n int) *repairFixture {
	t.Helper()
	ctx := context.Background()
	repo := database.NewRegionRepository(db)
	suffix := uuid.New().String()[:8]
	base := float64(100 + 20*n)

	box := func(x0, y0, x1, y1 float64) string {
		return fmt.Sprintf(`{"type":"Polygon","coordinates":[[[%f,%f],[%f,%f],[%f,%f],[%f,%f],[%f,%f]]]}`,
			x0, y0, x1, y0, x1, y1, x0, y1, x0, y0)
	}
	create := func(name string, typ models.RegionType, parent *models.GeographicRegion, geo string) *models.GeographicRegion {
		r := &models.GeographicRegion{Name: name, RegionType: typ, CreatedAt: testNow()}
		if parent != nil {
			r.ParentRegionID = &parent.ID
		}
		if err := repo.CreateWithOptionalGeometry(ctx, r, geo); err != nil {
			t.Fatalf("Failed to create %s: %v", name, err)
		}
		return r
	}

	f := &repairFixture{}
	f.stateRight = create("RepairRight"+suffix, models.RegionTypeState, nil, box(base, 10, base+5, 15))
	f.stateWrong = create("RepairWrong"+suffix, models.RegionTypeState, nil, box(base+6, 10, base+11, 15))
	f.countyWrong = create("WrongCounty"+suffix, models.RegionTypeCounty, f.stateWrong, box(base+7, 11, base+9, 13))
	f.city = create("RepairCity"+suffix+", "+f.stateRight.Name, models.RegionTypeCity, f.countyWrong, box(base+1, 11, base+2, 12))
	f.otherCityWrong = create("OtherCity"+suffix+", "+f.stateWrong.Name, models.RegionTypeCity, f.countyWrong, box(base+7.5, 11.5, base+8, 12))
	f.cityLng, f.cityLat = base+1.5, 11.5

	t.Cleanup(func() {
		for _, id := range []string{f.city.ID, f.otherCityWrong.ID} {
			_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE resource_id = ?", id)
			_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", id)
		}
		// Counties created by the repair sit under stateRight.
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE parent_region_id = ?", f.stateRight.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", f.countyWrong.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id IN (?, ?)", f.stateRight.ID, f.stateWrong.ID)
	})
	return f
}

// addMembership inserts a verified membership row with the given provenance;
// source "" leaves membership_source NULL (a row from before provenance was
// recorded).
func addMembership(t *testing.T, db *database.DB, userID, regionID string, isAdmin bool, source string) {
	t.Helper()
	src := sql.NullString{String: source, Valid: source != ""}
	_, err := db.ExecContext(context.Background(), `
		INSERT INTO user_regions (id, user_id, region_id, is_admin, verification_status, verified_at, membership_source)
		VALUES (?, ?, ?, ?, 'verified', NOW(), ?)
	`, uuid.New().String(), userID, regionID, isAdmin, src)
	if err != nil {
		t.Fatalf("Failed to add membership: %v", err)
	}
}

func membershipSource(t *testing.T, db *database.DB, userID, regionID string) sql.NullString {
	t.Helper()
	var src sql.NullString
	if err := db.QueryRowContext(context.Background(), "SELECT membership_source FROM user_regions WHERE user_id = ? AND region_id = ?", userID, regionID).Scan(&src); err != nil {
		t.Fatalf("Failed to query membership source: %v", err)
	}
	return src
}

func isAdminMember(t *testing.T, db *database.DB, userID, regionID string) bool {
	t.Helper()
	var admin bool
	if err := db.QueryRowContext(context.Background(), "SELECT is_admin FROM user_regions WHERE user_id = ? AND region_id = ?", userID, regionID).Scan(&admin); err != nil {
		t.Fatalf("Failed to query admin flag: %v", err)
	}
	return admin
}

func hasMembership(t *testing.T, db *database.DB, userID, regionID string) bool {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM user_regions WHERE user_id = ? AND region_id = ?", userID, regionID).Scan(&n); err != nil {
		t.Fatalf("Failed to query membership: %v", err)
	}
	return n > 0
}

func newRepairTestDB(t *testing.T) *database.DB {
	t.Helper()
	host := os.Getenv("TEST_DB_HOST")
	if host == "" {
		t.Skip("TEST_DB_HOST not set, skipping audit repair test")
	}
	db, err := database.New(&config.DatabaseConfig{
		Host:     host,
		Port:     getIntEnvOrDefault("TEST_DB_PORT", 3306),
		User:     getEnvOrDefault("TEST_DB_USER", "test"),
		Password: getEnvOrDefault("TEST_DB_PASSWORD", "testpassword"),
		Name:     getEnvOrDefault("TEST_DB_NAME", "communityrapidresponse_test"),
		Charset:  "utf8mb4",
	})
	if err != nil {
		t.Fatalf("Failed to connect to test database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// countyMock resolves the county from coordinates and records the calls.
func countyMock(name string, calls *[][2]float64) *mocks.MockMapboxService {
	m := mocks.NewMockMapboxService()
	m.GetCountyForCoordinatesFunc = func(_ context.Context, lat, lng float64, stateName string) (*services.CountyBoundary, error) {
		*calls = append(*calls, [2]float64{lat, lng})
		d := 0.4
		return &services.CountyBoundary{
			Name:  name,
			State: stateName,
			GeoJSON: fmt.Sprintf(`{"type":"Polygon","coordinates":[[[%f,%f],[%f,%f],[%f,%f],[%f,%f],[%f,%f]]]}`,
				lng-d, lat-d, lng+d, lat-d, lng+d, lat+d, lng-d, lat+d, lng-d, lat-d),
		}, nil
	}
	return m
}

// TestIntegrationAuditRepairMisparentedCity covers --apply repair of a city
// attached to a county in the wrong state.
func TestIntegrationAuditRepairMisparentedCity(t *testing.T) {
	db := newRepairTestDB(t)
	ctx := context.Background()
	f := seedRepairFixture(t, db, 0)

	const direct, ancestor = models.MembershipSourceDirect, models.MembershipSourceAncestor
	repo := database.NewRegionRepository(db)

	// u1: city member whose ancestor rows come from the real vouch-request path
	//     -> stale ancestor rows removed.
	// u2: also a member of another city in the old county -> old rows kept.
	// u3: independent direct admin membership of the old county -> county row
	//     kept, and its state ancestor kept with it.
	// u4: admin city member with admin ancestor rows -> stale rows removed, new
	//     ancestor rows carry the admin flag.
	// u5: independent direct county membership whose flags exactly match the
	//     city row (indistinguishable without provenance) -> kept.
	// u6: admin city member who created the old county (creator-admin row added
	//     by the region-creation path) -> kept.
	// u7: old county/state rows with unknown provenance (pre-migration) -> kept
	//     and reported for manual review.
	// u8: independent direct state membership matching the city row -> state
	//     kept, county ancestor removed.
	users := make([]*models.User, 8)
	for i := range users {
		users[i] = testutil.CreateTestUser(t, db, models.TierPostcard)
	}
	u1, u2, u3, u4, u5, u6, u7, u8 := users[0], users[1], users[2], users[3], users[4], users[5], users[6], users[7]
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "UPDATE geographic_regions SET created_by = NULL WHERE id = ?", f.countyWrong.ID)
		for _, u := range users {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", u.ID)
		}
	})

	if _, err := repo.AddUserToRegionPending(ctx, u1.ID, f.city.ID); err != nil {
		t.Fatalf("Failed to add pending city membership: %v", err)
	}
	if err := repo.AddUserToAncestorRegionsPending(ctx, u1.ID, f.city.ID); err != nil {
		t.Fatalf("Failed to add pending ancestor memberships: %v", err)
	}
	if err := repo.UpgradeUserRegionAndAncestorsToVerified(ctx, u1.ID, f.city.ID, false); err != nil {
		t.Fatalf("Failed to verify memberships: %v", err)
	}
	if src := membershipSource(t, db, u1.ID, f.countyWrong.ID); src.String != ancestor {
		t.Fatalf("Ancestor path recorded county source %v, want %q", src, ancestor)
	}

	addMembership(t, db, u2.ID, f.city.ID, false, direct)
	addMembership(t, db, u2.ID, f.countyWrong.ID, false, ancestor)
	addMembership(t, db, u2.ID, f.stateWrong.ID, false, ancestor)
	addMembership(t, db, u2.ID, f.otherCityWrong.ID, false, direct)

	addMembership(t, db, u3.ID, f.city.ID, false, direct)
	addMembership(t, db, u3.ID, f.countyWrong.ID, true, direct)
	addMembership(t, db, u3.ID, f.stateWrong.ID, false, ancestor)

	addMembership(t, db, u4.ID, f.city.ID, true, direct)
	addMembership(t, db, u4.ID, f.countyWrong.ID, true, ancestor)
	addMembership(t, db, u4.ID, f.stateWrong.ID, true, ancestor)

	addMembership(t, db, u5.ID, f.city.ID, false, direct)
	addMembership(t, db, u5.ID, f.countyWrong.ID, false, direct)
	addMembership(t, db, u5.ID, f.stateWrong.ID, false, ancestor)

	addMembership(t, db, u6.ID, f.city.ID, true, direct)
	addMembership(t, db, u6.ID, f.stateWrong.ID, true, ancestor)
	if err := repo.AddUserToRegion(ctx, u6.ID, f.countyWrong.ID, true); err != nil {
		t.Fatalf("Failed to add creator-admin membership: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE geographic_regions SET created_by = ? WHERE id = ?", u6.ID, f.countyWrong.ID); err != nil {
		t.Fatalf("Failed to set county creator: %v", err)
	}

	addMembership(t, db, u7.ID, f.city.ID, false, direct)
	addMembership(t, db, u7.ID, f.countyWrong.ID, false, "")
	addMembership(t, db, u7.ID, f.stateWrong.ID, false, "")

	addMembership(t, db, u8.ID, f.city.ID, false, direct)
	addMembership(t, db, u8.ID, f.countyWrong.ID, false, ancestor)
	addMembership(t, db, u8.ID, f.stateWrong.ID, false, direct)

	parentOf := func() string {
		var id string
		if err := db.QueryRowContext(ctx, "SELECT parent_region_id FROM geographic_regions WHERE id = ?", f.city.ID).Scan(&id); err != nil {
			t.Fatalf("Failed to query city parent: %v", err)
		}
		return id
	}
	auditEntries := func() int {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?", f.city.ID, models.AuditActionRegionRepaired).Scan(&n); err != nil {
			t.Fatalf("Failed to count audit entries: %v", err)
		}
		return n
	}
	countiesUnderRight := func() int {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM geographic_regions WHERE parent_region_id = ?", f.stateRight.ID).Scan(&n); err != nil {
			t.Fatalf("Failed to count counties: %v", err)
		}
		return n
	}

	var calls [][2]float64
	mock := countyMock("Resolved County", &calls)
	opts := audit.RepairOptions{CityIDs: []string{f.city.ID}}

	t.Run("DryRunMakesNoChanges", func(t *testing.T) {
		issues, _, err := audit.Run(ctx, db)
		if err != nil {
			t.Fatalf("Audit failed: %v", err)
		}
		found := false
		for _, issue := range issues {
			if issue.RegionID == f.city.ID && issue.Type == "city" {
				found = true
			}
		}
		if !found {
			t.Error("Expected audit to flag the mis-parented city")
		}
		if parentOf() != f.countyWrong.ID {
			t.Error("City parent changed during dry run")
		}
		if auditEntries() != 0 || countiesUnderRight() != 0 || len(calls) != 0 {
			t.Error("Dry run wrote audit entries, created counties or called the county lookup")
		}
	})

	t.Run("ApplyReparentsCityUnderNewCounty", func(t *testing.T) {
		result, err := audit.RepairWithApply(ctx, db, mock, opts)
		if err != nil {
			t.Fatalf("Repair failed: %v", err)
		}
		if len(result.Errors) > 0 || len(result.Skipped) > 0 {
			t.Fatalf("Unexpected errors %v / skipped %v", result.Errors, result.Skipped)
		}
		if len(result.Repaired) != 1 || result.Repaired[0] != f.city.ID {
			t.Fatalf("Expected exactly the fixture city repaired, got %v", result.Repaired)
		}

		// County was resolved from the city's location.
		if len(calls) != 1 || math.Abs(calls[0][0]-f.cityLat) > 0.5 || math.Abs(calls[0][1]-f.cityLng) > 0.5 {
			t.Errorf("Expected one county lookup near (%v,%v), got %v", f.cityLat, f.cityLng, calls)
		}

		var countyID, countyName, countyParent string
		var hasGeom bool
		err = db.QueryRowContext(ctx, `
			SELECT c.id, c.name, c.parent_region_id, c.geometry IS NOT NULL
			FROM geographic_regions city JOIN geographic_regions c ON city.parent_region_id = c.id
			WHERE city.id = ?`, f.city.ID).Scan(&countyID, &countyName, &countyParent, &hasGeom)
		if err != nil {
			t.Fatalf("Failed to load new county: %v", err)
		}
		if countyName != "Resolved County" || countyParent != f.stateRight.ID || !hasGeom {
			t.Errorf("New county wrong: name=%q parent=%s hasGeometry=%v", countyName, countyParent, hasGeom)
		}
		if countiesUnderRight() != 1 {
			t.Errorf("Expected exactly one county under the correct state, got %d", countiesUnderRight())
		}

		// Stale ancestor membership removal.
		if hasMembership(t, db, u1.ID, f.countyWrong.ID) || hasMembership(t, db, u1.ID, f.stateWrong.ID) {
			t.Error("u1 stale ancestor rows were not removed")
		}
		if !hasMembership(t, db, u2.ID, f.countyWrong.ID) || !hasMembership(t, db, u2.ID, f.stateWrong.ID) {
			t.Error("u2 rows were removed despite another city in the old county")
		}
		if !hasMembership(t, db, u3.ID, f.countyWrong.ID) || !hasMembership(t, db, u3.ID, f.stateWrong.ID) {
			t.Error("u3 direct county row (or the state ancestor it needs) was removed")
		}
		if hasMembership(t, db, u4.ID, f.countyWrong.ID) || hasMembership(t, db, u4.ID, f.stateWrong.ID) {
			t.Error("u4 stale admin ancestor rows were not removed")
		}
		if !hasMembership(t, db, u5.ID, f.countyWrong.ID) || !hasMembership(t, db, u5.ID, f.stateWrong.ID) {
			t.Error("u5 direct county row matching the city flags (or its state ancestor) was removed")
		}
		if !hasMembership(t, db, u6.ID, f.countyWrong.ID) || !hasMembership(t, db, u6.ID, f.stateWrong.ID) {
			t.Error("u6 creator-admin county row (or its state ancestor) was removed")
		}
		if !hasMembership(t, db, u7.ID, f.countyWrong.ID) || !hasMembership(t, db, u7.ID, f.stateWrong.ID) {
			t.Error("u7 rows of unknown provenance were removed")
		}
		if hasMembership(t, db, u8.ID, f.countyWrong.ID) {
			t.Error("u8 stale county ancestor row was not removed")
		}
		if !hasMembership(t, db, u8.ID, f.stateWrong.ID) {
			t.Error("u8 direct state row matching the city flags was removed")
		}

		wantReview := map[string]bool{
			fmt.Sprintf("user %s in region %s (city %s)", u7.ID, f.countyWrong.ID, f.city.ID): true,
			fmt.Sprintf("user %s in region %s (city %s)", u7.ID, f.stateWrong.ID, f.city.ID):  true,
		}
		if len(result.ReviewMemberships) != len(wantReview) {
			t.Errorf("Expected %d memberships for review, got %v", len(wantReview), result.ReviewMemberships)
		}
		for _, m := range result.ReviewMemberships {
			if !wantReview[m] {
				t.Errorf("Unexpected membership for review: %s", m)
			}
		}

		// New ancestors: admin flag propagated, provenance recorded.
		if !isAdminMember(t, db, u4.ID, countyID) || !isAdminMember(t, db, u4.ID, f.stateRight.ID) {
			t.Error("u4 new ancestor rows did not propagate admin flag")
		}
		for _, u := range users {
			if !hasMembership(t, db, u.ID, f.city.ID) || !hasMembership(t, db, u.ID, countyID) || !hasMembership(t, db, u.ID, f.stateRight.ID) {
				t.Errorf("user %s missing city/new county/new state membership", u.ID)
				continue
			}
			if src := membershipSource(t, db, u.ID, countyID); src.String != ancestor {
				t.Errorf("user %s new county row source = %v, want %q", u.ID, src, ancestor)
			}
		}

		if auditEntries() != 1 {
			t.Errorf("Expected 1 audit entry, got %d", auditEntries())
		}
	})

	t.Run("ApplyIsIdempotent", func(t *testing.T) {
		before := len(calls)
		result, err := audit.RepairWithApply(ctx, db, mock, opts)
		if err != nil {
			t.Fatalf("Second repair failed: %v", err)
		}
		if len(result.Repaired)+len(result.NoOp)+len(result.Skipped)+len(result.Errors) != 0 {
			t.Errorf("Second run did something: %+v", result)
		}
		if auditEntries() != 1 || countiesUnderRight() != 1 || len(calls) != before {
			t.Error("Second run changed state")
		}
	})
}

// TestIntegrationAuditRepairReusesCountyWithoutGeometry verifies the
// parent-scoped get-or-create: a same-named county without a boundary under the
// correct state is reused, not duplicated.
func TestIntegrationAuditRepairReusesCountyWithoutGeometry(t *testing.T) {
	db := newRepairTestDB(t)
	ctx := context.Background()
	f := seedRepairFixture(t, db, 1)
	repo := database.NewRegionRepository(db)

	existing := &models.GeographicRegion{Name: "Existing County", RegionType: models.RegionTypeCounty, ParentRegionID: &f.stateRight.ID, CreatedAt: testNow()}
	if err := repo.CreateWithOptionalGeometry(ctx, existing, ""); err != nil {
		t.Fatalf("Failed to create county: %v", err)
	}

	var calls [][2]float64
	result, err := audit.RepairWithApply(ctx, db, countyMock("Existing County", &calls), audit.RepairOptions{CityIDs: []string{f.city.ID}})
	if err != nil {
		t.Fatalf("Repair failed: %v", err)
	}
	if len(result.Repaired) != 1 || len(result.Errors) != 0 || len(result.Skipped) != 0 {
		t.Fatalf("Unexpected result: %+v", result)
	}

	var parent string
	if err := db.QueryRowContext(ctx, "SELECT parent_region_id FROM geographic_regions WHERE id = ?", f.city.ID).Scan(&parent); err != nil {
		t.Fatalf("Failed to query city: %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM geographic_regions WHERE parent_region_id = ? AND name = 'Existing County'", f.stateRight.ID).Scan(&n); err != nil {
		t.Fatalf("Failed to count counties: %v", err)
	}
	if parent != existing.ID || n != 1 {
		t.Errorf("Expected city under existing county and no duplicate; parent=%s (want %s), count=%d", parent, existing.ID, n)
	}
}

// TestIntegrationAuditRepairSkipsUndeterminableState verifies a city with no
// containing state is skipped for manual review and left untouched.
func TestIntegrationAuditRepairSkipsUndeterminableState(t *testing.T) {
	db := newRepairTestDB(t)
	ctx := context.Background()
	f := seedRepairFixture(t, db, 2)

	// Move the correct state's boundary away so nothing contains the city.
	if _, err := db.ExecContext(ctx, "UPDATE geographic_regions SET geometry = NULL WHERE id = ?", f.stateRight.ID); err != nil {
		t.Fatalf("Failed to clear state geometry: %v", err)
	}

	var calls [][2]float64
	result, err := audit.RepairWithApply(ctx, db, countyMock("X", &calls), audit.RepairOptions{CityIDs: []string{f.city.ID}})
	if err != nil {
		t.Fatalf("Repair failed: %v", err)
	}
	if len(result.Skipped) != 1 || len(result.Repaired) != 0 || len(result.Errors) != 0 {
		t.Fatalf("Expected city skipped, got %+v", result)
	}
	var parent string
	if err := db.QueryRowContext(ctx, "SELECT parent_region_id FROM geographic_regions WHERE id = ?", f.city.ID).Scan(&parent); err != nil {
		t.Fatalf("Failed to query city: %v", err)
	}
	if parent != f.countyWrong.ID || len(calls) != 0 {
		t.Error("Skipped city was modified or county lookup was called")
	}
}

// TestIntegrationAuditRepairSkipsAmbiguousCounty verifies a city contained by
// several county boundaries under the correct state is left for manual review.
func TestIntegrationAuditRepairSkipsAmbiguousCounty(t *testing.T) {
	db := newRepairTestDB(t)
	ctx := context.Background()
	f := seedRepairFixture(t, db, 3)
	repo := database.NewRegionRepository(db)

	base := float64(100 + 20*3)
	geo := fmt.Sprintf(`{"type":"Polygon","coordinates":[[[%f,11],[%f,11],[%f,12],[%f,12],[%f,11]]]}`,
		base+0.5, base+3, base+3, base+0.5, base+0.5)
	for _, name := range []string{"Overlap A", "Overlap B"} {
		c := &models.GeographicRegion{Name: name, RegionType: models.RegionTypeCounty, ParentRegionID: &f.stateRight.ID, CreatedAt: testNow()}
		if err := repo.CreateWithOptionalGeometry(ctx, c, geo); err != nil {
			t.Fatalf("Failed to create county: %v", err)
		}
	}

	var calls [][2]float64
	result, err := audit.RepairWithApply(ctx, db, countyMock("X", &calls), audit.RepairOptions{CityIDs: []string{f.city.ID}})
	if err != nil {
		t.Fatalf("Repair failed: %v", err)
	}
	if len(result.Skipped) != 1 || len(result.Repaired) != 0 || len(result.Errors) != 0 {
		t.Fatalf("Expected city skipped, got %+v", result)
	}
	var parent string
	if err := db.QueryRowContext(ctx, "SELECT parent_region_id FROM geographic_regions WHERE id = ?", f.city.ID).Scan(&parent); err != nil {
		t.Fatalf("Failed to query city: %v", err)
	}
	if parent != f.countyWrong.ID {
		t.Error("Ambiguous city was modified")
	}
}
