package audit

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

type RepairResult struct {
	Repaired   []string
	Skipped    []string
	Errors     []string
}

// RepairWithApply performs repairs on mis-parented cities (category a only)
// It's idempotent - running it twice on the same data has the same effect as running it once
func RepairWithApply(ctx context.Context, db *database.DB, auditRepo *database.AuditRepository, regionRepo *database.RegionRepository) (*RepairResult, Counts, error) {
	result := &RepairResult{
		Repaired: []string{},
		Skipped:  []string{},
		Errors:   []string{},
	}

	// First run the audit to get all issues
	issues, counts, err := Run(ctx, db)
	if err != nil {
		return result, counts, err
	}

	// Filter to only category (a) - cities with bad geometry
	for _, issue := range issues {
		if issue.Type == "city" && (issue.Reason == "city geometry not contained by state geometry" ||
			len(issue.Reason) > 0 && issue.Reason[:10] == "city geome") {
			// This is a mis-parented city - try to repair it
			err := repairCity(ctx, db, auditRepo, regionRepo, issue.RegionID)
			if err != nil {
				result.Skipped = append(result.Skipped, fmt.Sprintf("%s: %v", issue.RegionID, err))
				slog.Info("Skipped city repair", "city_id", issue.RegionID, "reason", err)
			} else {
				result.Repaired = append(result.Repaired, issue.RegionID)
				slog.Info("Repaired city", "city_id", issue.RegionID)
			}
		}
	}

	return result, counts, nil
}

