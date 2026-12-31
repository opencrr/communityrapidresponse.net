package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestMigration063_UpDown(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	const scratch = "gi_mig063_scratch"

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch) })

	// Pre-063 shape (migration 036), on a scratch table. The key name matches what
	// the renamed migration drops.
	exec("CREATE TABLE " + scratch + ` (
		id CHAR(36) PRIMARY KEY,
		group_id CHAR(36) NOT NULL,
		user_id CHAR(36) NOT NULL,
		invited_by CHAR(36) NULL,
		status ENUM('pending', 'accepted', 'declined', 'expired') NOT NULL DEFAULT 'pending',
		created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
		expires_at TIMESTAMP NULL,
		responded_at TIMESTAMP NULL,
		UNIQUE KEY uk_` + scratch + `_pending (group_id, user_id, status),
		INDEX idx_` + scratch + `_user (user_id),
		CONSTRAINT fk_` + scratch + `_group FOREIGN KEY (group_id) REFERENCES ` + "`groups`" + `(id) ON DELETE CASCADE,
		CONSTRAINT fk_` + scratch + `_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
		CONSTRAINT fk_` + scratch + `_invited_by FOREIGN KEY (invited_by) REFERENCES users(id) ON DELETE SET NULL
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	run := func(file string) {
		t.Helper()
		for _, s := range migrationStatements(t, file, "group_invitations", scratch) {
			exec(s)
		}
	}
	g := govGroup(t, db)
	u := govUser(t, db, "mu", "")
	by := govUser(t, db, "mb", "")

	run("../../migrations/063_group_invitations_cancelled.up.sql")

	insert := func(status, createdAt string) string {
		id := uuid.New().String()
		exec("INSERT INTO "+scratch+" (id, group_id, user_id, invited_by, status, created_at) VALUES (?, ?, ?, ?, ?, "+createdAt+")",
			id, g, u, by, status)
		return id
	}
	oldDeclined := insert("declined", "'2026-01-01 00:00:00'")
	newDeclined := insert("declined", "'2026-02-01 00:00:00'")
	insert("cancelled", "'2026-03-01 00:00:00'")
	insert("cancelled", "'2026-03-02 00:00:00'")
	insert("pending", "'2026-04-01 00:00:00'")
	if _, err := db.ExecContext(ctx, "INSERT INTO "+scratch+" (id, group_id, user_id, status) VALUES (?, ?, ?, 'pending')", uuid.New().String(), g, u); err == nil {
		t.Error("a second pending row for the same group and user should be rejected")
	}

	run("../../migrations/063_group_invitations_cancelled.down.sql")
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+scratch+" WHERE status = 'declined'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("declined rows after down = %d, want 1", n)
	}
	var remaining string
	if err := db.QueryRowContext(ctx, "SELECT id FROM "+scratch+" WHERE status = 'declined'").Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != newDeclined || remaining == oldDeclined {
		t.Errorf("remaining declined row = %s, want the newest %s", remaining, newDeclined)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO "+scratch+" (id, group_id, user_id, status) VALUES (?, ?, ?, 'cancelled')", uuid.New().String(), g, u); err == nil {
		t.Error("cancelled should not be a valid status after down")
	}

	// Re-applying up after down works.
	run("../../migrations/063_group_invitations_cancelled.up.sql")
}
