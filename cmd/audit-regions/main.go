package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"

	"github.com/opencrr/communityrapidresponse.net/internal/audit"
	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

func main() {
	envFlag := flag.String("env", "dev", "Environment: dev, test, or staging")
	applyFlag := flag.Bool("apply", false, "Apply repairs (default: dry-run)")
	flag.Parse()

	ctx := context.Background()
	cfg := config.Load()

	db, err := database.New(&cfg.Database)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			log.Printf("error closing database: %v", err)
		}
	}()

	slog.Info("connected to database, starting audit...", "env", *envFlag, "apply", *applyFlag)

	if *applyFlag {
		mapboxService := services.NewMapboxService(&cfg.Mapbox)
		result, err := audit.RepairWithApply(ctx, db, mapboxService, audit.RepairOptions{})
		if err != nil {
			slog.Error("repair failed", "error", err)
			os.Exit(1)
		}
		printRepairResults(result)
		if len(result.Errors) > 0 {
			os.Exit(1)
		}
		return
	}

	// Dry-run: read-only audit
	issues, counts, err := audit.Run(ctx, db)
	if err != nil {
		slog.Error("audit failed", "error", err)
		os.Exit(1)
	}
	printResults(issues, counts)
}

func printResults(issues []audit.Issue, counts audit.Counts) {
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
	fmt.Printf("Cities with bad geometry: %d\n", counts.CitiesWithBadGeometry)
	fmt.Printf("Cities with bad state suffix: %d\n", counts.CitiesWithBadSuffix)
	fmt.Printf("Cities with unresolvable city→county→state chain: %d\n", counts.CitiesWithBrokenChain)
	fmt.Printf("Regions not contained by parent: %d\n", counts.RegionsNotContained)
	fmt.Printf("Duplicate county names: %d\n", counts.DuplicateCountyNames)
	fmt.Printf("Total issues: %d\n", len(issues))
}

func printRepairResults(result *audit.RepairResult) {
	fmt.Println("\n========== REPAIR RESULTS ==========")

	if len(result.Repaired) > 0 {
		fmt.Printf("✅ Repaired %d cities:\n", len(result.Repaired))
		for _, id := range result.Repaired {
			fmt.Printf("  - %s\n", id)
		}
	}

	if len(result.NoOp) > 0 {
		fmt.Printf("ℹ️  %d flagged cities already under the correct state (no change made)\n", len(result.NoOp))
	}

	if len(result.Skipped) > 0 {
		fmt.Printf("⚠️  Skipped %d cities (require manual review):\n", len(result.Skipped))
		for _, reason := range result.Skipped {
			fmt.Printf("  - %s\n", reason)
		}
	}

	if len(result.Errors) > 0 {
		fmt.Printf("❌ Errors repairing %d cities (rolled back):\n", len(result.Errors))
		for _, err := range result.Errors {
			fmt.Printf("  - %s\n", err)
		}
	}

	if len(result.ReviewMemberships) > 0 {
		fmt.Printf("⚠️  Kept %d old county/state memberships of unknown provenance (require manual review):\n", len(result.ReviewMemberships))
		for _, m := range result.ReviewMemberships {
			fmt.Printf("  - %s\n", m)
		}
	}

	if len(result.Repaired) == 0 && len(result.Skipped) == 0 && len(result.Errors) == 0 {
		fmt.Println("ℹ️  No repairs needed")
	}

	// Categories (b) and (c) are report-only: print their per-region detail.
	manual := 0
	for _, issue := range result.Issues {
		if issue.Category != "b" && issue.Category != "c" {
			continue
		}
		if manual == 0 {
			fmt.Println("\n========== REPORT-ONLY FINDINGS (MANUAL REVIEW REQUIRED) ==========")
			fmt.Println("Categories (b) and (c) are never modified by --apply; review each region by hand.")
		}
		manual++
		fmt.Printf("\n[%s] Region ID: %s\nType: %s\nName: %s\nParent Chain: %s\nReason: %s\n",
			issue.Category, issue.RegionID, issue.Type, issue.Name, issue.ParentChain, issue.Reason)
	}

	fmt.Println("\n========== ISSUE CATEGORIES ==========")
	fmt.Printf("Cities with bad geometry (category a): %d\n", result.Counts.CitiesWithBadGeometry)
	fmt.Printf("Cities with bad state suffix (category a): %d\n", result.Counts.CitiesWithBadSuffix)
	fmt.Printf("Regions not contained by parent (category b - manual review): %d\n", result.Counts.RegionsNotContained)
	fmt.Printf("Duplicate county names (category c - manual review): %d\n", result.Counts.DuplicateCountyNames)
}
