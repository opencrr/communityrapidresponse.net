package database

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

var restrictedTierList = []models.AccessTier{
	models.AccessTierMember,
	models.AccessTierTrusted,
	models.AccessTierAdminOnly,
	models.AccessTierResident,
}

func accessExec(t *testing.T, db *DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// accessVerifiedResident makes the user postcard-verified with a verified row in the region.
func accessVerifiedResident(t *testing.T, db *DB, userID, regionID string) {
	t.Helper()
	residentTestSetPostcard(t, db, userID, true)
	residentTestVerifiedRow(t, db, userID, regionID)
}

// accessGroupWithArea creates a group whose area is a new region.
func accessGroupWithArea(t *testing.T, db *DB) (groupID, regionID string) {
	t.Helper()
	groupID = govGroup(t, db)
	regionID = residentTestRegion(t, db, "access_"+uuid.New().String()[:8], nil)
	accessExec(t, db, "INSERT INTO group_regions (id, group_id, region_id) VALUES (?, ?, ?)", uuid.New().String(), groupID, regionID)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", regionID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_regions WHERE region_id = ?", regionID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", regionID)
	})
	return groupID, regionID
}

func accessSetTrusted(t *testing.T, db *DB, groupID, userID string) {
	t.Helper()
	accessExec(t, db, "UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?", groupID, userID)
}

func accessKey(t *testing.T, db *DB, userID string) {
	t.Helper()
	if err := NewEncryptionKeyRepository(db).Create(context.Background(), &models.UserEncryptionKey{
		UserID: userID, PublicKey: "pub_" + userID[:8], WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
	}); err != nil {
		t.Fatalf("create key: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM user_encryption_keys WHERE user_id = ?", userID)
	})
}

func tierSet(tiers ...models.AccessTier) map[models.AccessTier]bool {
	m := map[models.AccessTier]bool{}
	for _, tier := range tiers {
		m[tier] = true
	}
	return m
}

func TestAccessPredicateMatrix(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g, regionID := accessGroupWithArea(t, db)

	nonMember := govUser(t, db, "am_non", "")
	member := govUser(t, db, "am_mem", "")
	trusted := govUser(t, db, "am_tru", "")
	admin := govUser(t, db, "am_adm", "")
	residentMember := govUser(t, db, "am_resm", "")
	residentNonMember := govUser(t, db, "am_resn", "")
	blockedAdmin := govUser(t, db, "am_blk", ", is_blocked")
	deletedAdmin := govUser(t, db, "am_del", "")
	superAdmin := govUser(t, db, "am_sup", ", is_superuser")
	banned := govUser(t, db, "am_ban", "")

	govMember(t, db, g, member, false)
	govMember(t, db, g, trusted, false)
	accessSetTrusted(t, db, g, trusted)
	govMember(t, db, g, admin, true)
	govMember(t, db, g, residentMember, false)
	govMember(t, db, g, blockedAdmin, true)
	govMember(t, db, g, deletedAdmin, true)
	govMember(t, db, g, superAdmin, true)
	govMember(t, db, g, banned, true)
	accessVerifiedResident(t, db, residentMember, regionID)
	accessVerifiedResident(t, db, residentNonMember, regionID)
	// Only deleted_at is set: SoftDelete would also remove the membership and hide the check.
	accessExec(t, db, "UPDATE users SET deleted_at = NOW() WHERE id = ?", deletedAdmin)
	jbBan(t, db, g, banned)

	cases := []struct {
		name     string
		userID   string
		eligible bool
		tiers    map[models.AccessTier]bool
	}{
		{"non-member", nonMember, true, tierSet()},
		{"member", member, true, tierSet(models.AccessTierMember)},
		{"trusted member", trusted, true, tierSet(models.AccessTierMember, models.AccessTierTrusted)},
		{"admin", admin, true, tierSet(models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly)},
		{"verified resident member", residentMember, true, tierSet(models.AccessTierMember, models.AccessTierResident)},
		{"verified resident non-member", residentNonMember, true, tierSet()},
		{"platform-blocked admin", blockedAdmin, false, tierSet()},
		{"deleted admin", deletedAdmin, false, tierSet()},
		{"superuser admin", superAdmin, false, tierSet()},
		{"banned member", banned, true, tierSet()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts, err := repo.AccessFacts(ctx, g, tc.userID)
			if err != nil {
				t.Fatal(err)
			}
			if facts.AccountEligible != tc.eligible {
				t.Errorf("AccountEligible = %v, want %v", facts.AccountEligible, tc.eligible)
			}
			if !facts.Meets(models.AccessTierOpen) {
				t.Error("open must always be met")
			}
			for _, tier := range restrictedTierList {
				want := tc.tiers[tier]
				if got := facts.Meets(tier); got != want {
					t.Errorf("AccessFacts.Meets(%s) = %v, want %v", tier, got, want)
				}
				frag, err := AccessPredicateSQL(tier, "?", "?")
				if err != nil {
					t.Fatal(err)
				}
				var n int
				// #nosec G202 -- test-only; the fragment is built from constants
				if err := db.QueryRowContext(ctx, "SELECT "+frag, g, tc.userID).Scan(&n); err != nil {
					t.Fatalf("AccessPredicateSQL(%s): %v", tier, err)
				}
				if (n == 1) != want {
					t.Errorf("AccessPredicateSQL(%s) = %v, want %v", tier, n == 1, want)
				}
				if (n == 1) != facts.Meets(tier) {
					t.Errorf("tier %s: SQL and AccessFacts disagree", tier)
				}
			}
		})
	}

	t.Run("unknown user and group", func(t *testing.T) {
		facts, err := repo.AccessFacts(ctx, uuid.New().String(), uuid.New().String())
		if err != nil {
			t.Fatal(err)
		}
		if (facts != AccessFacts{}) {
			t.Errorf("facts = %+v, want all false", facts)
		}
	})
	t.Run("open and unknown tiers have no predicate", func(t *testing.T) {
		if _, err := AccessPredicateSQL(models.AccessTierOpen, "?", "?"); err == nil {
			t.Error("open: expected an error")
		}
		if _, err := AccessPredicateSQL(models.AccessTier("bogus"), "?", "?"); err == nil {
			t.Error("unknown tier: expected an error")
		}
		if _, err := ConnectionAudienceSQL("bogus", "?", "?"); err == nil {
			t.Error("unknown level: expected an error")
		}
	})
}

