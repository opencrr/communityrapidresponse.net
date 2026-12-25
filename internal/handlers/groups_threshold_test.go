package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// thresholdFixture is a group with an admin, a plain member and a second member.
type thresholdFixture struct {
	suite  *GroupTestSuite
	admin  *models.User
	member *models.User
	other  *models.User
	group  *models.Group
}

func newThresholdFixture(t *testing.T, prefix string) *thresholdFixture {
	t.Helper()
	suite := setupGroupTestSuite(t)
	ctx := context.Background()

	admin := suite.createTestUser(prefix+"_admin", models.TierVouched, false)
	admin.VouchVerified = true
	member := suite.createTestUser(prefix+"_member", models.TierVouched, false)
	other := suite.createTestUser(prefix+"_other", models.TierVouched, false)
	region := suite.createTestRegion(prefix+"Region", models.RegionTypeCity, nil)
	for _, u := range []*models.User{admin, member, other} {
		_ = suite.regionRepo.AddUserToRegion(ctx, u.ID, region.ID, false)
	}

	group, err := suite.groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       prefix + " Group",
		Visibility: "unlisted",
		RegionIDs:  []string{region.ID},
	}, admin.ID)
	if err != nil {
		t.Fatalf("Failed to create group: %v", err)
	}
	_ = suite.groupRepo.AddMember(ctx, group.ID, member.ID, false, false)
	_ = suite.groupRepo.AddMember(ctx, group.ID, other.ID, false, false)

	t.Cleanup(func() {
		suite.cleanup([]string{admin.ID, member.ID, other.ID}, []string{region.ID}, []string{group.ID})
	})
	return &thresholdFixture{suite: suite, admin: admin, member: member, other: other, group: group}
}

func (f *thresholdFixture) update(user *models.User, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PUT", "/groups/"+f.group.ID+"?id="+f.group.ID, bytes.NewReader([]byte(body)))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(middleware.ContextWithUser(req.Context(), f.suite.claimsForUser(user)))
	rec := httptest.NewRecorder()
	f.suite.handler.Update(rec, req)
	return rec
}

