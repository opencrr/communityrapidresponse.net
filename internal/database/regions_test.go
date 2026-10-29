package database

import (
	"context"
	"database/sql"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func TestIsGeometryContainedByParent(t *testing.T) {
	db := testDB(t)
	repo := &RegionRepository{db: db}
	ctx := context.Background()

	// Helper to create a region with optional geometry
	createRegion := func(t *testing.T, name string, regionType models.RegionType, parentID *string, geometry *string) string {
		region := &models.GeographicRegion{
			Name:           name,
			RegionType:     regionType,
			ParentRegionID: parentID,
		}
		var err error
		if geometry != nil {
			err = repo.Create(ctx, region, *geometry)
		} else {
			err = repo.CreateWithOptionalGeometry(ctx, region, "")
		}
		if err != nil {
			t.Fatalf("failed to create region: %v", err)
		}
		return region.ID
	}

	t.Run("parent with geometry containing new geometry returns true", func(t *testing.T) {
		// Create parent region with large geometry
		parentGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		parentID := createRegion(t, "Test Parent", models.RegionTypeState, nil, &parentGeo)
		defer cleanupRegion(t, db, parentID)

		// New geometry fully contained within parent
		newGeo := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`

		contained, err := repo.IsGeometryContainedByParent(ctx, parentID, newGeo)
		if err != nil {
			t.Fatalf("IsGeometryContainedByParent failed: %v", err)
		}
		if !contained {
			t.Error("expected contained=true for geometry inside parent")
		}
	})

	t.Run("parent with geometry not containing new geometry returns false", func(t *testing.T) {
		// Create parent region
		parentGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		parentID := createRegion(t, "Test Parent 2", models.RegionTypeState, nil, &parentGeo)
		defer cleanupRegion(t, db, parentID)

		// New geometry completely outside parent
		newGeo := `{"type":"Polygon","coordinates":[[[-120.5,40.5],[-120.3,40.5],[-120.3,40.7],[-120.5,40.7],[-120.5,40.5]]]}`

		contained, err := repo.IsGeometryContainedByParent(ctx, parentID, newGeo)
		if err != nil {
			t.Fatalf("IsGeometryContainedByParent failed: %v", err)
		}
		if contained {
			t.Error("expected contained=false for geometry outside parent")
		}
	})

	t.Run("parent without geometry uses ancestor with geometry", func(t *testing.T) {
		// Create grandparent with geometry
		grandparentGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		grandparentID := createRegion(t, "Test Grandparent", models.RegionTypeState, nil, &grandparentGeo)
		defer cleanupRegion(t, db, grandparentID)

		// Create parent without geometry
		parentID := createRegion(t, "Test Parent No Geo", models.RegionTypeCounty, &grandparentID, nil)
		defer cleanupRegion(t, db, parentID)

		// New geometry should be checked against grandparent
		newGeo := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`

		contained, err := repo.IsGeometryContainedByParent(ctx, parentID, newGeo)
		if err != nil {
			t.Fatalf("IsGeometryContainedByParent failed: %v", err)
		}
		if !contained {
			t.Error("expected contained=true for geometry inside grandparent")
		}
	})

	t.Run("parent with geometry takes precedence over containing grandparent", func(t *testing.T) {
		// Create grandparent with large geometry
		grandparentGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		grandparentID := createRegion(t, "Test Grandparent 2", models.RegionTypeState, nil, &grandparentGeo)
		defer cleanupRegion(t, db, grandparentID)

		// Create parent with smaller geometry
		parentGeo := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`
		parentID := createRegion(t, "Test Parent With Geo", models.RegionTypeCounty, &grandparentID, &parentGeo)
		defer cleanupRegion(t, db, parentID)

		// New geometry outside parent but inside grandparent
		newGeo := `{"type":"Polygon","coordinates":[[[-122.8,38.5],[-122.6,38.5],[-122.6,38.7],[-122.8,38.7],[-122.8,38.5]]]}`

		contained, err := repo.IsGeometryContainedByParent(ctx, parentID, newGeo)
		if err != nil {
			t.Fatalf("IsGeometryContainedByParent failed: %v", err)
		}
		if contained {
			t.Error("expected contained=false because geometry must be in parent, not just grandparent")
		}
	})

	t.Run("multiple levels without geometry finds nearest ancestor with geometry", func(t *testing.T) {
		// Create great-grandparent with geometry
		greatGrandparentGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
		greatGrandparentID := createRegion(t, "Test Great-Grandparent", models.RegionTypeState, nil, &greatGrandparentGeo)
		defer cleanupRegion(t, db, greatGrandparentID)

		// Create grandparent without geometry
		grandparentID := createRegion(t, "Test Grandparent No Geo", models.RegionTypeCounty, &greatGrandparentID, nil)
		defer cleanupRegion(t, db, grandparentID)

		// Create parent without geometry
		parentID := createRegion(t, "Test Parent No Geo 2", models.RegionTypeCity, &grandparentID, nil)
		defer cleanupRegion(t, db, parentID)

		// New geometry should be checked against great-grandparent
		newGeo := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`

		contained, err := repo.IsGeometryContainedByParent(ctx, parentID, newGeo)
		if err != nil {
			t.Fatalf("IsGeometryContainedByParent failed: %v", err)
		}
		if !contained {
			t.Error("expected contained=true for geometry inside great-grandparent")
		}
	})

	t.Run("no geometry-bearing ancestor returns false", func(t *testing.T) {
		// Create parent without geometry and no ancestor with geometry
		parentID := createRegion(t, "Test Parent Orphan", models.RegionTypeState, nil, nil)
		defer cleanupRegion(t, db, parentID)

		newGeo := `{"type":"Polygon","coordinates":[[[-122.5,37.5],[-122.3,37.5],[-122.3,37.7],[-122.5,37.7],[-122.5,37.5]]]}`

		contained, err := repo.IsGeometryContainedByParent(ctx, parentID, newGeo)
		if err != nil {
			t.Fatalf("IsGeometryContainedByParent failed: %v", err)
		}
		if contained {
			t.Error("expected contained=false when no geometry-bearing ancestor exists")
		}
	})
}

// cleanupRegion helper to delete a region after tests
func cleanupRegion(t *testing.T, db *DB, regionID string) {
	ctx := context.Background()
	_, err := db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", regionID)
	if err != nil {
		t.Logf("warning: failed to cleanup region: %v", err)
	}
}

func TestCreateWithOptionalGeometry_EmptyGeoJSON_ProducesNULLGeometry(t *testing.T) {
	db := testDB(t)
	repo := &RegionRepository{db: db}
	ctx := context.Background()

	region := &models.GeographicRegion{
		Name:       "Test City No Geo",
		RegionType: models.RegionTypeCity,
	}

	// Create region with empty GeoJSON (should produce NULL geometry)
	err := repo.CreateWithOptionalGeometry(ctx, region, "")
	if err != nil {
		t.Fatalf("failed to create region: %v", err)
	}
	defer cleanupRegion(t, db, region.ID)

	// Verify geometry is NULL in the database
	var geometryValue interface{}
	query := `SELECT geometry FROM geographic_regions WHERE id = ?`
	err = db.QueryRowContext(ctx, query, region.ID).Scan(&geometryValue)
	if err != nil {
		t.Fatalf("failed to query region: %v", err)
	}

	if geometryValue != nil {
		t.Errorf("Expected NULL geometry, got: %v", geometryValue)
	}
}

func TestCreateTx_WithEmptyGeoJSON_ProducesNULLGeometry(t *testing.T) {
	db := testDB(t)
	repo := &RegionRepository{db: db}
	ctx := context.Background()

	// Create a test parent region first
	parentRegion := &models.GeographicRegion{
		Name:       "Test Parent",
		RegionType: models.RegionTypeState,
	}
	parentGeo := `{"type":"Polygon","coordinates":[[[-123.0,37.0],[-121.0,37.0],[-121.0,39.0],[-123.0,39.0],[-123.0,37.0]]]}`
	err := repo.Create(ctx, parentRegion, parentGeo)
	if err != nil {
		t.Fatalf("failed to create parent region: %v", err)
	}
	defer cleanupRegion(t, db, parentRegion.ID)

	childRegion := &models.GeographicRegion{
		Name:           "Test City No Geo",
		RegionType:     models.RegionTypeCity,
		ParentRegionID: &parentRegion.ID,
	}

	// Start a transaction to test CreateTx with empty GeoJSON
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx failed: %v", err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && err != sql.ErrTxDone {
			t.Logf("Rollback error (expected): %v", err)
		}
	}()

	// CreateTx with empty GeoJSON should produce NULL geometry
	err = repo.CreateTx(ctx, tx, childRegion, "")
	if err != nil {
		t.Fatalf("failed to create child region via CreateTx: %v", err)
	}

	// Commit the transaction
	err = tx.Commit()
	if err != nil {
		t.Fatalf("failed to commit transaction: %v", err)
	}

	defer cleanupRegion(t, db, childRegion.ID)

	// Verify geometry is NULL
	var geometryValue interface{}
	query := `SELECT geometry FROM geographic_regions WHERE id = ?`
	err = db.QueryRowContext(ctx, query, childRegion.ID).Scan(&geometryValue)
	if err != nil {
		t.Fatalf("failed to query child region: %v", err)
	}

	if geometryValue != nil {
		t.Errorf("Expected NULL geometry for child region, got: %v", geometryValue)
	}
}