// TestAccessFactsMeets checks the Go decision alone: an eligible admin meets every known tier, and
// an unknown tier denies access even to them.
func TestAccessFactsMeets(t *testing.T) {
	admin := AccessFacts{AccountEligible: true, Member: true, Trusted: true, Admin: true, VerifiedResident: true}
	for _, tier := range append([]models.AccessTier{models.AccessTierOpen}, restrictedTierList...) {
		if !admin.Meets(tier) {
			t.Errorf("eligible admin: Meets(%s) = false, want true", tier)
		}
	}
	if admin.Meets(models.AccessTier("bogus")) {
		t.Error("unknown tier: an eligible admin must be denied")
	}
	if admin.Meets(models.AccessTier("")) {
		t.Error("empty tier: an eligible admin must be denied")
	}
	none := AccessFacts{}
	if !none.Meets(models.AccessTierOpen) {
		t.Error("open: all-false facts must still meet the open tier")
	}
	for _, tier := range restrictedTierList {
		if none.Meets(tier) {
			t.Errorf("all-false facts: Meets(%s) = true, want false", tier)
		}
	}
}

func TestLockingFragmentsLockEverySelect(t *testing.T) {
	for _, tier := range restrictedTierList {
		frag, err := AccessPredicateSQLLocking(tier, "?", "?")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Count(frag, "LOCK IN SHARE MODE"), strings.Count(frag, "SELECT"); got != want {
			t.Errorf("%s: %d locking clauses for %d SELECTs", tier, got, want)
		}
		plain, _ := AccessPredicateSQL(tier, "?", "?")
		if strings.Contains(plain, "LOCK IN SHARE MODE") {
			t.Errorf("%s: the non-locking form locks", tier)
		}
	}
	for _, level := range []string{"admin_only", "all_members"} {
		frag, err := ConnectionAudienceSQLLocking(level, "?", "?")
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Count(frag, "LOCK IN SHARE MODE"), strings.Count(frag, "SELECT"); got != want {
			t.Errorf("%s: %d locking clauses for %d SELECTs", level, got, want)
		}
	}
	frag := SecretRecipientSQLLocking("s", "u")
	if got, want := strings.Count(frag, "LOCK IN SHARE MODE"), strings.Count(frag, "SELECT"); got != want {
		t.Errorf("secret recipient: %d locking clauses for %d SELECTs", got, want)
	}
	if strings.Contains(SecretRecipientSQL("s", "u"), "LOCK IN SHARE MODE") {
		t.Error("SecretRecipientSQL must not lock")
	}
}

