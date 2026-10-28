package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

// RepairResult summarizes an --apply run.
//
//   - Repaired: cities that were reparented (one audit_log entry each).
//   - NoOp: category (a) cities already under the geometrically correct state
//     (e.g. suffix-only findings); nothing was changed.
//   - Skipped: cities whose correct state/county cannot be determined safely;
//     listed for manual review.
//   - Errors: operational failures (database, external lookup); the city's
//     transaction was rolled back.
//   - ReviewMemberships: old county/state user_regions rows of repaired cities
//     that look stale but have unknown provenance (created before
//     membership_source existed), so they were kept for manual review.
//   - Issues: the full audit findings, so category (b)/(c) detail can still be
//     printed (those categories are report-only).
type RepairResult struct {
	Repaired []string
	NoOp     []string
	Skipped  []string
	Errors   []string
	// ReviewMemberships entries are "user <id> in region <id> (city <id>)".
	ReviewMemberships []string
	Issues            []Issue
	Counts            Counts
}

// RepairOptions narrows an --apply run.
type RepairOptions struct {
	// CityIDs, when non-empty, restricts repairs to these city IDs.
	CityIDs []string
}

type repairOutcome int

const (
	outcomeRepaired repairOutcome = iota
	outcomeNoOp
)

// errManualReview marks a city that must be left for manual review (as opposed
// to an operational failure).
type errManualReview struct{ reason string }

func (e *errManualReview) Error() string { return e.reason }

func manualReview(format string, args ...any) error {
	return &errManualReview{reason: fmt.Sprintf(format, args...)}
}

// RepairWithApply repairs category (a) mis-parented cities: cities attached to a
// county in the wrong state. Each city is repaired in its own transaction and is
// idempotent: once reparented, the city no longer appears as mis-parented.
// Categories (b) and (c) are never modified.
func RepairWithApply(ctx context.Context, db *database.DB, mapboxService services.MapboxServiceInterface, opts RepairOptions) (*RepairResult, error) {
	result := &RepairResult{
		Repaired:          []string{},
		NoOp:              []string{},
		Skipped:           []string{},
		Errors:            []string{},
		ReviewMemberships: []string{},
	}

	issues, counts, err := Run(ctx, db)
	if err != nil {
		return result, err
	}
	result.Issues = issues
	result.Counts = counts

	only := make(map[string]bool, len(opts.CityIDs))
	for _, id := range opts.CityIDs {
		only[id] = true
	}

	regionRepo := database.NewRegionRepository(db)

	// Deduplicate by city ID: one city can carry several category (a) findings.
	seen := make(map[string]bool)
	for _, issue := range issues {
		if issue.Type != "city" || issue.Category != "a" || seen[issue.RegionID] {
			continue
		}
		seen[issue.RegionID] = true
		if len(only) > 0 && !only[issue.RegionID] {
			continue
		}

		outcome, review, err := repairCity(ctx, db, regionRepo, mapboxService, issue.RegionID)
		var manual *errManualReview
		switch {
		case errors.As(err, &manual):
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s (%s): %s", issue.RegionID, issue.Name, manual.reason))
			slog.Info("skipped city repair", "city_id", issue.RegionID, "reason", manual.reason)
		case err != nil:
			result.Errors = append(result.Errors, fmt.Sprintf("%s (%s): %v", issue.RegionID, issue.Name, err))
			slog.Error("city repair failed", "city_id", issue.RegionID, "error", err)
		case outcome == outcomeNoOp:
			result.NoOp = append(result.NoOp, issue.RegionID)
		default:
			result.Repaired = append(result.Repaired, issue.RegionID)
			for _, r := range review {
				result.ReviewMemberships = append(result.ReviewMemberships,
					fmt.Sprintf("user %s in region %s (city %s)", r.UserID, r.RegionID, issue.RegionID))
			}
			slog.Info("repaired city", "city_id", issue.RegionID)
		}
	}

	return result, nil
}

type cityLocation struct {
	name        string
	lng, lat    float64
	oldCountyID string
	oldStateID  string
}