func repairCity(ctx context.Context, db *database.DB, auditRepo *database.AuditRepository, regionRepo *database.RegionRepository, cityID string) error {
	// Get the city with its geometry and current parent
	query := `
		SELECT city.id, city.name, city.geometry, city.parent_region_id,
			county.id AS county_id, county.parent_region_id AS state_id
		FROM geographic_regions city
		LEFT JOIN geographic_regions county ON city.parent_region_id = county.id
		WHERE city.id = ? AND city.region_type = 'city'
	`

	var cityName string
	var geometry sql.NullString
	var currentCountyID sql.NullString
	var stateID sql.NullString

	err := db.QueryRowContext(ctx, query, cityID).Scan(&cityName, &geometry, &currentCountyID, &stateID)
	if err != nil {
		return fmt.Errorf("failed to query city: %w", err)
	}

	if !geometry.Valid {
		return fmt.Errorf("city has no geometry")
	}

	// Find the correct state by querying states that contain the city's point-on-surface
	stateQuery := `
		SELECT id, name FROM geographic_regions
		WHERE region_type = 'state'
		AND geometry IS NOT NULL
		AND ST_Contains(geometry, ST_PointOnSurface(ST_GeomFromGeoJSON(?)))
		LIMIT 1
	`

	var correctStateID, correctStateName string
	err = db.QueryRowContext(ctx, stateQuery, geometry.String).Scan(&correctStateID, &correctStateName)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("could not determine correct state from geometry")
		}
		return fmt.Errorf("failed to query correct state: %w", err)
	}

	// If already in the correct state, no repair needed
	if currentCountyID.Valid && stateID.Valid && stateID.String == correctStateID {
		// Already correctly parented
		return nil
	}

	// Get the current county name to find the matching county in the correct state
	var currentCountyName string
	if currentCountyID.Valid {
		err := db.QueryRowContext(ctx, "SELECT name FROM geographic_regions WHERE id = ?", currentCountyID.String).
			Scan(&currentCountyName)
		if err != nil {
			return fmt.Errorf("failed to get current county name: %w", err)
		}
	} else {
		return fmt.Errorf("city has no parent county")
	}

	// Find or create the correct county under the correct state
	// First, look for an existing county with the same name under the correct state
	var correctCountyID string
	err = db.QueryRowContext(ctx, `
		SELECT id FROM geographic_regions
		WHERE region_type = 'county' AND name = ? AND parent_region_id = ?
	`, currentCountyName, correctStateID).Scan(&correctCountyID)

	if err == sql.ErrNoRows {
		// County doesn't exist - create it without geometry for now
		// (full county creation with Mapbox would require access to MapboxService)
		newCountyID, err := createCountyWithoutGeometry(ctx, db, currentCountyName, correctStateID)
		if err != nil {
			return fmt.Errorf("failed to create county: %w", err)
		}
		correctCountyID = newCountyID
	} else if err != nil {
		return fmt.Errorf("failed to query correct county: %w", err)
	}

	// Now update the city's parent in a transaction
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		// Update the city's parent
		_, err := tx.ExecContext(ctx, `
			UPDATE geographic_regions SET parent_region_id = ? WHERE id = ?
		`, correctCountyID, cityID)
		if err != nil {
			return fmt.Errorf("failed to update city parent: %w", err)
		}

		// Clean up stale user_regions for the old county/state (ancestor rows)
		// Only delete if we're moving to a different state (cross-state repair)
		if currentCountyID.Valid && stateID.Valid && stateID.String != correctStateID {
			// Delete old state entries for users who had the city and have no other reason to be in that state
			_, err := tx.ExecContext(ctx, `
				DELETE FROM user_regions
				WHERE region_id = ?
				AND user_id IN (SELECT DISTINCT user_id FROM user_regions WHERE region_id = ?)
				AND user_id NOT IN (
					SELECT DISTINCT ur_other.user_id FROM user_regions ur_other
					WHERE ur_other.region_id != ?
					AND ur_other.region_id IN (
						SELECT id FROM geographic_regions WHERE parent_region_id = ?
					)
				)
			`, stateID.String, cityID, stateID.String, stateID.String)
			if err != nil {
				slog.Warn("failed to delete stale state user_regions", "error", err)
				// Don't fail the repair if deletion fails
			}

			// Delete old county entries for users who had the city
			_, err = tx.ExecContext(ctx, `
				DELETE FROM user_regions
				WHERE region_id = ?
				AND user_id IN (SELECT DISTINCT user_id FROM user_regions WHERE region_id = ?)
			`, currentCountyID.String, cityID)
			if err != nil {
				slog.Warn("failed to delete stale county user_regions", "error", err)
				// Don't fail the repair if deletion fails
			}
		}

		// Log the repair
		resourceType := "region"
		err = auditRepo.Log(ctx, nil, models.AuditActionRegionRepaired, &resourceType, &cityID, map[string]interface{}{
			"city_name":        cityName,
			"old_state":        stateID.String,
			"new_state":        correctStateID,
			"old_county":       currentCountyID.String,
			"new_county":       correctCountyID,
		})
		if err != nil {
			slog.Error("failed to log repair", "error", err)
			// Don't fail the repair if logging fails
		}

		return nil
	})

	return err
}

func createCountyWithoutGeometry(ctx context.Context, db *database.DB, countyName, stateID string) (string, error) {
	// Check if county already exists (double-check)
	var existingID string
	err := db.QueryRowContext(ctx, `
		SELECT id FROM geographic_regions
		WHERE region_type = 'county' AND name = ? AND parent_region_id = ?
	`, countyName, stateID).Scan(&existingID)

	if err == nil {
		return existingID, nil
	}
	if err != sql.ErrNoRows {
		return "", fmt.Errorf("failed to check existing county: %w", err)
	}

	// Create new county without geometry
	countyID := generateUUID()
	query := `
		INSERT INTO geographic_regions (id, name, region_type, parent_region_id, created_at)
		VALUES (?, ?, 'county', ?, NOW())
	`

	_, err = db.ExecContext(ctx, query, countyID, countyName, stateID)
	if err != nil {
		return "", fmt.Errorf("failed to create county: %w", err)
	}

	slog.Info("created county for repair", "county_name", countyName, "state_id", stateID, "county_id", countyID)
	return countyID, nil
}

func generateUUID() string {
	return uuid.New().String()
}