func TestConnectionAudience(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	a := govGroup(t, db)
	b := govGroup(t, db)
	connID := uuid.New().String()
	accessExec(t, db, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "aud "+connID[:8])
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID) })
	for _, g := range []string{a, b} {
		accessExec(t, db, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, g)
	}

	adminB := govUser(t, db, "au_admb", "")
	memberB := govUser(t, db, "au_memb", "")
	bannedByA := govUser(t, db, "au_bana", "")
	bannedAdminByA := govUser(t, db, "au_banadm", "")
	blockedB := govUser(t, db, "au_blk", ", is_blocked")
	deletedB := govUser(t, db, "au_del", "")
	superB := govUser(t, db, "au_sup", ", is_superuser")
	outsider := govUser(t, db, "au_out", "")

	govMember(t, db, b, adminB, true)
	govMember(t, db, b, memberB, false)
	govMember(t, db, a, bannedByA, false)
	govMember(t, db, b, bannedByA, false)
	govMember(t, db, a, bannedAdminByA, true)
	govMember(t, db, b, bannedAdminByA, false)
	govMember(t, db, b, blockedB, true)
	govMember(t, db, b, deletedB, true)
	govMember(t, db, b, superB, true)
	accessExec(t, db, "UPDATE users SET deleted_at = NOW() WHERE id = ?", deletedB)
	jbBan(t, db, a, bannedByA)
	jbBan(t, db, a, bannedAdminByA)

	cases := []struct {
		name       string
		userID     string
		admin, all bool
	}{
		{"admin of B", adminB, true, true},
		{"non-admin of B", memberB, false, true},
		{"banned by A, member of B", bannedByA, false, true},
		{"admin of A banned by A, non-admin of B", bannedAdminByA, false, true},
		{"blocked admin of B", blockedB, false, false},
		{"deleted admin of B", deletedB, false, false},
		{"superuser admin of B", superB, false, false},
		{"outsider", outsider, false, false},
	}
	for _, tc := range cases {
		for level, want := range map[string]bool{"admin_only": tc.admin, "all_members": tc.all} {
			frag, err := ConnectionAudienceSQL(level, "?", "?")
			if err != nil {
				t.Fatal(err)
			}
			var n int
			// #nosec G202 -- test-only; the fragment is built from constants
			if err := db.QueryRowContext(ctx, "SELECT "+frag, connID, tc.userID).Scan(&n); err != nil {
				t.Fatalf("%s %s: %v", tc.name, level, err)
			}
			if (n == 1) != want {
				t.Errorf("%s: %s audience = %v, want %v", tc.name, level, n == 1, want)
			}
		}
	}
}

// accessLockedUpdate runs the statement on a second handle, waits until it is blocked on a lock
// (ciWaitLockWait polls INNODB_TRX every 250 ms, failing after 5 s), and returns a function that runs
// commit and then waits for the statement to finish.
func accessLockedUpdate(t *testing.T, poll *DB, query string, args ...any) (release func(commit func())) {
	t.Helper()
	db2, threadID := ciSecondHandle(t)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		_, err := db2.ExecContext(context.Background(), query, args...)
		done <- err
		close(finished)
	}()
	ciWaitLockWait(t, poll, threadID, finished)
	return func(commit func()) {
		commit()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("blocked update: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("blocked update never finished")
		}
	}
}

