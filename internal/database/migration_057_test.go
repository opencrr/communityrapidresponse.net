package database

import (
	"context"
	"os"
	"strings"
	"testing"
)

// migrationStatements reads a migration file and returns its statements with
// the group_blocked_users table renamed to scratch (this also renames the
// constraint and index names that embed it), so the migration can be exercised
// without altering the shared table other tests use.
func migrationStatements(t *testing.T, path, scratch string) []string {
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
			out = append(out, strings.ReplaceAll(s, "group_blocked_users", scratch))
		}
	}
	return out
}

func TestMigration057_UpDown(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const scratch = "gbu_mig057_scratch"

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch) })

	// Pre-057 shape (migration 049), on a scratch table.
	exec("CREATE TABLE " + scratch + ` (
		id CHAR(36) PRIMARY KEY,
		group_id CHAR(36) NOT NULL,
		user_id CHAR(36) NOT NULL,
		blocked_by CHAR(36) NULL,
		reason VARCHAR(500) NULL,
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		UNIQUE KEY uk_` + scratch + ` (group_id, user_id),
		CONSTRAINT fk_` + scratch + `_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	run := func(file string) {
		t.Helper()
		for _, s := range migrationStatements(t, file, scratch) {
			exec(s)
		}
	}
	run("../../migrations/057_group_bans_survive_deletion.up.sql")

	// After up: NULL user_id and the new columns are allowed; multiple NULLs coexist.
	exec("INSERT INTO " + scratch + " (id, group_id, user_id, email_fingerprint, orphaned_at) VALUES ('m1', 'g1', NULL, 'hmac:x', NOW())")
	exec("INSERT INTO " + scratch + " (id, group_id, user_id, email_fingerprint, orphaned_at) VALUES ('m2', 'g1', NULL, 'hmac:y', NOW())")

	// Down must drop orphaned rows, then restore NOT NULL.
	run("../../migrations/057_group_bans_survive_deletion.down.sql")
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+scratch).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("down migration should delete orphaned rows, %d remain", n)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO "+scratch+" (id, group_id, user_id) VALUES ('m3', 'g1', NULL)"); err == nil {
		t.Error("user_id should be NOT NULL after down migration")
	}
	if _, err := db.ExecContext(ctx, "SELECT email_fingerprint FROM "+scratch); err == nil {
		t.Error("email_fingerprint should be gone after down migration")
	}

	// Re-applying up after down works.
	run("../../migrations/057_group_bans_survive_deletion.up.sql")
}
