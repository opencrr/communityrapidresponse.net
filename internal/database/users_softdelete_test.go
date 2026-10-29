package database

import (
	"context"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func TestUserRepository_SoftDelete_MinimalRecord(t *testing.T) {
	db := testDB(t)
	repo := NewUserRepository(db)
	ctx := context.Background()

	mk := func(name string) *models.User {
		email := name + "@softdeletetest.example.com"
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE email = ?", email)
		u := &models.User{Username: name, Email: email, PasswordHash: "hash", EmailNormalized: &email}
		if err := repo.Create(ctx, u); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", u.ID) })
		return u
	}
	target := mk("sd_target")
	other := mk("sd_other")

	regionID := "sd-region-" + target.ID[:8]
	groupID := "sd-group-" + target.ID[:8]
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %q: %v", q, err)
		}
	}
	exec("INSERT INTO geographic_regions (id, name, region_type, created_by) VALUES (?, 'SD Region', 'city', ?)", regionID, target.ID)
	exec("INSERT INTO `groups` (id, name, created_by) VALUES (?, 'SD Group', ?)", groupID, target.ID)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", regionID)
	})
	exec("INSERT INTO user_regions (id, user_id, region_id) VALUES (?, ?, ?)", "sd-ur-"+target.ID[:8], target.ID, regionID)
	exec("INSERT INTO group_members (id, group_id, user_id) VALUES (?, ?, ?)", "sd-gm-"+target.ID[:8], groupID, target.ID)
	exec("INSERT INTO vouches (id, voucher_user_id, vouched_user_id) VALUES (?, ?, ?)", "sd-v1-"+target.ID[:8], other.ID, target.ID)
	exec("INSERT INTO vouches (id, voucher_user_id, vouched_user_id) VALUES (?, ?, ?)", "sd-v2-"+target.ID[:8], target.ID, other.ID)
	exec("INSERT INTO user_encryption_keys (user_id, public_key, wrapped_private_key, key_salt, key_iv) VALUES (?, 'pk', 'wpk', 'salt', 'iv')", target.ID)
	proposalID := "sd-bp-" + target.ID[:8]
	exec("INSERT INTO blocklist_proposals (id, target_user_id, region_id, proposed_by, reason, expires_at) VALUES (?, ?, ?, ?, 'abuse', DATE_ADD(NOW(), INTERVAL 7 DAY))", proposalID, target.ID, regionID, other.ID)
	exec("INSERT INTO blocked_users (id, user_id, region_id, proposal_id) VALUES (?, ?, ?, ?)", "sd-bl-"+target.ID[:8], target.ID, regionID, proposalID)
	exec("INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)", "sd-gb-"+target.ID[:8], groupID, target.ID)
	exec("UPDATE users SET is_blocked = TRUE, block_reason = 'abuse', vouch_verified = TRUE, postcard_verified = TRUE, verification_tier = 2, failed_login_attempts = 3, last_login = NOW() WHERE id = ?", target.ID)

	const fingerprint = "hmac:abc123"
	if err := repo.SoftDelete(ctx, target.ID, "scrub-uuid", fingerprint); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}

	got, err := repo.GetByID(ctx, target.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.EmailNormalized == nil || *got.EmailNormalized != fingerprint {
		t.Errorf("email_normalized = %v, want %q", got.EmailNormalized, fingerprint)
	}
	if got.DeletedAt == nil || !got.IsBlocked {
		t.Errorf("expected deleted_at set and is_blocked retained, got deleted_at=%v is_blocked=%v", got.DeletedAt, got.IsBlocked)
	}
	if got.VouchVerified || got.PostcardVerified || got.FailedLoginAttempts != 0 || got.LastLogin != nil {
		t.Errorf("non-block columns not reset: %+v", got)
	}

	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	for _, c := range []struct{ name, q string }{
		{"user_regions", "SELECT COUNT(*) FROM user_regions WHERE user_id = ?"},
		{"group_members", "SELECT COUNT(*) FROM group_members WHERE user_id = ?"},
		{"vouches", "SELECT COUNT(*) FROM vouches WHERE voucher_user_id = ? OR vouched_user_id = ?"},
		{"user_encryption_keys", "SELECT COUNT(*) FROM user_encryption_keys WHERE user_id = ?"},
	} {
		args := []any{target.ID}
		if c.name == "vouches" {
			args = append(args, target.ID)
		}
		if n := count(c.q, args...); n != 0 {
			t.Errorf("%s: %d rows remain, want 0", c.name, n)
		}
	}
	for _, tbl := range []string{"blocked_users", "group_blocked_users"} {
		if n := count("SELECT COUNT(*) FROM "+tbl+" WHERE user_id = ?", target.ID); n != 1 {
			t.Errorf("%s: %d rows, want 1 retained", tbl, n)
		}
	}
	if n := count("SELECT COUNT(*) FROM blocked_users WHERE user_id = ? AND proposal_id IS NULL", target.ID); n != 1 {
		t.Errorf("blocked_users.proposal_id not detached")
	}
	if n := count("SELECT COUNT(*) FROM blocklist_proposals WHERE id = ?", proposalID); n != 0 {
		t.Errorf("blocklist proposal not deleted")
	}
	if n := count("SELECT COUNT(*) FROM geographic_regions WHERE id = ? AND created_by IS NULL", regionID); n != 1 {
		t.Errorf("geographic_regions.created_by not nulled")
	}
	if n := count("SELECT COUNT(*) FROM users WHERE id = ?", other.ID); n != 1 {
		t.Errorf("other user must be untouched")
	}

	exists, err := repo.ExistsByNormalizedEmail(ctx, fingerprint)
	if err != nil || !exists {
		t.Errorf("ExistsByNormalizedEmail = %v, %v; want true", exists, err)
	}
}
