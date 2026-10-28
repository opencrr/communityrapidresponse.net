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
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

type RepairResult struct {
	Repaired []string
	Skipped  []string
	Errors   []string
}

// RepairWithApply performs repairs on mis-parented cities (category a only)
// It's idempotent - running it twice on the same data has the same effect as running it once
func RepairWithApply(ctx context.Context, db *database.DB, auditRepo *database.AuditRepository, regionRepo *database.RegionRepository, mapboxService services.MapboxServiceInterface) (*RepairResult, Counts, error) {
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

	// Deduplicate by city ID to avoid processing the same city multiple times
	seenCities := make(map[string]bool)
	for _, issue := range issues {
		if issue.Type == "city" && issue.Category == "a" {
			// Skip if we've already processed this city
			if seenCities[issue.RegionID] {
				continue
			}
			seenCities[issue.RegionID] = true

			// This is a mis-parented city - try to repair it
			err := repairCity(ctx, db, regionRepo, mapboxService, issue.RegionID)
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

func repairCity(ctx context.Context, db *database.DB, regionRepo *database.RegionRepository, mapboxService services.MapboxServiceInterface, cityID string) error {
	// Get the city with its geometry and current parent
	query := `
		SELECT city.id, city.name, city.geometry, city.parent_region_id,
			county.id AS county_id, county.name AS county_name, state.id AS state_id, state.name AS state_name
		FROM geographic_regions city
		LEFT JOIN geographic_regions county ON city.parent_region_id = county.id
		LEFT JOIN geographic_regions state ON county.parent_region_id = state.id
		WHERE city.id = ? AND city.region_type = 'city'
	`

	var cityIDResult, cityName string
	var geometry sql.NullString
	var parentRegionID sql.NullString
	var currentCountyID, currentCountyName sql.NullString
	var currentStateID, currentStateName sql.NullString

	err := db.QueryRowContext(ctx, query, cityID).Scan(
		&cityIDResult, &cityName, &geometry, &parentRegionID,
		&currentCountyID, &currentCountyName, &currentStateID, &currentStateName,
	)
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

	if !currentCountyID.Valid {
		return fmt.Errorf("city has no parent county")
	}

	// All changes within one transaction per city
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		// Find the correct county under the correct state
		// First, look for an existing county that geometrically contains the city
		var correctCountyID string
		err := tx.QueryRowContext(ctx, `
			SELECT c.id FROM geographic_regions c
			WHERE c.region_type = 'county' AND c.parent_region_id = ?
			AND c.geometry IS NOT NULL
			AND ST_Contains(c.geometry, ST_PointOnSurface(
				(SELECT geometry FROM geographic_regions WHERE id = ?)
			))
			LIMIT 1
		`, correctStateID, cityID).Scan(&correctCountyID)

		// If no containing county found, create one using Mapbox/OSM
		if err == sql.ErrNoRows {
			// Get city's centroid for Nominatim reverse-geocoding
			centroidQuery := `
				SELECT ST_X(ST_Centroid(geometry)), ST_Y(ST_Centroid(geometry))
				FROM geographic_regions WHERE id = ?
			`
			var lat, lng float64
			err := tx.QueryRowContext(ctx, centroidQuery, cityID).Scan(&lng, &lat)
			if err != nil {
				return fmt.Errorf("failed to get city centroid: %w", err)
			}

			// Use Mapbox to fetch the county boundary
			countyBoundary, err := mapboxService.GetCountyBoundary(ctx, currentCountyName.String, correctStateName, lat, lng)
			if err != nil {
				return fmt.Errorf("failed to get county boundary from mapbox: %w", err)
			}

			// Create the new county with geometry
			newCounty := &models.GeographicRegion{
				Name:           countyBoundary.Name,
				RegionType:     models.RegionTypeCounty,
				ParentRegionID: &correctStateID,
			}

			err = regionRepo.Create(ctx, newCounty, countyBoundary.GeoJSON)
			if err != nil {
				return fmt.Errorf("failed to create county region: %w", err)
			}

			correctCountyID = newCounty.ID
			slog.Info("created new county during repair", "county_name", newCounty.Name, "county_id", newCounty.ID, "state_id", correctStateID)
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

		// Clean up stale user_regions for the old county/state (ancestor rows only)
		// Only delete if we're moving to a different state (cross-state repair)
		if currentStateID.Valid && currentStateID.String != correctStateID {
			// Get all users who belong to this city
			rows, err := tx.QueryContext(ctx, `
				SELECT DISTINCT user_id FROM user_regions WHERE region_id = ?
			`, cityID)
			if err != nil {
				return fmt.Errorf("failed to query users in city: %w", err)
			}

			usersInCity := make([]string, 0)
			for rows.Next() {
				var userID string
				if err := rows.Scan(&userID); err != nil {
					_ = rows.Close()
					return err
				}
				usersInCity = append(usersInCity, userID)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return err
			}
			if err := rows.Close(); err != nil {
				return fmt.Errorf("failed to close rows: %w", err)
			}

			// For each user, delete old county/state entries only if no other cities in those regions
			for _, userID := range usersInCity {
				// Delete old county entry only if user has no other cities in that county
				_, err := tx.ExecContext(ctx, `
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