func TestAccessFactsTxLocksTheRowsItReads(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g, _ := accessGroupWithArea(t, db)
	admin := govUser(t, db, "lk_adm", "")
	govMember(t, db, g, admin, true)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	facts, err := repo.AccessFactsTx(ctx, tx, g, admin)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.Admin {
		t.Fatalf("facts = %+v, want admin", facts)
	}
	release := accessLockedUpdate(t, db, "UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", g, admin)
	release(func() {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRotationEligibilityQueryLocks(t *testing.T) {
	f := newVersionFixture(t, "rlock")
	ctx := context.Background()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	// The chat is member tier, so the row is read for its existence: a leaving member's DELETE waits.
	recipients, err := rotationRecipientsTx(ctx, tx, f.secret.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !recipients[f.u1.ID] || !recipients[f.u2.ID] {
		t.Fatalf("recipients = %v", recipients)
	}
	release := accessLockedUpdate(t, f.db, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", *mustOwner(t, f), f.u2.ID)
	release(func() {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRotationEligibilityQueryLocksAdminStatus(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := govGroup(t, db)
	creator := govUser(t, db, "rla_cre", "")
	admin := govUser(t, db, "rla_adm", "")
	govMember(t, db, g, creator, true)
	govMember(t, db, g, admin, true)
	_, secret := accessChat(t, db, g, models.AccessTierAdminOnly, creator, creator, admin)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	recipients, err := rotationRecipientsTx(ctx, tx, secret.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !recipients[creator] || !recipients[admin] {
		t.Fatalf("recipients = %v", recipients)
	}
	// The chat is Admins tier, so a demotion of a recipient waits for the transaction.
	release := accessLockedUpdate(t, db, "UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", g, admin)
	release(func() {
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	})
}

func mustOwner(t *testing.T, f *versionFixture) *string {
	t.Helper()
	var owner string
	if err := f.db.QueryRowContext(context.Background(), "SELECT owner_group_id FROM signal_groups WHERE id = ?", f.groupID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return &owner
}

// accessChat creates an owner-group chat of the tier with a secret held by the given users.
func accessChat(t *testing.T, db *DB, groupID string, tier models.AccessTier, creator string, holders ...string) (*models.SignalGroup, *models.EncryptedSecret) {
	t.Helper()
	ctx := context.Background()
	sg := &models.SignalGroup{OwnerGroupID: &groupID, GroupName: "chat " + string(tier), AccessTier: tier, CreatedBy: &creator}
	if err := NewSignalGroupRepository(db).CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("create chat: %v", err)
	}
	keys := make([]models.WrappedKeyEntry, 0, len(holders))
	for _, h := range holders {
		keys = append(keys, models.WrappedKeyEntry{UserID: h, WrappedDEK: "dek_" + h[:8]})
	}
	secret := &models.EncryptedSecret{SecretType: models.SecretTypeSignalInvite, SignalGroupID: &sg.ID, EncryptedPayload: "payload", EncryptionIV: "iv_123456789012", UpdatedBy: creator}
	if err := NewEncryptedSecretRepository(db).Create(ctx, secret, keys); err != nil {
		t.Fatalf("create secret: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", sg.ID)
	})
	return sg, secret
}

func pendingTargets(t *testing.T, repo *EncryptedSecretRepository, caller string) []string {
	t.Helper()
	pending, err := repo.GetPendingRekeys(context.Background(), caller)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, p := range pending {
		ids = append(ids, p.TargetUserID)
	}
	sort.Strings(ids)
	return ids
}

func TestRekeysAreRestrictedForEveryTier(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)

	for _, tier := range []models.AccessTier{models.AccessTierTrusted, models.AccessTierAdminOnly} {
		t.Run(string(tier), func(t *testing.T) {
			g, _ := accessGroupWithArea(t, db)
			caller := govUser(t, db, "rk_cal", "")
			kept := govUser(t, db, "rk_kept", "")
			lost := govUser(t, db, "rk_lost", "")
			govMember(t, db, g, caller, true)
			accessKey(t, db, caller)
			// The others hold exactly the access the tier needs and nothing more.
			for _, u := range []string{kept, lost} {
				govMember(t, db, g, u, tier == models.AccessTierAdminOnly)
				if tier == models.AccessTierTrusted {
					accessExec(t, db, "UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?", g, u)
				}
				accessKey(t, db, u)
			}
			_, secret := accessChat(t, db, g, tier, caller, caller, kept, lost)

			// Everyone qualifies; flag the other two.
			for _, u := range []string{kept, lost} {
				accessExec(t, db, "UPDATE encrypted_secret_keys SET rekey_needed = TRUE WHERE secret_id = ? AND user_id = ?", secret.ID, u)
			}
			if got := pendingTargets(t, repo, caller); len(got) != 2 {
				t.Fatalf("before the change, targets = %v, want both", got)
			}

			// lost loses only the access this tier needs.
			if tier == models.AccessTierTrusted {
				accessExec(t, db, "UPDATE group_members SET trust_level = 'member' WHERE group_id = ? AND user_id = ?", g, lost)
			} else {
				accessExec(t, db, "UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", g, lost)
			}
			got := pendingTargets(t, repo, caller)
			if len(got) != 1 || got[0] != kept {
				t.Fatalf("targets = %v, want only %s", got, kept)
			}

			err := repo.SubmitRekey(ctx, secret.ID, caller, lost, "forged")
			if !errors.Is(err, ErrNoPendingRekey) {
				t.Fatalf("SubmitRekey for the demoted member = %v, want ErrNoPendingRekey", err)
			}
			var dek string
			var needed bool
			if err := db.QueryRowContext(ctx, "SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", secret.ID, lost).Scan(&dek, &needed); err != nil {
				t.Fatal(err)
			}
			if dek == "forged" || !needed {
				t.Errorf("the demoted member's row changed: dek=%q needed=%v", dek, needed)
			}
			if err := repo.SubmitRekey(ctx, secret.ID, caller, kept, "ok"); err != nil {
				t.Errorf("SubmitRekey for the member who kept access: %v", err)
			}

			// A caller whose own row is a placeholder gets nothing.
			accessExec(t, db, "UPDATE encrypted_secret_keys SET wrapped_dek = '', rekey_needed = TRUE WHERE secret_id = ? AND user_id = ?", secret.ID, caller)
			accessExec(t, db, "UPDATE encrypted_secret_keys SET rekey_needed = TRUE WHERE secret_id = ? AND user_id = ?", secret.ID, kept)
			if got := pendingTargets(t, repo, caller); len(got) != 0 {
				t.Errorf("placeholder caller got targets %v", got)
			}
		})
	}
}

func TestInsertMembershipPlaceholdersByTier(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)
	g, regionID := accessGroupWithArea(t, db)
	creator := govUser(t, db, "ph_cre", "")
	govMember(t, db, g, creator, true)
	chats := map[models.AccessTier]*models.EncryptedSecret{}
	for _, tier := range restrictedTierList {
		_, chats[tier] = accessChat(t, db, g, tier, creator, creator)
	}

	cases := []struct {
		name  string
		flags string
		setup func(u string)
		want  []models.AccessTier
	}{
		{"member", "", func(u string) { govMember(t, db, g, u, false) }, []models.AccessTier{models.AccessTierMember}},
		{"trusted", "", func(u string) { govMember(t, db, g, u, false); accessSetTrusted(t, db, g, u) }, []models.AccessTier{models.AccessTierMember, models.AccessTierTrusted}},
		{"admin", "", func(u string) { govMember(t, db, g, u, true) }, []models.AccessTier{models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly}},
		{"resident member", "", func(u string) { govMember(t, db, g, u, false); accessVerifiedResident(t, db, u, regionID) }, []models.AccessTier{models.AccessTierMember, models.AccessTierResident}},
		{"blocked admin", ", is_blocked", func(u string) { govMember(t, db, g, u, true) }, nil},
		{"superuser admin", ", is_superuser", func(u string) { govMember(t, db, g, u, true) }, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := govUser(t, db, "ph_u", tc.flags)
			accessKey(t, db, u)
			tc.setup(u)
			if err := db.Transaction(ctx, func(tx *sql.Tx) error { return repo.InsertMembershipPlaceholders(ctx, tx, u, g) }); err != nil {
				t.Fatal(err)
			}
			want := tierSet(tc.want...)
			for _, tier := range restrictedTierList {
				var n int
				if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = ''", chats[tier].ID, u).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if (n == 1) != want[tier] {
					t.Errorf("%s chat: placeholder = %v, want %v", tier, n == 1, want[tier])
				}
			}
		})
	}
}

func TestRotationOmitsABlockedRecipient(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)
	g, _ := accessGroupWithArea(t, db)
	caller := govUser(t, db, "ro_cal", "")
	other := govUser(t, db, "ro_oth", "")
	blocked := govUser(t, db, "ro_blk", "")
	for _, u := range []string{caller, other, blocked} {
		govMember(t, db, g, u, false)
		accessKey(t, db, u)
	}
	_, secret := accessChat(t, db, g, models.AccessTierMember, caller, caller, other, blocked)
	accessExec(t, db, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND user_id = ?", secret.ID, caller)
	accessExec(t, db, "UPDATE users SET is_blocked = TRUE WHERE id = ?", blocked)

	rotations, err := repo.GetPendingGroupRotations(ctx, caller)
	if err != nil {
		t.Fatal(err)
	}
	if len(rotations) != 1 {
		t.Fatalf("rotations = %d, want 1", len(rotations))
	}
	var got []string
	for _, r := range rotations[0].Recipients {
		got = append(got, r.UserID)
	}
	sort.Strings(got)
	want := []string{caller, other}
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("recipients = %v, want %v", got, want)
	}

	withBlocked := []models.WrappedKeyEntry{{UserID: caller, WrappedDEK: "a"}, {UserID: other, WrappedDEK: "b"}, {UserID: blocked, WrappedDEK: "c"}}
	if err := repo.SubmitGroupRotation(ctx, secret.ID, caller, "p", "iv_123456789012", withBlocked); err == nil {
		t.Fatal("a submission that includes the blocked person must be refused")
	}
	exact := []models.WrappedKeyEntry{{UserID: caller, WrappedDEK: "a"}, {UserID: other, WrappedDEK: "b"}}
	if err := repo.SubmitGroupRotation(ctx, secret.ID, caller, "p", "iv_123456789012", exact); err != nil {
		t.Fatalf("exact submission: %v", err)
	}
	if n := countKeys(t, db, secret.ID, blocked); n != 0 {
		t.Errorf("the blocked person still has %d key rows", n)
	}
}

// accessNowaitUsersAndKeys locks the users rows and key rows of the given people in one
// transaction with NOWAIT, then rolls it back.
func accessNowaitUsersAndKeys(t *testing.T, db *DB, userIDs ...string) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, u := range userIDs {
		if ids, err := queryIDs(ctx, tx, "SELECT id FROM users WHERE id = ? FOR UPDATE NOWAIT", u); err != nil || len(ids) != 1 {
			t.Fatalf("lock users row of %s: %v, %v", u, ids, err)
		}
		if ids, err := queryIDs(ctx, tx, "SELECT user_id FROM user_encryption_keys WHERE user_id = ? FOR UPDATE NOWAIT", u); err != nil || len(ids) != 1 {
			t.Fatalf("lock key row of %s: %v, %v", u, ids, err)
		}
	}
}

func storedKeys(t *testing.T, db *DB, userIDs ...string) map[string]string {
	t.Helper()
	keys := map[string]string{}
	for _, u := range userIDs {
		var pub string
		if err := db.QueryRowContext(context.Background(), "SELECT public_key FROM user_encryption_keys WHERE user_id = ?", u).Scan(&pub); err != nil {
			t.Fatal(err)
		}
		keys[u] = pub
	}
	return keys
}

// secretKeyRows snapshots every key row of a secret, by version and user, with every column
// a rotation or rekey could change.
func secretKeyRows(t *testing.T, db *DB, secretID string) []string {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		"SELECT CONCAT_WS('|', version, user_id, wrapped_dek, rekey_needed, group_rotation_pending, wrap_revision, recipient_key_version, created_at) FROM encrypted_secret_keys WHERE secret_id = ? ORDER BY version, user_id", secretID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// A first key upload holds the person's users row and key row while it reads their memberships
// for placeholders. A Trusted promotion that lowers the group's vouch threshold at the same time
// must wait for the upload rather than deadlock with it: it locks those rows before it writes
// the membership. Afterwards the member is trusted and holds the Trusted chat's placeholder.
func TestTrustedPromotionWaitsForAFirstKeyUpload(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g, _ := accessGroupWithArea(t, db)
	admin := govUser(t, db, "tp_adm", "")
	govMember(t, db, g, admin, true)
	member := govUser(t, db, "tp_mem", "")
	govMember(t, db, g, member, false)
	_, trustedChat := accessChat(t, db, g, models.AccessTierTrusted, admin, admin)
	accessExec(t, db, "INSERT INTO group_trust_vouches (id, group_id, voucher_user_id, vouched_user_id) VALUES (?, ?, ?, ?)",
		uuid.New().String(), g, admin, member)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_trust_vouches WHERE group_id = ?", g)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", member)
	})

	// The upload, as UploadKeys does it: lock the users row, insert the key row, and stay open.
	upload, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upload.Rollback() })
	if _, err := queryIDs(ctx, upload, "SELECT id FROM users WHERE id = ? FOR UPDATE", member); err != nil {
		t.Fatal(err)
	}
	if err := NewEncryptionKeyRepository(db).CreateTx(ctx, upload, &models.UserEncryptionKey{
		UserID: member, PublicKey: "pub_" + member[:8], WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
	}); err != nil {
		t.Fatal(err)
	}

	// Lowering the threshold to one promotes the member. The promotion must wait on the upload.
	db2, threadID := ciSecondHandle(t)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		one := 1
		_, err := NewGroupRepository(db2).UpdateReturningOldThreshold(ctx, g, &models.UpdateGroupRequest{TrustedVouchThreshold: &one})
		done <- err
		close(finished)
	}()
	ciWaitLockWait(t, db, threadID, finished)

	// The upload reads the membership for its placeholders and commits. Nothing holds that row.
	if err := NewEncryptedSecretRepository(db).InsertMembershipPlaceholders(ctx, upload, member, g); err != nil {
		t.Fatalf("upload placeholders: %v", err)
	}
	if err := upload.Commit(); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("promotion: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("promotion never finished")
	}

	var level string
	if err := db.QueryRowContext(ctx, "SELECT trust_level FROM group_members WHERE group_id = ? AND user_id = ?", g, member).Scan(&level); err != nil {
		t.Fatal(err)
	}
	if level != "trusted" {
		t.Errorf("trust_level = %q, want trusted", level)
	}
	var n int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = '' AND rekey_needed = TRUE",
		trustedChat.ID, member).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("Trusted placeholders for the promoted member = %d, want 1", n)
	}
}

