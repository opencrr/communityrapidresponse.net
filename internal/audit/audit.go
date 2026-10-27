package audit

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
)

type Issue struct {
	RegionID   string
	Type       string
	Name       string
	ParentChain string
	Reason     string
}

type Counts struct {
	CitiesWithBadGeometry int
	CitiesWithBadSuffix   int
	RegionsNotContained   int
	DuplicateCountyNames  int
}

// Run performs the complete audit and returns issues and counts.
// It returns an error if any database operation fails.
func Run(ctx context.Context, db *database.DB) ([]Issue, Counts, error) {
	issues := []Issue{}
	counts := Counts{}

	// Fetch all regions for building parent chains
	regionByID, err := fetchAllRegions(ctx, db)
	if err != nil {
		return nil, counts, err
	}

	// Check (a) Cities with bad geometry or state name mismatch
	cityIssues, cityCount, err := checkCityGeometry(ctx, db, regionByID)
	if err != nil {
		return nil, counts, err
	}
	issues = append(issues, cityIssues...)
	counts.CitiesWithBadGeometry = cityCount.BadGeometry
	counts.CitiesWithBadSuffix = cityCount.BadSuffix

	// Check (b) Regions with created_by whose parent doesn't contain them
	createdByIssues, createdByCount, err := checkCreatedByRegions(ctx, db, regionByID)
	if err != nil {
		return nil, counts, err
	}
	issues = append(issues, createdByIssues...)
	counts.RegionsNotContained = createdByCount

	// Check (c) County regions that share names
	countyIssues, countyCount, err := checkDuplicateCounties(ctx, db, regionByID)
	if err != nil {
		return nil, counts, err
	}
	issues = append(issues, countyIssues...)
	counts.DuplicateCountyNames = countyCount

	return issues, counts, nil
}

type regionInfo struct {
	ID       string
	Name     string
	Type     string
	ParentID *string
}

func fetchAllRegions(ctx context.Context, db *database.DB) (map[string]*regionInfo, error) {
	query := `
		SELECT id, name, region_type, parent_region_id
		FROM geographic_regions
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	regionByID := make(map[string]*regionInfo)
	for rows.Next() {
		var id, name, regionType string
		var parentID *string

		if err := rows.Scan(&id, &name, &regionType, &parentID); err != nil {
			rows.Close()
			return nil, err
		}
		regionByID[id] = &regionInfo{
			ID:       id,
			Name:     name,
			Type:     regionType,
			ParentID: parentID,
		}
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return regionByID, nil
}

type cityCounts struct {
	BadGeometry int
	BadSuffix   int
}

func checkCityGeometry(ctx context.Context, db *database.DB, regionByID map[string]*regionInfo) ([]Issue, cityCounts, error) {
	issues := []Issue{}
	counts := cityCounts{}

	query := `
		SELECT
			city.id,
			city.name,
			county.id AS county_id,
			county.name AS county_name,
			state.id AS state_id,
			state.name AS state_name,
			(city.geometry IS NOT NULL AND state.geometry IS NOT NULL AND
			 ST_Contains(state.geometry, ST_PointOnSurface(city.geometry))) AS state_contains_point,
			city.geometry IS NOT NULL AS has_city_geometry
		FROM geographic_regions city
		LEFT JOIN geographic_regions county ON city.parent_region_id = county.id
		LEFT JOIN geographic_regions state ON county.parent_region_id = state.id
		WHERE city.region_type = 'city'
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, counts, err
	}
	defer rows.Close()

	for rows.Next() {
		var cityID, cityName string
		var countyID, countyName, stateID, stateName sql.NullString
		var stateContainsPoint, hasCityGeometry sql.NullBool

		if err := rows.Scan(
			&cityID,
			&cityName,
			&countyID,
			&countyName,
			&stateID,
			&stateName,
			&stateContainsPoint,
			&hasCityGeometry,
		); err != nil {
			rows.Close()
			return nil, counts, err
		}

		// Check if city is geometrically contained by state (using point-on-surface)
		if hasCityGeometry.Bool && stateID.Valid && stateContainsPoint.Valid && !stateContainsPoint.Bool {
			parentChain := buildParentChain(cityID, regionByID)
			issues = append(issues, Issue{
				RegionID:    cityID,
				Type:        "city",
				Name:        cityName,
				ParentChain: parentChain,
				Reason:      fmt.Sprintf("city geometry not contained by state geometry (state: %s)", stateName.String),
			})
			counts.BadGeometry++
		}

		// Check state name suffix match (only if state exists and city name has a comma suffix)
		if stateID.Valid && hasCityGeometry.Bool {
			// Extract suffix (everything after the last comma)
			cityHasSuffix := false
			citySuffix := ""
			for i := len(cityName) - 1; i > 0; i-- {
				if cityName[i-1] == ',' {
					citySuffix = cityName[i:]
					cityHasSuffix = true
					break
				}
			}

			// Only flag if city has a suffix and it doesn't match the state
			if cityHasSuffix && ", "+stateName.String != ", "+citySuffix {
				parentChain := buildParentChain(cityID, regionByID)
				issues = append(issues, Issue{
					RegionID:    cityID,
					Type:        "city",
					Name:        cityName,
					ParentChain: parentChain,
					Reason:      fmt.Sprintf("city suffix \"%s\" does not match state name \"%s\"", citySuffix, stateName.String),
				})
				counts.BadSuffix++
			}
		}
	}

	if err := rows.Err(); err != nil {
		return nil, counts, err
	}

	return issues, counts, nil
}

