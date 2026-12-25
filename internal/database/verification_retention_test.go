package database

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func createRetentionUser(t *testing.T, db *DB) string {
	t.Helper()
	id := uuid.New().String()
	_, err := db.ExecContext(context.Background(), `
		INSERT INTO users (id, username, email, password_hash, verification_tier,
		                   postcard_verified, vouch_verified, is_superuser,
		                   mfa_enabled, mfa_setup_required, email_verified, email_normalized, created_at)
		VALUES (?, ?, ?, 'x', 0, FALSE, FALSE, FALSE, FALSE, TRUE, FALSE, ?, NOW())
	`, id, "ret_"+id[:8], id[:8]+"@retention.test", id[:8]+"@retention.test")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", id) })
	return id
}

func createRetentionRequest(t *testing.T, db *DB, repo *VerificationRepository, userID string, status models.VerificationStatus, age time.Duration) *models.VerificationRequest {
	t.Helper()
	req := &models.VerificationRequest{
		UserID: userID, VerificationCode: strings.ReplaceAll(uuid.New().String(), "-", "")[:16],
		Status: status, PostgridRequestID: "lob_" + uuid.New().String()[:8],
		BoundaryType: "city", BoundaryName: "X", BoundaryState: "Y",
	}
	if err := repo.CreateVerificationRequest(context.Background(), req); err != nil {
		t.Fatalf("create request: %v", err)
	}
	// Create methods overwrite created_at, so set it by SQL.
	if _, err := db.ExecContext(context.Background(),
		"UPDATE verification_requests SET created_at = ? WHERE id = ?", time.Now().UTC().Add(-age), req.ID); err != nil {
		t.Fatalf("set created_at: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM verification_requests WHERE id = ?", req.ID)
	})
	return req
}

func TestVerificationRepository_UpdatePostgridRequestID_SkipsVerified(t *testing.T) {
	db := testDB(t)
	repo := NewVerificationRepository(db)
	userID := createRetentionUser(t, db)
	ctx := context.Background()

	verified := createRetentionRequest(t, db, repo, userID, models.VerificationStatusMailed, time.Hour)
	if err := repo.MarkVerified(ctx, verified.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdatePostgridRequestID(ctx, verified.ID, "late_id"); err != nil {
		t.Fatal(err)
	}
	var id sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT postgrid_request_id FROM verification_requests WHERE id = ?", verified.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id.Valid {
		t.Errorf("verified row ID should stay NULL, got %q", id.String)
	}

	mailed := createRetentionRequest(t, db, repo, userID, models.VerificationStatusMailed, time.Hour)
	if err := repo.UpdatePostgridRequestID(ctx, mailed.ID, "new_id"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT postgrid_request_id FROM verification_requests WHERE id = ?", mailed.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id.String != "new_id" {
		t.Errorf("mailed row ID should be set, got %q", id.String)
	}
}

func TestVerificationRepository_DeleteOlderThan(t *testing.T) {
	db := testDB(t)
	repo := NewVerificationRepository(db)
	userID := createRetentionUser(t, db)
	ctx := context.Background()

	old := createRetentionRequest(t, db, repo, userID, models.VerificationStatusMailed, 32*24*time.Hour)
	recent := createRetentionRequest(t, db, repo, userID, models.VerificationStatusMailed, 29*24*time.Hour)

	if _, err := repo.DeleteOlderThan(ctx, 31*24*time.Hour); err != nil {
		t.Fatal(err)
	}

	var n int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM verification_requests WHERE id = ?", old.ID).Scan(&n)
	if n != 0 {
		t.Error("32-day-old request should be deleted")
	}
	var id string
	if err := db.QueryRowContext(ctx, "SELECT postgrid_request_id FROM verification_requests WHERE id = ?", recent.ID).Scan(&id); err != nil {
		t.Fatalf("29-day-old request should be kept: %v", err)
	}
	if id != recent.PostgridRequestID {
		t.Errorf("kept request ID changed: %q != %q", id, recent.PostgridRequestID)
	}
}

func TestPasswordResetRepository_CleanupExpired_Retention(t *testing.T) {
	db := testPasswordResetDB(t)
	repo := NewPasswordResetRepository(db)
	userID := createTestUserForReset(t, db, "retention@resettest.com")
	ctx := context.Background()
	now := time.Now().UTC()

	mk := func(name string, expires time.Time, usedAgo *time.Duration) string {
		tok, err := repo.Create(ctx, userID, hashToken(name), expires)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if usedAgo != nil {
			if _, err := db.ExecContext(ctx, "UPDATE password_reset_tokens SET used_at = ? WHERE id = ?", now.Add(-*usedAgo), tok.ID); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM password_reset_tokens WHERE id = ?", tok.ID) })
		return tok.ID
	}
	d25, d1 := 25*time.Hour, time.Hour
	expired25 := mk("ret_expired_25h", now.Add(-25*time.Hour), nil)
	used25 := mk("ret_used_25h", now.Add(time.Hour), &d25)
	unusedSoon := mk("ret_unused_30m", now.Add(30*time.Minute), nil)
	used1 := mk("ret_used_1h", now.Add(time.Hour), &d1)

	if _, err := repo.CleanupExpired(ctx); err != nil {
		t.Fatal(err)
	}

	exists := func(id string) bool {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM password_reset_tokens WHERE id = ?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	if exists(expired25) {
		t.Error("token expired 25h ago should be deleted")
	}
	if exists(used25) {
		t.Error("token used 25h ago should be deleted")
	}
	if !exists(unusedSoon) {
		t.Error("unused token expiring in 30m should be kept")
	}
	if !exists(used1) {
		t.Error("token used 1h ago should be kept")
	}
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

	// Pre-059 shape on a scratch table.
	exec("CREATE TABLE " + scratch + ` (
		id CHAR(36) PRIMARY KEY,
		postgrid_request_id VARCHAR(255) NOT NULL
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)

	run := func(file string) {
		t.Helper()
		raw, err := os.ReadFile(file) // #nosec G304 -- fixed test path
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, l := range strings.Split(string(raw), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(l), "--") {
				lines = append(lines, l)
			}
		}
		for _, s := range strings.Split(strings.Join(lines, "\n"), ";") {
			if s = strings.TrimSpace(s); s != "" {
				exec(strings.ReplaceAll(s, "verification_requests", scratch))
			}
		}
	}

	run("../../migrations/059_verification_retention.up.sql")
	exec("INSERT INTO " + scratch + " (id, postgrid_request_id) VALUES ('a', NULL)")

	run("../../migrations/059_verification_retention.down.sql")
	var v sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT postgrid_request_id FROM "+scratch+" WHERE id = 'a'").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if !v.Valid || v.String != "" {
		t.Errorf("down should set NULL to empty string, got %+v", v)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO "+scratch+" (id, postgrid_request_id) VALUES ('b', NULL)"); err == nil {
		t.Error("NULL should be rejected after down migration")
	}

	run("../../migrations/059_verification_retention.up.sql")
	exec(fmt.Sprintf("INSERT INTO %s (id, postgrid_request_id) VALUES ('c', NULL)", scratch))
}
