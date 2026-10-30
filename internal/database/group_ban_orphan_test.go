package database

import (
	"context"
	"testing"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func TestUserRepository_GroupBanSurvivesDeletionAndReattaches(t *testing.T) {
	db := testDB(t)
	repo := NewUserRepository(db)
	ctx := context.Background()

	email := "gbo_target@grouporphan.example.com"
	_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE email LIKE '%@grouporphan.example.com'")
	mk := func(name, email string) *models.User {
		u := &models.User{Username: name, Email: email, PasswordHash: "hash", EmailNormalized: &email}
		if err := repo.Create(ctx, u); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", u.ID) })
		return u
	}
	target := mk("gbo_target", email)

	groupID := "gbo-group-" + target.ID[:8]
	banID := "gbo-ban-" + target.ID[:8]
	if _, err := db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, 'GBO Group')", groupID); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", groupID) })
	if _, err := db.ExecContext(ctx, "INSERT INTO group_blocked_users (id, group_id, user_id, reason) VALUES (?, ?, ?, 'abuse')", banID, groupID, target.ID); err != nil {
		t.Fatalf("insert ban: %v", err)
	}

	const fingerprint = "hmac:feedface"
	if err := repo.Delete(ctx, target.ID, fingerprint); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := repo.GetByID(ctx, target.ID); err == nil {
		t.Fatal("expected users row to be gone")
	}

	var userID, fp, reason *string
	var orphanedAt *time.Time
	if err := db.QueryRowContext(ctx, "SELECT user_id, email_fingerprint, reason, orphaned_at FROM group_blocked_users WHERE id = ?", banID).
		Scan(&userID, &fp, &reason, &orphanedAt); err != nil {
		t.Fatalf("ban row should survive: %v", err)
	}
	if userID != nil || fp == nil || *fp != fingerprint || reason != nil || orphanedAt == nil {
		t.Fatalf("unexpected orphan row: user_id=%v fp=%v reason=%v orphaned_at=%v", userID, fp, reason, orphanedAt)
	}

	// Different fingerprint: no ban attached
	other := &models.User{Username: "gbo_other", Email: "gbo_other@grouporphan.example.com", PasswordHash: "hash"}
	if err := repo.CreateWithGroupBanReattach(ctx, other, "hmac:other"); err != nil {
		t.Fatalf("create other: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", other.ID) })
	var n int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_blocked_users WHERE id = ? AND user_id IS NULL", banID).Scan(&n)
	if n != 1 {
		t.Fatalf("ban must stay orphaned for a different email, got %d", n)
	}

	// Same fingerprint: re-attached
	again := &models.User{Username: "gbo_again", Email: email, PasswordHash: "hash"}
	if err := repo.CreateWithGroupBanReattach(ctx, again, fingerprint); err != nil {
		t.Fatalf("re-register: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", again.ID) })
	if err := db.QueryRowContext(ctx, "SELECT user_id, email_fingerprint, orphaned_at FROM group_blocked_users WHERE id = ?", banID).
		Scan(&userID, &fp, &orphanedAt); err != nil {
		t.Fatal(err)
	}
	if userID == nil || *userID != again.ID || fp != nil || orphanedAt != nil {
		t.Fatalf("ban not re-attached: user_id=%v fp=%v orphaned_at=%v", userID, fp, orphanedAt)
	}
}

func TestUserRepository_DeleteOrphanedGroupBansOlderThan(t *testing.T) {
	db := testDB(t)
	repo := NewUserRepository(db)
	ctx := context.Background()

	email := "gbo_live@grouporphan.example.com"
	live := &models.User{Username: "gbo_live", Email: email, PasswordHash: "hash", EmailNormalized: &email}
	if err := repo.Create(ctx, live); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", live.ID) })

	sfx := live.ID[:8]
	for i, g := range []string{"old", "new", "live"} {
		if _, err := db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, ?)", "gbc-"+g+sfx, "GBC "+g); err != nil {
			t.Fatal(err)
		}
		gid := "gbc-" + g + sfx
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", gid) })
		_ = i
	}
	now := time.Now().UTC()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO group_blocked_users (id, group_id, user_id, email_fingerprint, orphaned_at) VALUES (?, ?, NULL, 'hmac:a', ?)", "gbc-b-old"+sfx, "gbc-old"+sfx, now.Add(-400*24*time.Hour))
	exec("INSERT INTO group_blocked_users (id, group_id, user_id, email_fingerprint, orphaned_at) VALUES (?, ?, NULL, 'hmac:b', ?)", "gbc-b-new"+sfx, "gbc-new"+sfx, now.Add(-10*24*time.Hour))
	exec("INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)", "gbc-b-live"+sfx, "gbc-live"+sfx, live.ID)

	if _, err := repo.DeleteOrphanedGroupBansOlderThan(ctx, 365*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool {
		var n int
		_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_blocked_users WHERE id = ?", id).Scan(&n)
		return n == 1
	}
	if exists("gbc-b-old" + sfx) {
		t.Error("old orphan should be deleted")
	}
	if !exists("gbc-b-new"+sfx) || !exists("gbc-b-live"+sfx) {
		t.Error("newer orphan and non-orphaned rows must be kept")
	}
}