func (f *thresholdFixture) threshold(t *testing.T) int {
	t.Helper()
	g, err := f.suite.groupRepo.GetByID(context.Background(), f.group.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return g.TrustedVouchThreshold
}

func (f *thresholdFixture) trustLevel(t *testing.T, userID string) string {
	t.Helper()
	var level string
	err := f.suite.db.QueryRowContext(context.Background(),
		"SELECT trust_level FROM group_members WHERE group_id = ? AND user_id = ?", f.group.ID, userID).Scan(&level)
	if err != nil {
		t.Fatalf("trust level: %v", err)
	}
	return level
}

func TestGroupHandler_Update_TrustedThreshold_AdminSetsAndNonAdminForbidden(t *testing.T) {
	f := newThresholdFixture(t, "thr_perm")

	if rec := f.update(f.admin, `{"trusted_vouch_threshold":1}`); rec.Code != http.StatusOK {
		t.Fatalf("admin: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.threshold(t); got != 1 {
		t.Errorf("expected threshold 1, got %d", got)
	}

	if rec := f.update(f.member, `{"trusted_vouch_threshold":5}`); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin: expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.threshold(t); got != 1 {
		t.Errorf("threshold changed by non-admin: %d", got)
	}
}

func TestGroupHandler_Update_TrustedThreshold_RejectsOutOfRange(t *testing.T) {
	f := newThresholdFixture(t, "thr_range")
	for _, body := range []string{`{"trusted_vouch_threshold":0}`, `{"trusted_vouch_threshold":11}`} {
		if rec := f.update(f.admin, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d: %s", body, rec.Code, rec.Body.String())
		}
	}
	if got := f.threshold(t); got != 2 {
		t.Errorf("threshold should stay 2, got %d", got)
	}
}

func TestGroupHandler_Update_TrustedThreshold_SameValueReturns200(t *testing.T) {
	f := newThresholdFixture(t, "thr_same")
	for i := 0; i < 2; i++ {
		if rec := f.update(f.admin, `{"trusted_vouch_threshold":2}`); rec.Code != http.StatusOK {
			t.Fatalf("attempt %d: expected 200, got %d: %s", i, rec.Code, rec.Body.String())
		}
	}
}

func TestGroupHandler_Update_TrustedThreshold_LoweringPromotesAndInsertsPlaceholders(t *testing.T) {
	f := newThresholdFixture(t, "thr_lower")
	ctx := context.Background()
	db := f.suite.db

	// A trusted-tier secret owned by the group, and encryption keys for the member.
	sgID, secretID := uuid.New().String(), uuid.New().String()
	if _, err := db.ExecContext(ctx,
		"INSERT INTO signal_groups (id, owner_group_id, group_name, invite_link, access_tier) VALUES (?, ?, 'Trusted chat', 'x', 'trusted')",
		sgID, f.group.ID); err != nil {
		t.Fatalf("insert signal group: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO encrypted_secrets (id, secret_type, signal_group_id, encrypted_payload, encryption_iv, updated_by) VALUES (?, 'signal_invite', ?, 'p', 'AAAAAAAAAAAAAAAAAAAAAAAA', ?)",
		secretID, sgID, f.admin.ID); err != nil {
		t.Fatalf("insert secret: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO user_encryption_keys (user_id, public_key, wrapped_private_key, key_salt, key_iv) VALUES (?, 'k', 'k', 'AAAAAAAAAAAAAAAAAAAAAAAA', 'AAAAAAAAAAAAAAAA')",
		f.member.ID); err != nil {
		t.Fatalf("insert keys: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secretID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secretID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", f.member.ID)
	})

	// One vouch for member; none for other. Threshold is 2, so nobody is trusted yet.
	if err := f.suite.groupRepo.CreateTrustVouch(ctx, f.group.ID, f.admin.ID, f.member.ID); err != nil {
		t.Fatalf("vouch: %v", err)
	}
	if got := f.trustLevel(t, f.member.ID); got != "member" {
		t.Fatalf("member should not be trusted yet, got %s", got)
	}

	if rec := f.update(f.admin, `{"trusted_vouch_threshold":1}`); rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	if got := f.trustLevel(t, f.member.ID); got != "trusted" {
		t.Errorf("vouched member should be promoted, got %s", got)
	}
	if got := f.trustLevel(t, f.other.ID); got != "member" {
		t.Errorf("unvouched member must not be promoted, got %s", got)
	}
	var placeholders int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", secretID, f.member.ID).Scan(&placeholders); err != nil {
		t.Fatalf("count placeholders: %v", err)
	}
	if placeholders != 1 {
		t.Errorf("expected 1 Trusted-tier placeholder for promoted member, got %d", placeholders)
	}
}

func TestGroupHandler_Update_TrustedThreshold_RaisingKeepsTrusted(t *testing.T) {
	f := newThresholdFixture(t, "thr_raise")
	ctx := context.Background()

	if rec := f.update(f.admin, `{"trusted_vouch_threshold":1}`); rec.Code != http.StatusOK {
		t.Fatalf("lower: %d %s", rec.Code, rec.Body.String())
	}
	if err := f.suite.groupRepo.CreateTrustVouch(ctx, f.group.ID, f.admin.ID, f.member.ID); err != nil {
		t.Fatalf("vouch: %v", err)
	}
	if got := f.trustLevel(t, f.member.ID); got != "trusted" {
		t.Fatalf("member should be trusted at threshold 1, got %s", got)
	}

	if rec := f.update(f.admin, `{"trusted_vouch_threshold":5}`); rec.Code != http.StatusOK {
		t.Fatalf("raise: %d %s", rec.Code, rec.Body.String())
	}
	if got := f.trustLevel(t, f.member.ID); got != "trusted" {
		t.Errorf("raising threshold must not demote, got %s", got)
	}
}

func TestGroupHandler_Update_TrustedThreshold_AuditsOldValues(t *testing.T) {
	f := newThresholdFixture(t, "thr_audit")
	ctx := context.Background()

	for _, body := range []string{`{"trusted_vouch_threshold":1}`, `{"trusted_vouch_threshold":3}`} {
		if rec := f.update(f.admin, body); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}

	rows, err := f.suite.db.QueryContext(ctx,
		"SELECT details FROM audit_log WHERE resource_id = ? AND action = ?", f.group.ID, models.AuditActionGroupUpdated)
	if err != nil {
		t.Fatalf("query audit: %v", err)
	}
	defer func() { _ = rows.Close() }()

	oldToNew := map[int]int{}
	count := 0
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan: %v", err)
		}
		count++
		var d struct {
			Fields []string `json:"updated_fields"`
			Old    int      `json:"old_trusted_vouch_threshold"`
			New    int      `json:"new_trusted_vouch_threshold"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		if len(d.Fields) != 1 || d.Fields[0] != "trusted_vouch_threshold" {
			t.Errorf("unexpected updated_fields: %v", d.Fields)
		}
		oldToNew[d.Old] = d.New
	}
	if count != 2 {
		t.Fatalf("expected 2 audit entries, got %d", count)
	}
	if oldToNew[2] != 1 || oldToNew[1] != 3 {
		t.Errorf("expected 2->1 and 1->3, got %v", oldToNew)
	}
}
