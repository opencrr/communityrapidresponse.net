package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"strings"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
)

type RegionInfo struct {
	ID             string
	Name           string
	Type           string
	ParentID       *string
	ParentName     *string
	ParentType     *string
	CreatedBy      *string
	GeometryExists bool
}

type AuditIssue struct {
	RegionID   string
	Type       string
	Name       string
	ParentChain string
	Reason     string
}

func main() {
	envFlag := flag.String("env", "dev", "Environment: dev, test, or staging")
	flag.Parse()

	ctx := context.Background()
	cfg := config.Load()

	db, err := database.New(&cfg.Database)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer func() { _ = db.Close() }()

	slog.Info("connected to database, starting audit...", "env", *envFlag)

	// Run the audit
	issues, counts := runAudit(ctx, db)

	// Print results
	printResults(issues, counts)
}

// RunAudit performs the complete audit and returns issues and counts
// This function is exported for testing
func runAudit(ctx context.Context, db *database.DB) ([]AuditIssue, map[string]int) {
	issues := make([]AuditIssue, 0)
	counts := map[string]int{
		"cities_with_bad_geometry": 0,
		"cities_with_bad_suffix":   0,
		"regions_not_contained":    0,
		"duplicate_county_names":   0,
	}

	// Fetch all regions with their geometry
	regions, err := fetchAllRegions(ctx, db)
	if err != nil {
		slog.Error("failed to fetch regions", "error", err)
		return issues, counts
	}

	// Build region lookup maps
	regionByID := make(map[string]*RegionInfo)
	for _, region := range regions {
		regionByID[region.ID] = region
	}

	// Check (a) Cities with bad geometry or state name mismatch
	issues, counts = checkCityGeometry(ctx, db, regions, regionByID, issues, counts)

	// Check (b) Regions with created_by whose parent doesn't contain them
	issues, counts = checkCreatedByRegions(ctx, db, regions, regionByID, issues, counts)

	// Check (c) County regions that share names
	issues, counts = checkDuplicateCounties(regions, issues, counts)

	return issues, counts
}

func fetchAllRegions(ctx context.Context, db *database.DB) ([]*RegionInfo, error) {
	query := `
		SELECT
			gr.id,
			gr.name,
			gr.region_type,
			gr.parent_region_id,
			parent.name AS parent_name,
			parent.region_type AS parent_type,
			gr.created_by,
			gr.geometry IS NOT NULL AS has_geometry
		FROM geographic_regions gr
		LEFT JOIN geographic_regions parent ON gr.parent_region_id = parent.id
		ORDER BY gr.created_at
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var regions []*RegionInfo
	for rows.Next() {
		region := &RegionInfo{}
		err := rows.Scan(
			&region.ID,
			&region.Name,
			&region.Type,
			&region.ParentID,
			&region.ParentName,
			&region.ParentType,
			&region.CreatedBy,
			&region.GeometryExists,
		)
		if err != nil {
			return nil, err
		}
		regions = append(regions, region)
	}

	return regions, rows.Err()
}

func checkCityGeometry(ctx context.Context, db *database.DB, regions []*RegionInfo, regionByID map[string]*RegionInfo, issues []AuditIssue, counts map[string]int) ([]AuditIssue, map[string]int) {
	query := `
		SELECT
			city.id,
			city.name,
			county.id AS county_id,
			county.name AS county_name,
			state.id AS state_id,
			state.name AS state_name,
			(city.geometry IS NOT NULL AND state.geometry IS NOT NULL AND
			 ST_Contains(state.geometry, city.geometry)) AS state_contains_city,
			(city.geometry IS NOT NULL AND county.geometry IS NOT NULL AND
			 state.geometry IS NOT NULL AND ST_Contains(county.geometry, city.geometry) AND
			 ST_Contains(state.geometry, city.geometry)) AS full_chain_contains,
			city.geometry IS NOT NULL AS has_city_geometry
		FROM geographic_regions city
		LEFT JOIN geographic_regions county ON city.parent_region_id = county.id AND county.region_type = 'county'
		LEFT JOIN geographic_regions state ON county.parent_region_id = state.id AND state.region_type = 'state'
		WHERE city.region_type = 'city'
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		log.Printf("error checking city geometry: %v", err)
		return issues, counts
	}
	defer rows.Close()

	for rows.Next() {
		var cityID, cityName, countyName, stateName string
		var countyID, stateID sql.NullString
		var stateContains, fullChainContains, hasCityGeometry sql.NullBool

		err := rows.Scan(
			&cityID,
			&cityName,
			&countyID,
			&countyName,
			&stateID,
			&stateName,
			&stateContains,
			&fullChainContains,
			&hasCityGeometry,
		)
		if err != nil {
			log.Printf("error scanning city geometry row: %v", err)
			continue
		}

		// Check if city is geometrically contained by state
		if hasCityGeometry.Bool && stateID.Valid && stateContains.Valid && !stateContains.Bool {
			parentChain := buildParentChain(cityID, regionByID)
			issue := AuditIssue{
				RegionID:    cityID,
				Type:        "city",
				Name:        cityName,
				ParentChain: parentChain,
				Reason:      fmt.Sprintf("city geometry not contained by state geometry (state: %s)", stateName),
			}
			issues = append(issues, issue)
			counts["cities_with_bad_geometry"]++
			continue
		}

		// Check state name suffix match
		if stateID.Valid && !strings.HasSuffix(cityName, ", "+stateName) {
			parentChain := buildParentChain(cityID, regionByID)
			issue := AuditIssue{
				RegionID:    cityID,
				Type:        "city",
				Name:        cityName,
				ParentChain: parentChain,
				Reason:      fmt.Sprintf("city name does not end with \", %s\" (state: %s)", stateName, stateName),
			}
			issues = append(issues, issue)
			counts["cities_with_bad_suffix"]++
		}
	}

	return issues, counts
}