func repairCity(ctx context.Context, db *database.DB, regionRepo *database.RegionRepository, mapboxService services.MapboxServiceInterface, cityID string) (repairOutcome, []membershipReview, error) {
	var loc cityLocation
	var lng, lat sql.NullFloat64
	var countyID, stateID sql.NullString
	err := db.QueryRowContext(ctx, `
		SELECT city.name,
			CASE WHEN city.geometry IS NULL THEN NULL ELSE ST_X(ST_PointOnSurface(city.geometry)) END,
			CASE WHEN city.geometry IS NULL THEN NULL ELSE ST_Y(ST_PointOnSurface(city.geometry)) END,
			county.id, state.id
		FROM geographic_regions city
		LEFT JOIN geographic_regions county ON city.parent_region_id = county.id AND county.region_type = 'county'
		LEFT JOIN geographic_regions state ON county.parent_region_id = state.id AND state.region_type = 'state'
		WHERE city.id = ? AND city.region_type = 'city'
	`, cityID).Scan(&loc.name, &lng, &lat, &countyID, &stateID)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to load city: %w", err)
	}
	if !lng.Valid || !lat.Valid {
		return 0, nil, manualReview("city has no geometry; correct state cannot be determined")
	}
	if !countyID.Valid || !stateID.Valid {
		return 0, nil, manualReview("parent chain does not resolve city→county→state; needs manual review")
	}
	loc.lng, loc.lat = lng.Float64, lat.Float64
	loc.oldCountyID, loc.oldStateID = countyID.String, stateID.String

	// (1) Correct state from geometry. Refuse to guess when ambiguous.
	type stateRow struct{ id, name string }
	rows, err := db.QueryContext(ctx, `
		SELECT s.id, s.name FROM geographic_regions s
		WHERE s.region_type = 'state' AND s.geometry IS NOT NULL
		AND ST_Contains(s.geometry, (SELECT ST_PointOnSurface(geometry) FROM geographic_regions WHERE id = ?))
		LIMIT 2
	`, cityID)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to query containing states: %w", err)
	}
	var states []stateRow
	for rows.Next() {
		var s stateRow
		if scanErr := rows.Scan(&s.id, &s.name); scanErr != nil {
			_ = rows.Close()
			return 0, nil, fmt.Errorf("failed to scan state: %w", scanErr)
		}
		states = append(states, s)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return 0, nil, fmt.Errorf("failed to read states: %w", err)
	}
	if err = rows.Close(); err != nil {
		return 0, nil, fmt.Errorf("failed to close states: %w", err)
	}
	switch len(states) {
	case 0:
		return 0, nil, manualReview("no state geometry contains the city; correct state cannot be determined")
	case 1:
	default:
		return 0, nil, manualReview("more than one state geometry contains the city; ambiguous")
	}
	correct := states[0]

	if correct.id == loc.oldStateID {
		return outcomeNoOp, nil, nil
	}

	// (2) Correct county: an existing county under the correct state whose
	// boundary contains the city, otherwise resolve it from the city's location
	// (outside the transaction, since it is an external call).
	var existingCountyID sql.NullString
	countyRows, err := db.QueryContext(ctx, `
		SELECT c.id FROM geographic_regions c
		WHERE c.region_type = 'county' AND c.parent_region_id = ? AND c.geometry IS NOT NULL
		AND ST_Contains(c.geometry, (SELECT ST_PointOnSurface(geometry) FROM geographic_regions WHERE id = ?))
		ORDER BY c.id
		LIMIT 2
	`, correct.id, cityID)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to query containing county: %w", err)
	}
	var containing []string
	for countyRows.Next() {
		var id string
		if scanErr := countyRows.Scan(&id); scanErr != nil {
			_ = countyRows.Close()
			return 0, nil, fmt.Errorf("failed to scan county: %w", scanErr)
		}
		containing = append(containing, id)
	}
	if err = countyRows.Err(); err != nil {
		_ = countyRows.Close()
		return 0, nil, fmt.Errorf("failed to read counties: %w", err)
	}
	if err = countyRows.Close(); err != nil {
		return 0, nil, fmt.Errorf("failed to close counties: %w", err)
	}
	switch len(containing) {
	case 0:
	case 1:
		existingCountyID = sql.NullString{String: containing[0], Valid: true}
	default:
		return 0, nil, manualReview("more than one county under the correct state contains the city; ambiguous")
	}

	var boundary *services.CountyBoundary
	if !existingCountyID.Valid {
		boundary, err = mapboxService.GetCountyForCoordinates(ctx, loc.lat, loc.lng, correct.name)
		if err != nil {
			return 0, nil, fmt.Errorf("county lookup for city location failed: %w", err)
		}
		var contains sql.NullBool
		err = db.QueryRowContext(ctx, `
			SELECT ST_Contains(ST_GeomFromGeoJSON(?), ST_PointOnSurface(geometry))
			FROM geographic_regions WHERE id = ?
		`, boundary.GeoJSON, cityID).Scan(&contains)
		if err != nil {
			return 0, nil, fmt.Errorf("failed to verify county boundary: %w", err)
		}
		if !contains.Valid || !contains.Bool {
			return 0, nil, manualReview("resolved county %q boundary does not contain the city", boundary.Name)
		}
	}

	// (3)+(4)+audit: one transaction per city, including county creation.
	var reviewRows []membershipReview
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		// Re-check the city is still where we found it (concurrent edits / reruns).
		var currentParent string
		if err := tx.QueryRowContext(ctx, `SELECT parent_region_id FROM geographic_regions WHERE id = ? FOR UPDATE`, cityID).Scan(&currentParent); err != nil {
			return fmt.Errorf("failed to lock city: %w", err)
		}
		if currentParent != loc.oldCountyID {
			return manualReview("city parent changed during repair; re-run the audit")
		}

		newCountyID := existingCountyID.String
		createdCounty := false
		if !existingCountyID.Valid {
			existing, err := regionRepo.GetByNameTypeAndParentForUpdate(ctx, tx, boundary.Name, models.RegionTypeCounty, correct.id)
			switch {
			case err == nil:
				newCountyID = existing.ID
			case errors.Is(err, database.ErrRegionNotFound):
				county := &models.GeographicRegion{
					Name:           boundary.Name,
					RegionType:     models.RegionTypeCounty,
					ParentRegionID: &correct.id,
				}
				if err := regionRepo.CreateTx(ctx, tx, county, boundary.GeoJSON); err != nil {
					return fmt.Errorf("failed to create county: %w", err)
				}
				newCountyID = county.ID
				createdCounty = true
			default:
				return fmt.Errorf("failed to look up county: %w", err)
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE geographic_regions SET parent_region_id = ? WHERE id = ?`, newCountyID, cityID); err != nil {
			return fmt.Errorf("failed to reparent city: %w", err)
		}

		removed, review, err := fixMemberships(ctx, tx, cityID, loc.oldCountyID, loc.oldStateID, newCountyID, correct.id)
		if err != nil {
			return err
		}
		reviewRows = review

		details, err := json.Marshal(map[string]any{
			"city_name":                   loc.name,
			"old_county_id":               loc.oldCountyID,
			"old_state_id":                loc.oldStateID,
			"new_county_id":               newCountyID,
			"new_state_id":                correct.id,
			"county_created":              createdCounty,
			"stale_user_regions_removed":  removed,
			"user_regions_needing_review": review,
		})
		if err != nil {
			return fmt.Errorf("failed to encode audit details: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO audit_log (id, user_id, action, resource_type, resource_id, details, created_at)
			VALUES (?, NULL, ?, 'region', ?, ?, ?)
		`, uuid.New().String(), models.AuditActionRegionRepaired, cityID, string(details), time.Now().UTC()); err != nil {
			return fmt.Errorf("failed to write audit entry: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return outcomeRepaired, reviewRows, nil
}

// membershipReview is an old county/state row that would be stale after the
// repair but whose provenance is unknown, so it was kept for manual review.
type membershipReview struct {
	UserID   string `json:"user_id"`
	RegionID string `json:"region_id"`
}

// fixMemberships updates ancestor membership rows for members of the repaired
// city, inside the repair transaction. The reparent must already have been
// applied. An old county/state row is removed only when it is provably an
// ancestor row (membership_source = 'ancestor') and nothing else the user
// belongs to still needs it: no other membership under that region outside the
// repaired city's subtree, and, for the state, no remaining old county row.
// Direct rows are independent memberships and are always kept. Rows with
// unknown provenance (NULL, created before provenance was recorded) are kept and
// returned for manual review. Members also get 'ancestor' rows for the new
// county and state, propagating is_admin/status from the city membership.
// It returns the number of rows removed and the rows needing review.
func fixMemberships(ctx context.Context, tx *sql.Tx, cityID, oldCountyID, oldStateID, newCountyID, newStateID string) (int, []membershipReview, error) {
	type member struct {
		userID, status string
		isAdmin        bool
	}
	rows, err := tx.QueryContext(ctx, `SELECT user_id, verification_status, is_admin FROM user_regions WHERE region_id = ?`, cityID)
	if err != nil {
		return 0, nil, fmt.Errorf("failed to list city members: %w", err)
	}
	var members []member
	for rows.Next() {
		var m member
		if scanErr := rows.Scan(&m.userID, &m.status, &m.isAdmin); scanErr != nil {
			_ = rows.Close()
			return 0, nil, fmt.Errorf("failed to scan city member: %w", scanErr)
		}
		members = append(members, m)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return 0, nil, fmt.Errorf("failed to read city members: %w", err)
	}
	if err = rows.Close(); err != nil {
		return 0, nil, fmt.Errorf("failed to close city members: %w", err)
	}

	removed := 0
	review := []membershipReview{}
	for _, m := range members {
		keepCounty, keepState, err := otherMemberships(ctx, tx, m.userID, cityID, oldCountyID, oldStateID)
		if err != nil {
			return 0, nil, err
		}

		// The county is decided first: a county row that stays still needs the
		// old state row as its ancestor. If it stays only pending review, the
		// state row is held for review too rather than deleted.
		county, err := settleStaleRow(ctx, tx, m.userID, oldCountyID, keepCounty, false, &removed, &review)
		if err != nil {
			return 0, nil, err
		}
		if _, err := settleStaleRow(ctx, tx, m.userID, oldStateID, keepState || county == rowKept, county == rowHeldForReview, &removed, &review); err != nil {
			return 0, nil, err
		}

		for _, regionID := range []string{newCountyID, newStateID} {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO user_regions (id, user_id, region_id, is_admin, verification_status, verified_at, membership_source)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON DUPLICATE KEY UPDATE id = id
			`, uuid.New().String(), m.userID, regionID, m.isAdmin, m.status, time.Now().UTC(), models.MembershipSourceAncestor); err != nil {
				return 0, nil, fmt.Errorf("failed to add ancestor membership: %w", err)
			}
		}
	}
	return removed, review, nil
}

type staleRowOutcome int

const (
	rowAbsent staleRowOutcome = iota
	rowKept
	rowHeldForReview
	rowRemoved
)

// settleStaleRow handles the user's row for an old county/state. needed means
// another membership still requires it. The row is deleted only when it is not
// needed, is provably an ancestor row, and holdForReview is false. A row that is
// not needed but has unknown provenance, or that must be held for review, is
// kept and recorded for review (direct rows are always kept silently).
func settleStaleRow(ctx context.Context, tx *sql.Tx, userID, regionID string, needed, holdForReview bool, removed *int, review *[]membershipReview) (staleRowOutcome, error) {
	var source sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT membership_source FROM user_regions WHERE user_id = ? AND region_id = ? FOR UPDATE
	`, userID, regionID).Scan(&source)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return rowAbsent, nil
	case err != nil:
		return rowAbsent, fmt.Errorf("failed to read membership provenance: %w", err)
	}

	switch {
	case needed || source.String == models.MembershipSourceDirect:
		return rowKept, nil
	case !source.Valid || holdForReview:
		*review = append(*review, membershipReview{UserID: userID, RegionID: regionID})
		return rowHeldForReview, nil
	}

	res, err := tx.ExecContext(ctx, `
		DELETE FROM user_regions WHERE user_id = ? AND region_id = ? AND membership_source = ?
	`, userID, regionID, models.MembershipSourceAncestor)
	if err != nil {
		return rowAbsent, fmt.Errorf("failed to delete stale membership: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return rowAbsent, fmt.Errorf("failed to count deleted memberships: %w", err)
	}
	*removed += int(n)
	return rowRemoved, nil
}

// otherMemberships reports whether the user has a membership, outside the
// repaired city's subtree, that sits under the old county / old state.
func otherMemberships(ctx context.Context, tx *sql.Tx, userID, cityID, oldCountyID, oldStateID string) (underCounty, underState bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT region_id FROM user_regions WHERE user_id = ?`, userID)
	if err != nil {
		return false, false, fmt.Errorf("failed to list user memberships: %w", err)
	}
	var regionIDs []string
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			_ = rows.Close()
			return false, false, fmt.Errorf("failed to scan membership: %w", scanErr)
		}
		regionIDs = append(regionIDs, id)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		return false, false, fmt.Errorf("failed to read memberships: %w", err)
	}
	if err = rows.Close(); err != nil {
		return false, false, fmt.Errorf("failed to close memberships: %w", err)
	}

	for _, id := range regionIDs {
		if id == oldCountyID || id == oldStateID {
			continue // these are the candidates for removal, not evidence to keep them
		}
		// Walk up the ancestor chain (bounded; hierarchy is at most 6 deep).
		inCity, sawCounty, sawState := false, false, false
		cur := sql.NullString{String: id, Valid: true}
		for depth := 0; cur.Valid && depth < 10; depth++ {
			if cur.String == cityID {
				inCity = true
				break
			}
			if cur.String == oldCountyID && depth > 0 {
				sawCounty = true
			}
			if cur.String == oldStateID && depth > 0 {
				sawState = true
			}
			var parent sql.NullString
			if err = tx.QueryRowContext(ctx, `SELECT parent_region_id FROM geographic_regions WHERE id = ?`, cur.String).Scan(&parent); err != nil {
				return false, false, fmt.Errorf("failed to walk region ancestors: %w", err)
			}
			cur = parent
		}
		if inCity {
			continue
		}
		underCounty = underCounty || sawCounty
		underState = underState || sawState
	}
	return underCounty, underState, nil
}
