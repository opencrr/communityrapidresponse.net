package database

import (
	"context"
	"os"
	"strings"
	"testing"
)

// migrationStatements059 reads migration 059 and returns its statements with
// the verification_requests table renamed to scratch.
func migrationStatements059(t *testing.T, path, scratch string) []string {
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
			out = append(out, strings.ReplaceAll(s, "verification_requests", scratch))
		}
	}
	return out
}

func TestMigration059_UpDown(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const scratch = "vr_mig059_scratch"

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch) })

	// Pre-059 shape (migration 058 or earlier), on a scratch table.
	// postgrid_request_id is NOT NULL
	exec("CREATE TABLE " + scratch + ` (
		id CHAR(36) PRIMARY KEY,
		user_id CHAR(36) NOT NULL,
		region_id CHAR(36) NULL,
		verification_code VARCHAR(32) NOT NULL,
		status VARCHAR(32) NOT NULL,
		postgrid_request_id VARCHAR(255) NOT NULL,
		boundary_type VARCHAR(32),
		boundary_name VARCHAR(255),
		boundary_state VARCHAR(2),
		postcard_ref VARCHAR(255) NULL,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		expires_at TIMESTAMP NOT NULL,
		verified_at TIMESTAMP NULL,
		failed_verification_attempts INT DEFAULT 0,
		UNIQUE KEY uk_` + scratch + `_code (verification_code)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	run := func(file string) {
		t.Helper()
		for _, s := range migrationStatements059(t, file, scratch) {
			exec(s)
		}
	}

	run("../../migrations/059_verification_retention.up.sql")

	// After up: NULL postgrid_request_id is allowed
	exec("INSERT INTO " + scratch + " (id, user_id, verification_code, status, postgrid_request_id, boundary_type, boundary_name, boundary_state, expires_at) VALUES ('m1', 'user1', 'code1', 'verified', NULL, 'city', 'Test City', 'TS', NOW())")
	exec("INSERT INTO " + scratch + " (id, user_id, verification_code, status, postgrid_request_id, boundary_type, boundary_name, boundary_state, expires_at) VALUES ('m2', 'user1', 'code2', 'mailed', 'mock_id', 'city', 'Test City', 'TS', NOW())")

	// Down must set any NULL values to empty string, then restore NOT NULL
	run("../../migrations/059_verification_retention.down.sql")

	// Check that NULL was converted to empty string
	var postgridID string
	if err := db.QueryRowContext(ctx, "SELECT postgrid_request_id FROM "+scratch+" WHERE id = 'm1'").Scan(&postgridID); err != nil {
		t.Fatal(err)
	}
	if postgridID != "" {
		t.Errorf("down migration should convert NULL to empty string, got %q", postgridID)
	}

	// Check that inserting NULL fails (column is NOT NULL)
	if _, err := db.ExecContext(ctx, "INSERT INTO "+scratch+" (id, user_id, verification_code, status, postgrid_request_id, boundary_type, boundary_name, boundary_state, expires_at) VALUES ('m3', 'user1', 'code3', 'pending', NULL, 'city', 'Test City', 'TS', NOW())"); err == nil {
		t.Error("postgrid_request_id should be NOT NULL after down migration")
	}

	// Re-applying up after down works
	run("../../migrations/059_verification_retention.up.sql")

	// Verify NULL can be inserted again
	exec("INSERT INTO " + scratch + " (id, user_id, verification_code, status, postgrid_request_id, boundary_type, boundary_name, boundary_state, expires_at) VALUES ('m4', 'user1', 'code4', 'verified', NULL, 'city', 'Test City', 'TS', NOW())")
}
