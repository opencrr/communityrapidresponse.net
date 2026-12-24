package database

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
)

// migrateStatements058 reads migration 058 file and returns its statements,
// rewriting table names to use scratch variants
func migrateStatements058(t *testing.T, path string, tableReplacements map[string]string) []string {
	t.Helper()
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed test path
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "--") {
			continue
		}
		lines = append(lines, l)
	}
	var out []string
	for _, s := range strings.Split(strings.Join(lines, "\n"), ";") {
		if s = strings.TrimSpace(s); s != "" {
			stmt := s
			for old, new := range tableReplacements {
				stmt = strings.ReplaceAll(stmt, old, new)
			}
			out = append(out, stmt)
		}
	}
	return out
}

func TestMigration058_ForeignKeyNullability(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Scratch table names
	scratchTables := map[string]string{
		"geographic_regions":      "m058_geographic_regions",
		"encrypted_secrets":       "m058_encrypted_secrets",
		"secret_update_proposals": "m058_secret_update_proposals",
		"meshtastic_channels":     "m058_meshtastic_channels",
		"deletion_proposals":      "m058_deletion_proposals",
	}

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}

	// Clean up scratch tables
	for _, name := range scratchTables {
		_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+name)
	}
	t.Cleanup(func() {
		for _, name := range scratchTables {
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+name)
		}
	})

	// Create scratch tables with pre-058 schema (NOT NULL columns, FK without ON DELETE action)
	exec("CREATE TABLE " + scratchTables["geographic_regions"] + ` (
		id CHAR(36) PRIMARY KEY,
		name VARCHAR(255) NOT NULL,
		region_type VARCHAR(50) NOT NULL,
		parent_region_id CHAR(36) NULL,
		created_by CHAR(36) NULL,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (created_by) REFERENCES users(id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	exec("CREATE TABLE " + scratchTables["encrypted_secrets"] + ` (
		id CHAR(36) PRIMARY KEY,
		secret_type VARCHAR(50) NOT NULL,
		signal_group_id CHAR(36) NULL,
		encrypted_payload TEXT NOT NULL,
		encryption_iv CHAR(24) NOT NULL,
		updated_by CHAR(36) NOT NULL,
		updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (updated_by) REFERENCES users(id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	exec("CREATE TABLE " + scratchTables["secret_update_proposals"] + ` (
		id CHAR(36) PRIMARY KEY,
		encrypted_secret_id CHAR(36) NOT NULL,
		region_id CHAR(36) NULL,
		school_id CHAR(36) NULL,
		district_id CHAR(36) NULL,
		proposed_by CHAR(36) NOT NULL,
		encrypted_payload TEXT NOT NULL,
		encryption_iv CHAR(24) NOT NULL,
		reason TEXT NULL,
		status VARCHAR(50) NOT NULL DEFAULT 'pending',
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		expires_at TIMESTAMP NOT NULL,
		resolved_at TIMESTAMP NULL,
		finalized_at TIMESTAMP NULL,
		FOREIGN KEY (proposed_by) REFERENCES users(id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	exec("CREATE TABLE " + scratchTables["meshtastic_channels"] + ` (
		id CHAR(36) PRIMARY KEY,
		region_id CHAR(36) NULL,
		school_id CHAR(36) NULL,
		district_id CHAR(36) NULL,
		channel_name VARCHAR(255) NOT NULL,
		description TEXT,
		is_active BOOLEAN DEFAULT TRUE,
		created_by CHAR(36) NOT NULL,
		created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (created_by) REFERENCES users(id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	exec("CREATE TABLE " + scratchTables["deletion_proposals"] + ` (
		id CHAR(36) PRIMARY KEY,
		asset_type VARCHAR(50) NOT NULL,
		asset_id CHAR(36) NOT NULL,
		proposed_by CHAR(36) NULL,
		status VARCHAR(50) NOT NULL DEFAULT 'pending',
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		FOREIGN KEY (proposed_by) REFERENCES users(id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	// Run migration 058 up
	for _, s := range migrateStatements058(t, "../../migrations/058_account_deletion_foreign_keys.up.sql", map[string]string{
		"geographic_regions":      scratchTables["geographic_regions"],
		"encrypted_secrets":       scratchTables["encrypted_secrets"],
		"secret_update_proposals": scratchTables["secret_update_proposals"],
		"meshtastic_channels":     scratchTables["meshtastic_channels"],
		"deletion_proposals":      scratchTables["deletion_proposals"],
	}) {
		exec(s)
	}

	// Verify columns are now nullable and have ON DELETE SET NULL
	checkConstraint := func(table, column string, shouldBeNullable bool) {
		t.Helper()
		query := `
			SELECT IS_NULLABLE, DELETE_RULE
			FROM information_schema.COLUMNS c
			LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS rc ON c.TABLE_SCHEMA = rc.TABLE_SCHEMA AND c.TABLE_NAME = rc.TABLE_NAME AND c.COLUMN_NAME = rc.COLUMN_NAME AND rc.REFERENCED_TABLE_NAME = 'users'
			WHERE c.TABLE_SCHEMA = DATABASE() AND c.TABLE_NAME = ? AND c.COLUMN_NAME = ?
		`
		var isNullable string
		var deleteRule sql.NullString
		if err := db.QueryRowContext(ctx, query, table, column).Scan(&isNullable, &deleteRule); err != nil {
			t.Fatalf("query constraint for %s.%s: %v", table, column, err)
		}
		if shouldBeNullable && isNullable != "YES" {
			t.Errorf("%s.%s should be nullable (YES), got %s", table, column, isNullable)
		}
		if !deleteRule.Valid || deleteRule.String != "SET NULL" {
			t.Errorf("%s.%s should have DELETE_RULE=SET NULL, got %v", table, column, deleteRule)
		}
	}

	checkConstraint(scratchTables["geographic_regions"], "created_by", false)
	checkConstraint(scratchTables["encrypted_secrets"], "updated_by", false)
	checkConstraint(scratchTables["secret_update_proposals"], "proposed_by", false)
	checkConstraint(scratchTables["meshtastic_channels"], "created_by", false)
	checkConstraint(scratchTables["deletion_proposals"], "proposed_by", false)

	// Run migration 058 down
	for _, s := range migrateStatements058(t, "../../migrations/058_account_deletion_foreign_keys.down.sql", map[string]string{
		"geographic_regions":      scratchTables["geographic_regions"],
		"encrypted_secrets":       scratchTables["encrypted_secrets"],
		"secret_update_proposals": scratchTables["secret_update_proposals"],
		"meshtastic_channels":     scratchTables["meshtastic_channels"],
		"deletion_proposals":      scratchTables["deletion_proposals"],
	}) {
		exec(s)
	}

	// Verify foreign keys are restored to no ON DELETE action (RESTRICT)
	checkDeleteRule := func(table, column, expectedRule string) {
		t.Helper()
		query := `
			SELECT DELETE_RULE
			FROM information_schema.REFERENTIAL_CONSTRAINTS
			WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ? AND REFERENCED_TABLE_NAME = 'users'
		`
		var deleteRule string
		if err := db.QueryRowContext(ctx, query, table, column).Scan(&deleteRule); err != nil {
			t.Fatalf("query delete rule for %s.%s: %v", table, column, err)
		}
		if deleteRule != expectedRule {
			t.Errorf("%s.%s DELETE_RULE should be %s, got %s", table, column, expectedRule, deleteRule)
		}
	}

	checkDeleteRule(scratchTables["geographic_regions"], "created_by", "RESTRICT")
	checkDeleteRule(scratchTables["encrypted_secrets"], "updated_by", "RESTRICT")
	checkDeleteRule(scratchTables["secret_update_proposals"], "proposed_by", "RESTRICT")
	checkDeleteRule(scratchTables["meshtastic_channels"], "created_by", "RESTRICT")
	checkDeleteRule(scratchTables["deletion_proposals"], "proposed_by", "RESTRICT")

	// Re-apply migration 058 up - should be idempotent
	for _, s := range migrateStatements058(t, "../../migrations/058_account_deletion_foreign_keys.up.sql", map[string]string{
		"geographic_regions":      scratchTables["geographic_regions"],
		"encrypted_secrets":       scratchTables["encrypted_secrets"],
		"secret_update_proposals": scratchTables["secret_update_proposals"],
		"meshtastic_channels":     scratchTables["meshtastic_channels"],
		"deletion_proposals":      scratchTables["deletion_proposals"],
	}) {
		exec(s)
	}

	// Verify constraints are still SET NULL
	checkConstraint(scratchTables["geographic_regions"], "created_by", false)
	checkConstraint(scratchTables["encrypted_secrets"], "updated_by", false)
	checkConstraint(scratchTables["secret_update_proposals"], "proposed_by", false)
	checkConstraint(scratchTables["meshtastic_channels"], "created_by", false)
	checkConstraint(scratchTables["deletion_proposals"], "proposed_by", false)
}
