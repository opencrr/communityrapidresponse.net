package database

import (
	"context"
	"database/sql"
	"sort"
	"testing"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func residentTestRegion(t *testing.T, db *DB, name string, parentID *string) string {
	t.Helper()
	id := uuid.New().String()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO geographic_regions (id, name, region_type, parent_region_id, created_at) VALUES (?, ?, 'city', ?, NOW())",
		id, name, parentID); err != nil {
		t.Fatalf("create region %s: %v", name, err)
	}
	return id
}

func residentTestVerifiedRow(t *testing.T, db *DB, userID, regionID string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO user_regions (id, user_id, region_id, verification_status, is_admin, verified_at) VALUES (?, ?, ?, 'verified', FALSE, NOW())",
		uuid.New().String(), userID, regionID); err != nil {
		t.Fatalf("create user_regions row: %v", err)
	}
}

func residentTestSetPostcard(t *testing.T, db *DB, userID string, v bool) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), "UPDATE users SET postcard_verified = ? WHERE id = ?", v, userID); err != nil {
		t.Fatalf("set postcard_verified: %v", err)
	}
}

func sortedIDs(ids []string) []string {
	out := append([]string(nil), ids...)
	sort.Strings(out)
	return out
}

func sameIDs(a, b []string) bool {
	a, b = sortedIDs(a), sortedIDs(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestResidentChatEligibility(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	grpRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	secretRepo := NewEncryptedSecretRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)

	// Region chain root -> a -> b -> c (three levels below root), plus an unrelated sibling area.
	rootID := residentTestRegion(t, db, "Resident Root", nil)
	aID := residentTestRegion(t, db, "Resident A", &rootID)
	bID := residentTestRegion(t, db, "Resident B", &aID)
	cID := residentTestRegion(t, db, "Resident C", &bID)
	otherID := residentTestRegion(t, db, "Resident Other Area", nil)
	otherChildID := residentTestRegion(t, db, "Resident Other Child", &otherID)

	creator := createGroupTestUser(t, db, "rc_creator")
	uIn := createGroupTestUser(t, db, "rc_in")
	uIn2 := createGroupTestUser(t, db, "rc_in2")
	uDeep := createGroupTestUser(t, db, "rc_deep")
	uSibling := createGroupTestUser(t, db, "rc_sibling")
	uNoRow := createGroupTestUser(t, db, "rc_norow")
	uNoPostcard := createGroupTestUser(t, db, "rc_nopostcard")
	uSuper := createGroupTestUser(t, db, "rc_super")
	uNonMember := createGroupTestUser(t, db, "rc_nonmember")
	uLate := createGroupTestUser(t, db, "rc_late")
	users := []string{creator, uIn, uIn2, uDeep, uSibling, uNoRow, uNoPostcard, uSuper, uNonMember, uLate}

	var groupIDs []string
	t.Cleanup(func() {
		for _, g := range groupIDs {
			_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", g)
		}
		for _, u := range users {
			_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE user_id = ?", u)
			_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", u)
		}
		cleanupGroupTest(t, db, groupIDs, users, []string{cID, bID, aID, rootID, otherChildID, otherID})
	})

	if _, err := db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", uSuper); err != nil {
		t.Fatalf("make superuser: %v", err)
	}
	for _, u := range []string{uIn, uIn2, uDeep, uSibling, uNoRow, uSuper, uNonMember} {
		residentTestSetPostcard(t, db, u, true)
	}
	residentTestVerifiedRow(t, db, uIn, rootID)
	residentTestVerifiedRow(t, db, uIn2, aID)
	residentTestVerifiedRow(t, db, uIn2, rootID)
	residentTestVerifiedRow(t, db, uDeep, cID)
	residentTestVerifiedRow(t, db, uSibling, otherChildID)
	residentTestVerifiedRow(t, db, uNoPostcard, rootID) // postcard_verified stays FALSE
	residentTestVerifiedRow(t, db, uSuper, rootID)
	residentTestVerifiedRow(t, db, uNonMember, rootID)

	pubKey := encGenerateTestRSA2048PublicKey(t)
	for _, u := range []string{uIn, uIn2, uDeep, uSibling, uNoRow, uNoPostcard, uSuper, uLate} {
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u, PublicKey: pubKey, WrappedPrivateKey: "priv",
			KeySalt: "salt_12345678901234", KeyIV: "iv_123456789012",
		}); err != nil {
			t.Fatalf("create encryption key: %v", err)
		}
	}

	group, err := grpRepo.Create(ctx, &models.CreateGroupRequest{Name: "Resident Chat Group", RegionIDs: []string{rootID}}, creator)
	if err != nil {
		t.Fatalf("create group: %v", err)
	}
	groupIDs = append(groupIDs, group.ID)
	otherGroup, err := grpRepo.Create(ctx, &models.CreateGroupRequest{Name: "Resident Chat Other Group", RegionIDs: []string{otherID}}, creator)
	if err != nil {
		t.Fatalf("create other group: %v", err)
	}
	groupIDs = append(groupIDs, otherGroup.ID)

	for _, u := range []string{uIn, uIn2, uDeep, uSibling, uNoRow, uNoPostcard, uSuper, uLate} {
		if err := grpRepo.AddMember(ctx, group.ID, u, false, false); err != nil {
			t.Fatalf("add member: %v", err)
		}
	}
	if err := grpRepo.AddMember(ctx, otherGroup.ID, uLate, false, false); err != nil {
		t.Fatalf("add late member to other group: %v", err)
	}

	t.Run("predicate selects verified area members only", func(t *testing.T) {
		pred, err := AccessPredicateSQL(models.AccessTierResident, "m.group_id", "m.user_id")
		if err != nil {
			t.Fatal(err)
		}
		rows, err := db.QueryContext(ctx, "SELECT m.user_id FROM group_members m WHERE m.group_id = ? AND "+pred, group.ID)
		if err != nil {
			t.Fatalf("query: %v", err)
		}
		defer func() { _ = rows.Close() }()
		var got []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got = append(got, id)
		}
		// uSibling (other area), uNoRow, uNoPostcard and uLate are excluded, and so is the superuser.
		want := []string{uIn, uIn2, uDeep}
		if !sameIDs(got, want) {
			t.Errorf("predicate selected %v, want %v", got, want)
		}
	})

	t.Run("GetPublicKeysForGroup returns eligible members with keys, not superusers", func(t *testing.T) {
		keys, err := ekRepo.GetPublicKeysForGroup(ctx, group.ID, models.AccessTierResident)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, k := range keys {
			got = append(got, k.UserID)
		}
		if want := []string{uIn, uIn2, uDeep}; !sameIDs(got, want) {
			t.Errorf("keys for %v, want %v", got, want)
		}
	})

	t.Run("AccessFacts VerifiedResident", func(t *testing.T) {
		cases := map[string]bool{uIn: true, uDeep: true, uSibling: false, uNoRow: false, uNoPostcard: false, uNonMember: false}
		for u, want := range cases {
			facts, err := grpRepo.AccessFacts(ctx, group.ID, u)
			if err != nil {
				t.Fatal(err)
			}
			if facts.VerifiedResident != want {
				t.Errorf("AccessFacts(%s).VerifiedResident = %v, want %v", u, facts.VerifiedResident, want)
			}
		}
	})

	newChat := func(t *testing.T, ownerID string, tier models.AccessTier, name string, keys []models.WrappedKeyEntry) *models.EncryptedSecret {
		t.Helper()
		sg := &models.SignalGroup{OwnerGroupID: &ownerID, GroupName: name, CreatedBy: &creator, AccessTier: tier}
		if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("create signal group: %v", err)
		}
		secret := &models.EncryptedSecret{
			SecretType: models.SecretTypeSignalInvite, SignalGroupID: &sg.ID,
			EncryptedPayload: "payload", EncryptionIV: "iv_123456789012", UpdatedBy: creator,
		}
		if err := secretRepo.Create(ctx, secret, keys); err != nil {
			t.Fatalf("create secret: %v", err)
		}
		return secret
	}

	residentSecret := newChat(t, group.ID, models.AccessTierResident, "Resident Chat", []models.WrappedKeyEntry{
		{UserID: uIn, WrappedDEK: "dek_in"}, {UserID: uIn2, WrappedDEK: "dek_in2"},
		{UserID: uDeep, WrappedDEK: "dek_deep"}, {UserID: uSibling, WrappedDEK: "dek_sibling"},
	})
	memberSecret := newChat(t, group.ID, models.AccessTierMember, "Member Chat", []models.WrappedKeyEntry{
		{UserID: uIn2, WrappedDEK: "dek_in2_m"}, {UserID: uSibling, WrappedDEK: "dek_sibling_m"},
	})
	otherResidentSecret := newChat(t, otherGroup.ID, models.AccessTierResident, "Other Resident Chat", []models.WrappedKeyEntry{
		{UserID: uSibling, WrappedDEK: "dek_sibling_o"},
	})

	t.Run("placeholders follow verification", func(t *testing.T) {
		insert := func() {
			t.Helper()
			if err := db.Transaction(ctx, func(tx *sql.Tx) error {
				for _, g := range []string{group.ID, otherGroup.ID} {
					if err := secretRepo.InsertMembershipPlaceholders(ctx, tx, uLate, g); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("insert placeholders: %v", err)
			}
		}
		count := func(secretID string) int {
			var n int
			if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", secretID, uLate).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		insert()
		if n := count(residentSecret.ID); n != 0 {
			t.Fatalf("unverified user got %d placeholders before verification", n)
		}
		// Postcard verification adds a verified area row inside the group's area (and none in the other area).
		residentTestSetPostcard(t, db, uLate, true)
		residentTestVerifiedRow(t, db, uLate, bID)
		insert()
		if n := count(residentSecret.ID); n != 1 {
			t.Errorf("expected a placeholder for the group's Resident chat, got %d", n)
		}
		if n := count(otherResidentSecret.ID); n != 0 {
			t.Errorf("expected no placeholder for a Resident chat in another area, got %d", n)
		}
		var needed bool
		if err := db.QueryRowContext(ctx, "SELECT rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", residentSecret.ID, uLate).Scan(&needed); err != nil || !needed {
			t.Errorf("placeholder rekey_needed = %v (err %v), want true", needed, err)
		}
		if n := count(memberSecret.ID); n != 1 {
			t.Errorf("member-tier placeholder count = %d, want 1", n)
		}
	})

	// uDeep loses its verified area row: it is no longer eligible for the Resident chat.
	if _, err := db.ExecContext(ctx, "DELETE FROM user_regions WHERE user_id = ? AND region_id = ?", uDeep, cID); err != nil {
		t.Fatal(err)
	}

	hasPending := func(caller, secretID, target string) bool {
		t.Helper()
		pending, err := secretRepo.GetPendingRekeys(ctx, caller)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range pending {
			if p.SecretID == secretID && p.TargetUserID == target {
				return true
			}
		}
		return false
	}

	t.Run("ineligible target is not offered or accepted for rekey", func(t *testing.T) {
		if err := secretRepo.FlagRekeyForUser(ctx, uDeep); err != nil {
			t.Fatal(err)
		}
		if hasPending(uIn2, residentSecret.ID, uDeep) {
			t.Error("ineligible target offered for Resident chat rekey")
		}
		if err := secretRepo.SubmitRekey(ctx, residentSecret.ID, uIn2, uDeep, "new_dek"); err == nil {
			t.Error("rekey for ineligible target accepted")
		}
		// uDeep has no key rows for the member chat; flag the sibling's member key to check other tiers are unchanged.
		if err := secretRepo.FlagRekeyForUser(ctx, uSibling); err != nil {
			t.Fatal(err)
		}
		if !hasPending(uIn2, memberSecret.ID, uSibling) {
			t.Error("member chat rekey should still be offered")
		}
		if err := secretRepo.SubmitRekey(ctx, memberSecret.ID, uIn2, uSibling, "new_dek_m"); err != nil {
			t.Errorf("member chat rekey failed: %v", err)
		}
	})

	t.Run("ineligible caller gets no entry and changes nothing", func(t *testing.T) {
		if err := secretRepo.FlagRekeyForUser(ctx, uIn); err != nil {
			t.Fatal(err)
		}
		if !hasPending(uIn2, residentSecret.ID, uIn) {
			t.Error("eligible caller should be offered the eligible target")
		}
		if hasPending(uDeep, residentSecret.ID, uIn) {
			t.Error("ineligible caller offered a rekey entry")
		}
		if err := secretRepo.SubmitRekey(ctx, residentSecret.ID, uDeep, uIn, "forged"); err == nil {
			t.Error("rekey submitted by ineligible caller accepted")
		}
		var dek string
		var needed bool
		if err := db.QueryRowContext(ctx, "SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", residentSecret.ID, uIn).Scan(&dek, &needed); err != nil {
			t.Fatal(err)
		}
		if dek == "forged" || !needed {
			t.Errorf("ineligible caller's rekey changed the row (dek=%q needed=%v)", dek, needed)
		}
		if err := secretRepo.SubmitRekey(ctx, residentSecret.ID, uIn2, uIn, "good_dek"); err != nil {
			t.Errorf("eligible rekey failed: %v", err)
		}
	})

	t.Run("rotation excludes ineligible recipients and drops their rows", func(t *testing.T) {
		if _, err := db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET rekey_needed = FALSE, group_rotation_pending = TRUE WHERE secret_id = ? AND wrapped_dek != ''", residentSecret.ID); err != nil {
			t.Fatal(err)
		}
		rotations, err := secretRepo.GetPendingGroupRotations(ctx, uDeep)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rotations {
			if r.SecretID == residentSecret.ID {
				t.Error("ineligible caller offered a rotation")
			}
		}
		rotations, err = secretRepo.GetPendingGroupRotations(ctx, uIn2)
		if err != nil {
			t.Fatal(err)
		}
		var recipients []string
		for _, r := range rotations {
			if r.SecretID == residentSecret.ID {
				for _, rc := range r.Recipients {
					recipients = append(recipients, rc.UserID)
				}
			}
		}
		if want := []string{uIn, uIn2, uLate}; !sameIDs(recipients, want) {
			t.Errorf("rotation recipients %v, want %v", recipients, want)
		}
		if err := secretRepo.SubmitGroupRotation(ctx, residentSecret.ID, uDeep, "p2", "iv2_12345678901", []models.WrappedKeyEntry{{UserID: uDeep, WrappedDEK: "x"}}); err == nil {
			t.Error("ineligible caller's rotation accepted")
		}
		if err := secretRepo.SubmitGroupRotation(ctx, residentSecret.ID, uIn2, "p2", "iv2_12345678901", []models.WrappedKeyEntry{
			{UserID: uIn, WrappedDEK: "r_in"}, {UserID: uIn2, WrappedDEK: "r_in2"}, {UserID: uLate, WrappedDEK: "r_late"},
		}); err != nil {
			t.Fatalf("rotation without ineligible recipients failed: %v", err)
		}
		var rows []string
		r, err := db.QueryContext(ctx, "SELECT user_id FROM encrypted_secret_keys WHERE secret_id = ?", residentSecret.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		for r.Next() {
			var id string
			if err := r.Scan(&id); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, id)
		}
		if want := []string{uIn, uIn2, uLate}; !sameIDs(rows, want) {
			t.Errorf("key rows after rotation %v, want %v", rows, want)
		}
	})

	t.Run("AccessFactsTx resident", func(t *testing.T) {
		if err := db.Transaction(ctx, func(tx *sql.Tx) error {
			for u, want := range map[string]bool{uIn: true, uDeep: false, uSuper: false, uNonMember: false} {
				facts, err := grpRepo.AccessFactsTx(ctx, tx, group.ID, u)
				if err != nil {
					return err
				}
				if got := facts.Meets(models.AccessTierResident); got != want {
					t.Errorf("eligible(%s) = %v, want %v", u, got, want)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
