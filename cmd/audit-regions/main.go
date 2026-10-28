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
)

func main() {
	envFlag := flag.String("env", "dev", "Environment: dev, test, or staging")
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

	slog.Info("connected to database, starting audit...", "env", *envFlag)

	// Run the audit
	issues, counts, err := audit.Run(ctx, db)
	if err != nil {
		slog.Error("audit failed", "error", err)
		os.Exit(1)
	}

	// Print results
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