// Two vouches in different groups promote the same member at the same time. Each vouch row
// references the member's users row, so an insert that ran before any exclusive lock would take
// only a shared lock on it, and each promotion would then wait for the other's shared lock: a
// deadlock that rolled one vouch back. CreateTrustVouch now locks both users rows after the group
// lock and before its insert, so the second vouch waits at that lock, before inserting anything,
// and both commit.
func TestConcurrentTrustVouchesPromoteTheSameMember(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	gA, _ := accessGroupWithArea(t, db)
	gB, _ := accessGroupWithArea(t, db)
	adminA := govUser(t, db, "cv_adm_a", "")
	adminB := govUser(t, db, "cv_adm_b", "")
	member := govUser(t, db, "cv_mem", "")
	govMember(t, db, gA, adminA, true)
	govMember(t, db, gB, adminB, true)
	govMember(t, db, gA, member, false)
	govMember(t, db, gB, member, false)
	accessKey(t, db, member)
	_, chatA := accessChat(t, db, gA, models.AccessTierTrusted, adminA, adminA)
	_, chatB := accessChat(t, db, gB, models.AccessTierTrusted, adminB, adminB)
	accessExec(t, db, "UPDATE `groups` SET trusted_vouch_threshold = 1 WHERE id IN (?, ?)", gA, gB)
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_trust_vouches WHERE group_id IN (?, ?)", gA, gB)
	})

	// Each vouch reports its group once its row is inserted, then waits to be released.
	reached := make(chan string, 2)
	release := map[string]chan struct{}{gA: make(chan struct{}), gB: make(chan struct{})}
	released := map[string]*sync.Once{gA: {}, gB: {}}
	releaseVouch := func(g string) { released[g].Do(func() { close(release[g]) }) }
	TrustVouchInsertedHook = func(groupID string) {
		reached <- groupID
		<-release[groupID]
	}
	t.Cleanup(func() {
		TrustVouchInsertedHook = nil
		releaseVouch(gA)
		releaseVouch(gB)
	})

	dbA, threadA := ciSecondHandle(t)
	dbB, threadB := ciSecondHandle(t)
	threads := map[string]int64{gA: threadA, gB: threadB}
	finished := map[string]chan struct{}{gA: make(chan struct{}), gB: make(chan struct{})}
	results := map[string]chan error{gA: make(chan error, 1), gB: make(chan error, 1)}
	start := func(h *DB, g, voucher string) {
		go func() {
			results[g] <- NewGroupRepository(h).CreateTrustVouch(ctx, g, voucher, member)
			close(finished[g])
		}()
	}
	start(dbA, gA, adminA)
	start(dbB, gB, adminB)

	// The first vouch to lock the member's users row inserts its row. The other waits at that
	// lock, before its own insert, rather than inserting and holding a shared lock on the row.
	first := <-reached
	second := gB
	if first == gB {
		second = gA
	}
	ciWaitLockWait(t, db, threads[second], finished[second])
	select {
	case g := <-reached:
		t.Fatalf("the vouch in %s inserted its row while the vouch in %s held the member's users row", g, first)
	default:
	}

	waitVouch := func(g string) {
		t.Helper()
		select {
		case err := <-results[g]:
			if err != nil {
				t.Fatalf("vouch in %s: %v", g, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("vouch in %s never finished", g)
		}
	}
	releaseVouch(first)
	waitVouch(first)

	// With the row released, the second vouch inserts its own row and completes.
	select {
	case g := <-reached:
		if g != second {
			t.Fatalf("hook reported %s, want %s", g, second)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second vouch never inserted its row")
	}
	releaseVouch(second)
	waitVouch(second)

	for _, c := range []struct {
		group  string
		secret string
	}{{gA, chatA.ID}, {gB, chatB.ID}} {
		var level string
		if err := db.QueryRowContext(ctx, "SELECT trust_level FROM group_members WHERE group_id = ? AND user_id = ?", c.group, member).Scan(&level); err != nil {
			t.Fatal(err)
		}
		if level != "trusted" {
			t.Errorf("trust_level in %s = %q, want trusted", c.group, level)
		}
		if n := txCount(t, db, "SELECT COUNT(*) FROM group_trust_vouches WHERE group_id = ? AND vouched_user_id = ?", c.group, member); n != 1 {
			t.Errorf("vouches in %s = %d, want 1", c.group, n)
		}
		if n := txCount(t, db,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = '' AND rekey_needed = TRUE",
			c.secret, member); n != 1 {
			t.Errorf("Trusted placeholders for the member in %s = %d, want 1", c.group, n)
		}
	}
}

func TestRotationWaitsForTheGroupBeforeAnyUserRow(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	f := newVersionFixture(t, "rgl")
	owner := *mustOwner(t, f)
	accessExec(t, db, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND user_id = ?", f.secret.ID, f.u1.ID)

	keys := storedKeys(t, db, f.u1.ID, f.u2.ID)

	hold := jbHoldGroupLock(t, db, owner)
	db2, threadID := ciSecondHandle(t)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- NewEncryptedSecretRepository(db2).SubmitGroupRotationChecked(ctx, f.secret.ID, f.u1.ID, "p", "iv_123456789012",
			[]models.WrappedKeyEntry{{UserID: f.u1.ID, WrappedDEK: "a"}, {UserID: f.u2.ID, WrappedDEK: "b"}},
			keys)
		close(finished)
	}()
	ciWaitLockWait(t, db, threadID, finished)

	// Nothing of the recipients is locked yet.
	accessNowaitUsersAndKeys(t, db, f.u1.ID, f.u2.ID)
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("rotation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rotation never finished")
	}
}

func TestRotationOfAConnectionChatWaitsForAMemberGroup(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewEncryptedSecretRepository(db)
	a := govGroup(t, db)
	b := govGroup(t, db)
	caller := govUser(t, db, "rc_cal", "")
	other := govUser(t, db, "rc_oth", "")
	govMember(t, db, a, caller, true)
	govMember(t, db, b, other, false)
	for _, u := range []string{caller, other} {
		accessKey(t, db, u)
	}
	connID := uuid.New().String()
	accessExec(t, db, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "rc "+connID[:8])
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID) })
	for _, g := range []string{a, b} {
		accessExec(t, db, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, g)
	}
	sg := &models.SignalGroup{ConnectionID: &connID, GroupName: "conn chat", AccessTier: models.AccessTierMember, CreatedBy: &caller}
	if err := NewSignalGroupRepository(db).Create(ctx, sg); err != nil {
		t.Fatal(err)
	}
	secret := &models.EncryptedSecret{SecretType: models.SecretTypeSignalInvite, SignalGroupID: &sg.ID, EncryptedPayload: "p", EncryptionIV: "iv_123456789012", UpdatedBy: caller}
	if err := repo.Create(ctx, secret, []models.WrappedKeyEntry{{UserID: caller, WrappedDEK: "a"}, {UserID: other, WrappedDEK: "b"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", sg.ID)
	})
	accessExec(t, db, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND user_id = ?", secret.ID, caller)

	keys := storedKeys(t, db, caller, other)

	// Only the other member group's lock is held.
	hold := jbHoldGroupLock(t, db, b)
	db2, threadID := ciSecondHandle(t)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- NewEncryptedSecretRepository(db2).SubmitGroupRotationChecked(ctx, secret.ID, caller, "p2", "iv_123456789012",
			[]models.WrappedKeyEntry{{UserID: caller, WrappedDEK: "a2"}, {UserID: other, WrappedDEK: "b2"}},
			keys)
		close(finished)
	}()
	ciWaitLockWait(t, db, threadID, finished)
	// A third connection takes the recipient's users row and key row together.
	accessNowaitUsersAndKeys(t, db, other)
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("rotation: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rotation never finished")
	}
}