func checkCreatedByRegions(ctx context.Context, db *database.DB, regionByID map[string]*regionInfo) ([]Issue, int, error) {
	issues := []Issue{}
	count := 0

	query := `
		SELECT
			region.id,
			region.name,
			region.region_type,
			parent.id AS parent_id,
			parent.name AS parent_name,
			(region.geometry IS NOT NULL AND parent.geometry IS NOT NULL AND
			 ST_Contains(parent.geometry, region.geometry)) AS parent_contains
		FROM geographic_regions region
		JOIN geographic_regions parent ON region.parent_region_id = parent.id
		WHERE region.created_by IS NOT NULL
		AND region.geometry IS NOT NULL
		AND parent.geometry IS NOT NULL
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	for rows.Next() {
		var regionID, regionName, regionType, parentID, parentName string
		var parentContains sql.NullBool

		if err := rows.Scan(
			&regionID,
			&regionName,
			&regionType,
			&parentID,
			&parentName,
			&parentContains,
		); err != nil {
			rows.Close()
			return nil, 0, err
		}

		// Check if parent contains the region
		if parentContains.Valid && !parentContains.Bool {
			parentChain := buildParentChain(regionID, regionByID)
			issues = append(issues, Issue{
				RegionID:    regionID,
				Type:        regionType,
				Name:        regionName,
				ParentChain: parentChain,
				Reason:      fmt.Sprintf("region geometry not contained by parent %s (%s)", parentName, parentID),
			})
			count++
		}
	}

	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	return issues, count, nil
}

func checkDuplicateCounties(ctx context.Context, db *database.DB, regionByID map[string]*regionInfo) ([]Issue, int, error) {
	issues := []Issue{}
	count := 0

	query := `
		SELECT id, name
		FROM geographic_regions
		WHERE region_type = 'county'
		ORDER BY name, id
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	countyNames := make(map[string][]string) // name -> list of IDs
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return nil, 0, err
		}
		countyNames[name] = append(countyNames[name], id)
	}

	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	for name, ids := range countyNames {
		if len(ids) > 1 {
			for _, id := range ids {
				parentChain := buildParentChain(id, regionByID)
				issues = append(issues, Issue{
					RegionID:    id,
					Type:        "county",
					Name:        name,
					ParentChain: parentChain,
					Reason:      fmt.Sprintf("county name shared with %d other counties", len(ids)-1),
				})
				count++
			}
		}
	}

	return issues, count, nil
}

func buildParentChain(regionID string, regionByID map[string]*regionInfo) string {
	chain := []string{}
	current := regionID

	for current != "" {
		region, exists := regionByID[current]
		if !exists {
			break
		}
		chain = append([]string{fmt.Sprintf("%s (%s)", region.Name, region.Type)}, chain...)

		if region.ParentID == nil {
			break
		}
		current = *region.ParentID
	}

	if len(chain) == 0 {
		return regionID
	}

	return fmt.Sprintf("%s [id: %s]", fmt.Sprintf("%s", chain[0]), regionID)
}
