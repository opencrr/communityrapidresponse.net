package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

type RepairResult struct {
	Repaired []string
	Skipped  []string
	Errors   []string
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
		if issue.Type == "city" && issue.Category == "a" {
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
			county.id AS county_id, state.id AS state_id
		FROM geographic_regions city
		LEFT JOIN geographic_regions county ON city.parent_region_id = county.id
		LEFT JOIN geographic_regions state ON county.parent_region_id = state.id
		WHERE city.id = ? AND city.region_type = 'city'
	`

	var cityIDResult string
	var cityName string
	var geometry sql.NullString
	var parentRegionID sql.NullString
	var currentCountyID sql.NullString
	var currentStateID sql.NullString

	err := db.QueryRowContext(ctx, query, cityID).Scan(&cityIDResult, &cityName, &geometry, &parentRegionID, &currentCountyID, &currentStateID)
	if err != nil {
		return fmt.Errorf("failed to query city: %w", err)
	}

	if !geometry.Valid {
		return fmt.Errorf("city has no geometry")
	}

	// Find the correct state by querying states that contain the city's point-on-surface
	stateQuery := `
		SELECT s.id, s.name FROM geographic_regions s, geographic_regions c
		WHERE c.id = ?
		AND s.region_type = 'state'
		AND s.geometry IS NOT NULL
		AND c.geometry IS NOT NULL
		AND ST_Contains(s.geometry, ST_PointOnSurface(c.geometry))
		LIMIT 1
	`

	var correctStateID, correctStateName string
	err = db.QueryRowContext(ctx, stateQuery, cityID).Scan(&correctStateID, &correctStateName)
	if err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("could not determine correct state from geometry")
		}
		return fmt.Errorf("failed to query correct state: %w", err)
	}

	// If already in the correct state, no repair needed (idempotent)
	if currentStateID.Valid && currentStateID.String == correctStateID {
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

	// All changes within one transaction per city
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		// Find or create the correct county under the correct state
		// First, look for an existing county with the same name under the correct state
		var correctCountyID string
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM geographic_regions
			WHERE region_type = 'county' AND name = ? AND parent_region_id = ?
		`, currentCountyName, correctStateID).Scan(&correctCountyID)

		if err == sql.ErrNoRows {
			// County doesn't exist - create it with geometry
			// Use the parent-scoped get-or-create pattern with boundary fetch
			correctCountyID, err = getOrCreateCountyInTx(ctx, tx, currentCountyName, correctStateID)
			if err != nil {
				return fmt.Errorf("failed to create county: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("failed to query correct county: %w", err)
		}

		// Update the city's parent
		_, err = tx.ExecContext(ctx, `
			UPDATE geographic_regions SET parent_region_id = ? WHERE id = ?
		`, correctCountyID, cityID)
		if err != nil {
			return fmt.Errorf("failed to update city parent: %w", err)
		}

		// Clean up stale user_regions for the old county/state (ancestor rows)
		// Only delete if we're moving to a different state (cross-state repair)
		if currentCountyID.Valid && currentStateID.Valid && currentStateID.String != correctStateID {
			// Get all users who belong to this city
			usersInCity := make([]string, 0)
			rows, err := tx.QueryContext(ctx, `
				SELECT DISTINCT user_id FROM user_regions WHERE region_id = ?
			`, cityID)
			if err != nil {
				return fmt.Errorf("failed to query users in city: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var userID string
				if err = rows.Scan(&userID); err != nil {
					return err
				}
				usersInCity = append(usersInCity, userID)
			}
			if err = rows.Err(); err != nil {
				return err
			}

			// For each user, only delete old county/state entries if they have no other cities in those regions
			for _, userID := range usersInCity {
				// Delete old county entry only if user has no other cities in that county
				_, err = tx.ExecContext(ctx, `
					DELETE FROM user_regions
					WHERE user_id = ? AND region_id = ?
					AND NOT EXISTS (
						SELECT 1 FROM user_regions ur2
						JOIN geographic_regions city2 ON ur2.region_id = city2.id
						WHERE ur2.user_id = ? AND city2.region_type = 'city'
						AND city2.parent_region_id = ?
						AND city2.id != ?
					)
				`, userID, currentCountyID.String, userID, currentCountyID.String, cityID)
				if err != nil {
					return fmt.Errorf("failed to delete stale county user_regions: %w", err)
				}

				// Delete old state entry only if user has no other regions in that state
				_, err = tx.ExecContext(ctx, `
					DELETE FROM user_regions
					WHERE user_id = ? AND region_id = ?
					AND NOT EXISTS (
						SELECT 1 FROM user_regions ur2
						JOIN geographic_regions r2 ON ur2.region_id = r2.id
						WHERE ur2.user_id = ? AND r2.parent_region_id = ?
						AND r2.id != ?
					)
				`, userID, currentStateID.String, userID, currentStateID.String, currentCountyID.String)
				if err != nil {
					return fmt.Errorf("failed to delete stale state user_regions: %w", err)
				}
			}
		}

		// Log the repair - audit log is part of this transaction
		auditLogID := uuid.New().String()
		createdAt := time.Now().UTC()
		details := map[string]interface{}{
			"city_name":  cityName,
			"old_state":  currentStateID.String,
			"new_state":  correctStateID,
			"old_county": currentCountyID.String,
			"new_county": correctCountyID,
		}
		detailsJSON, err := json.Marshal(details)
		if err != nil {
			detailsJSON = []byte("{}")
		}

		resourceType := "region"
		_, err = tx.ExecContext(ctx, `
			INSERT INTO audit_log (id, user_id, action, resource_type, resource_id, details, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`, auditLogID, nil, models.AuditActionRegionRepaired, resourceType, cityID, detailsJSON, createdAt)
		if err != nil {
			return fmt.Errorf("failed to log repair: %w", err)
		}

		return nil
	})

	return err
}

func getOrCreateCountyInTx(ctx context.Context, tx *sql.Tx, countyName, stateID string) (string, error) {
	// Double-check that county doesn't exist (another transaction may have created it)
	var existingID string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM geographic_regions
		WHERE region_type = 'county' AND name = ? AND parent_region_id = ?
	`, countyName, stateID).Scan(&existingID)

	if err == nil {
		return existingID, nil
	}
	if err != sql.ErrNoRows {
		return "", fmt.Errorf("failed to check existing county: %w", err)
	}

	// Create new county without geometry (would need MapboxService for full implementation)
	countyID := uuid.New().String()
	query := `
		INSERT INTO geographic_regions (id, name, region_type, parent_region_id, created_at)
		VALUES (?, ?, 'county', ?, NOW())
	`

	_, err = tx.ExecContext(ctx, query, countyID, countyName, stateID)
	if err != nil {
		return "", fmt.Errorf("failed to create county: %w", err)
	}

	slog.Info("created county for repair", "county_name", countyName, "state_id", stateID, "county_id", countyID)
	return countyID, nil
}