func TestRotationLocksAnOmittedHolderBeforeAnyKeyRow(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	f := newVersionFixture(t, "rom")
	owner := *mustOwner(t, f)
	x := govUser(t, db, "rom_x", "")
	govMember(t, db, owner, x, false)
	accessKey(t, db, x)
	insertSecretKey(t, db, f.secret.ID, 1, x, "dek_x", false)
	accessExec(t, db, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND user_id = ?", f.secret.ID, f.u1.ID)

	// As RotateKeys does, a separate transaction holds X's users row.
	holdX, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holdX.Rollback() })
	if _, err := holdX.ExecContext(ctx, "SELECT id FROM users WHERE id = ? FOR UPDATE", x); err != nil {
		t.Fatal(err)
	}

	keys := storedKeys(t, db, f.u1.ID, f.u2.ID)
	rowsBefore := secretKeyRows(t, db, f.secret.ID)
	db2, threadID := ciSecondHandle(t)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		// The set leaves X out.
		done <- NewEncryptedSecretRepository(db2).SubmitGroupRotationChecked(ctx, f.secret.ID, f.u1.ID, "p", "iv_123456789012",
			[]models.WrappedKeyEntry{{UserID: f.u1.ID, WrappedDEK: "a"}, {UserID: f.u2.ID, WrappedDEK: "b"}},
			keys)
		close(finished)
	}()
	ciWaitLockWait(t, db, threadID, finished)

	tx3, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	keyIDs, err := queryIDs(ctx, tx3, "SELECT user_id FROM user_encryption_keys WHERE user_id IN (?, ?, ?) FOR UPDATE NOWAIT", x, f.u1.ID, f.u2.ID)
	if err != nil || len(keyIDs) != 3 {
		_ = tx3.Rollback()
		t.Fatalf("key rows of the caller and submitted users were locked early: %v, %v", keyIDs, err)
	}
	holders, err := queryIDs(ctx, tx3, "SELECT user_id FROM encrypted_secret_keys WHERE secret_id = ? AND version = 1 FOR UPDATE NOWAIT", f.secret.ID)
	if err != nil || len(holders) != 3 {
		_ = tx3.Rollback()
		t.Fatalf("holders = %v, %v", holders, err)
	}
	_ = tx3.Rollback()

	if err := holdX.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "missing surviving recipient") || errors.Is(err, ErrDeadlock) {
			t.Errorf("rotation = %v, want the missing surviving recipient error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rotation never finished")
	}
	if n := countKeys(t, db, f.secret.ID, x); n != 1 {
		t.Errorf("X has %d key rows, want 1", n)
	}
	if after := secretKeyRows(t, db, f.secret.ID); !reflect.DeepEqual(after, rowsBefore) {
		t.Errorf("key rows changed: before %v, after %v", rowsBefore, after)
	}
	var payload string
	if err := db.QueryRowContext(ctx, "SELECT encrypted_payload FROM encrypted_secret_versions WHERE secret_id = ? AND version = 1", f.secret.ID).Scan(&payload); err != nil || payload != "current_payload" {
		t.Errorf("payload = %q, %v; want it unchanged", payload, err)
	}
}