func checkCreatedByRegions(ctx context.Context, db *database.DB, regions []*RegionInfo, regionByID map[string]*RegionInfo, issues []AuditIssue, counts map[string]int) ([]AuditIssue, map[string]int) {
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
		log.Printf("error checking created_by regions: %v", err)
		return issues, counts
	}
	defer rows.Close()

	for rows.Next() {
		var regionID, regionName, regionType, parentID, parentName string
		var parentContains sql.NullBool

		err := rows.Scan(
			&regionID,
			&regionName,
			&regionType,
			&parentID,
			&parentName,
			&parentContains,
		)
		if err != nil {
			log.Printf("error scanning created_by region row: %v", err)
			continue
		}

		// Check if parent contains the region
		if parentContains.Valid && !parentContains.Bool {
			parentChain := buildParentChain(regionID, regionByID)
			issue := AuditIssue{
				RegionID:    regionID,
				Type:        regionType,
				Name:        regionName,
				ParentChain: parentChain,
				Reason:      fmt.Sprintf("region geometry not contained by parent %s (%s)", parentName, parentID),
			}
			issues = append(issues, issue)
			counts["regions_not_contained"]++
		}
	}

	return issues, counts
}

func checkDuplicateCounties(regions []*RegionInfo, issues []AuditIssue, counts map[string]int) ([]AuditIssue, map[string]int) {
	countyNames := make(map[string][]string) // name -> list of IDs
	for _, region := range regions {
		if region.Type == "county" {
			countyNames[region.Name] = append(countyNames[region.Name], region.ID)
		}
	}

	for name, ids := range countyNames {
		if len(ids) > 1 {
			// Multiple counties with same name - report each one
			for _, id := range ids {
				for _, region := range regions {
					if region.ID == id {
						parentChain := buildParentChain(id, make(map[string]*RegionInfo))
						issue := AuditIssue{
							RegionID:    id,
							Type:        "county",
							Name:        name,
							ParentChain: parentChain,
							Reason:      fmt.Sprintf("county name shared with %d other counties", len(ids)-1),
						}
						issues = append(issues, issue)
						counts["duplicate_county_names"]++
						break
					}
				}
			}
		}
	}

	return issues, counts
}

func buildParentChain(regionID string, regionByID map[string]*RegionInfo) string {
	// Since we need to fetch parent chain from DB, return the ID for now
	// A more complete implementation would trace the parent hierarchy
	return regionID
}

func printResults(issues []AuditIssue, counts map[string]int) {
	fmt.Println("\n========== AUDIT RESULTS ==========")

	if len(issues) == 0 {
		fmt.Println("✅ No issues found")
	} else {
		fmt.Println("Issues found:")
		for _, issue := range issues {
			fmt.Printf("\nRegion ID: %s\n", issue.RegionID)
			fmt.Printf("Type: %s\n", issue.Type)
			fmt.Printf("Name: %s\n", issue.Name)
			fmt.Printf("Parent Chain: %s\n", issue.ParentChain)
			fmt.Printf("Reason: %s\n", issue.Reason)
		}
	}

	fmt.Println("\n========== COUNTS ==========")
	fmt.Printf("Cities with bad geometry: %d\n", counts["cities_with_bad_geometry"])
	fmt.Printf("Cities with bad state suffix: %d\n", counts["cities_with_bad_suffix"])
	fmt.Printf("Regions not contained by parent: %d\n", counts["regions_not_contained"])
	fmt.Printf("Duplicate county names: %d\n", counts["duplicate_county_names"])
	fmt.Printf("Total issues: %d\n", len(issues))
}
