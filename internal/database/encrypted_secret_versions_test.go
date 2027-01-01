package database

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// insertSecretWithVersion inserts an encrypted_secrets row for a signal group and its
// current version 1. (internal/testutil has the exported twin; it imports this package.)
func insertSecretWithVersion(t *testing.T, db *DB, secretID, signalGroupID, updatedBy, payload, iv string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx,
		"INSERT INTO encrypted_secrets (id, secret_type, signal_group_id, updated_by) VALUES (?, 'signal_invite', ?, ?)",
		secretID, signalGroupID, updatedBy); err != nil {
		t.Fatalf("insert secret: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO encrypted_secret_versions (secret_id, version, state, encrypted_payload, encryption_iv, created_by) VALUES (?, 1, 'current', ?, ?, ?)",
		secretID, payload, iv, updatedBy); err != nil {
		t.Fatalf("insert version: %v", err)
	}
}

// insertSecretKey inserts a wrapped key with a new wrap revision.
func insertSecretKey(t *testing.T, db *DB, secretID string, version uint32, userID, dek string, rekeyNeeded bool) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO encrypted_secret_keys (secret_id, version, user_id, wrapped_dek, rekey_needed, wrap_revision) VALUES (?, ?, ?, ?, ?, NEXTVAL(wrap_revision_seq))",
		secretID, version, userID, dek, rekeyNeeded); err != nil {
		t.Fatalf("insert key: %v", err)
	}
}

// insertCandidate adds a candidate version 2 with its own payload.
func insertCandidate(t *testing.T, db *DB, secretID, payload, iv string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO encrypted_secret_versions (secret_id, version, state, encrypted_payload, encryption_iv) VALUES (?, 2, 'candidate', ?, ?)",
		secretID, payload, iv); err != nil {
		t.Fatalf("insert candidate: %v", err)
	}
}

func keyRevision(t *testing.T, db *DB, secretID string, version uint32, userID string) uint64 {
	t.Helper()
	var rev uint64
	if err := db.QueryRowContext(context.Background(),
		"SELECT wrap_revision FROM encrypted_secret_keys WHERE secret_id = ? AND version = ? AND user_id = ?",
		secretID, version, userID).Scan(&rev); err != nil {
		t.Fatalf("read revision (%s v%d %s): %v", secretID, version, userID, err)
	}
	return rev
}

func countKeys(t *testing.T, db *DB, secretID, userID string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", secretID, userID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type versionFixture struct {
	db       *DB
	repo     *EncryptedSecretRepository
	u1, u2   *models.User
	regionID string
	groupID  string
	secret   *models.EncryptedSecret
}

// newVersionFixture creates two users with encryption keys, a signal group and a secret with
// a key for each user.
func newVersionFixture(t *testing.T, suffix string) *versionFixture {
	t.Helper()
	db := testDB(t)
	ctx := context.Background()
	suffix = suffix + "_" + uuid.New().String()[:6]

	u1 := encCreateUser(t, db, suffix+"a")
	u2 := encCreateUser(t, db, suffix+"b")
	region := encCreateRegion(t, db, u1.ID, "Versions Region "+suffix)
	group := encCreateSignalGroup(t, db, region.ID, u1.ID)
	encAddMembers(t, db, group, u2.ID)

	ekRepo := NewEncryptionKeyRepository(db)
	for i, u := range []*models.User{u1, u2} {
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: u.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv",
			KeySalt: "salt", KeyIV: "iv" + string(rune('a'+i)),
		}); err != nil {
			t.Fatalf("create encryption key: %v", err)
		}
	}

	repo := NewEncryptedSecretRepository(db)
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    strPtr(group.ID),
		EncryptedPayload: "current_payload",
		EncryptionIV:     "current_iv_123456",
		UpdatedBy:        u1.ID,
	}
	if err := repo.Create(ctx, secret, []models.WrappedKeyEntry{
		{UserID: u1.ID, WrappedDEK: "dek_u1"},
		{UserID: u2.ID, WrappedDEK: "dek_u2"},
	}); err != nil {
		t.Fatalf("create secret: %v", err)
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", u1.ID, u2.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", u1.ID, u2.ID)
	})

	return &versionFixture{db: db, repo: repo, u1: u1, u2: u2, regionID: region.ID, groupID: group.ID, secret: secret}
}

// deleteSecretAndChat deletes the fixture's secret and signal group, for tests that attach the
// signal group to an owner that must be deleted before the fixture's own cleanup runs.
func (f *versionFixture) deleteSecretAndChat(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	_, _ = f.db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", f.secret.ID)
	_, _ = f.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", f.groupID)
}

// withCandidate adds a candidate version 2 with a different payload and keys for both users, the
// second of them pending.
func (f *versionFixture) withCandidate(t *testing.T) {
	t.Helper()
	insertCandidate(t, f.db, f.secret.ID, "candidate_payload", "candidate_iv_1234")
	insertSecretKey(t, f.db, f.secret.ID, 2, f.u1.ID, "cand_dek_u1", false)
	insertSecretKey(t, f.db, f.secret.ID, 2, f.u2.ID, "", true)
	if _, err := f.db.ExecContext(context.Background(),
		"UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND version = 2", f.secret.ID); err != nil {
		t.Fatal(err)
	}
}

// candidateState is everything stored for the candidate version 2: its payload and IV, and every
// wrapped-key row in it with its wrapped key, flags and wrap revision.
type candidateState struct {
	payload, iv string
	keys        string
}

func (f *versionFixture) candidateSnapshot(t *testing.T) candidateState {
	t.Helper()
	ctx := context.Background()
	var st candidateState
	if err := f.db.QueryRowContext(ctx,
		"SELECT encrypted_payload, encryption_iv FROM encrypted_secret_versions WHERE secret_id = ? AND version = 2", f.secret.ID).Scan(&st.payload, &st.iv); err != nil {
		t.Fatal(err)
	}
	if err := f.db.QueryRowContext(ctx,
		`SELECT COALESCE(GROUP_CONCAT(CONCAT_WS('|', user_id, wrapped_dek, rekey_needed, group_rotation_pending, wrap_revision, recipient_key_version)
			ORDER BY user_id SEPARATOR ';'), '')
		 FROM encrypted_secret_keys WHERE secret_id = ? AND version = 2`, f.secret.ID).Scan(&st.keys); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestEncryptedSecretVersions_CreateMakesCurrentVersionOne(t *testing.T) {
	f := newVersionFixture(t, "vcreate")
	ctx := context.Background()

	var n int
	var version uint32
	var state string
	if err := f.db.QueryRowContext(ctx,
		"SELECT COUNT(*), MIN(version), MIN(state) FROM encrypted_secret_versions WHERE secret_id = ?", f.secret.ID).Scan(&n, &version, &state); err != nil {
		t.Fatal(err)
	}
	if n != 1 || version != 1 || state != "current" {
		t.Fatalf("want one current version 1, got n=%d version=%d state=%s", n, version, state)
	}
	if f.secret.Version != 1 {
		t.Errorf("secret.Version = %d, want 1", f.secret.Version)
	}

	r1 := keyRevision(t, f.db, f.secret.ID, 1, f.u1.ID)
	r2 := keyRevision(t, f.db, f.secret.ID, 1, f.u2.ID)
	if r1 == 0 || r2 == 0 || r1 == r2 {
		t.Errorf("want distinct non-zero revisions, got %d and %d", r1, r2)
	}

	got, err := f.repo.GetByID(ctx, f.secret.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.EncryptedPayload != "current_payload" {
		t.Errorf("GetByID = version %d payload %q", got.Version, got.EncryptedPayload)
	}
}

func TestEncryptedSecretVersions_RevisionsIncrease(t *testing.T) {
	f := newVersionFixture(t, "vrev")
	ctx := context.Background()
	id := f.secret.ID

	max := func() uint64 {
		a, b := keyRevision(t, f.db, id, 1, f.u1.ID), keyRevision(t, f.db, id, 1, f.u2.ID)
		if a > b {
			return a
		}
		return b
	}

	t.Run("FlagRekeyForUserTx", func(t *testing.T) {
		before := max()
		if err := f.db.Transaction(ctx, func(tx *sql.Tx) error {
			return f.repo.FlagRekeyForUserTx(ctx, tx, f.u2.ID)
		}); err != nil {
			t.Fatal(err)
		}
		if got := keyRevision(t, f.db, id, 1, f.u2.ID); got <= before {
			t.Errorf("revision %d not above %d", got, before)
		}
	})

	t.Run("SubmitRekey", func(t *testing.T) {
		before := max()
		if err := f.repo.SubmitRekey(ctx, id, f.u1.ID, f.u2.ID, "new_dek_u2"); err != nil {
			t.Fatal(err)
		}
		if got := keyRevision(t, f.db, id, 1, f.u2.ID); got <= before {
			t.Errorf("revision %d not above %d", got, before)
		}
	})

	t.Run("FlagRekeyForCaller", func(t *testing.T) {
		before := max()
		if err := f.repo.FlagRekeyForCaller(ctx, id, f.u1.ID); err != nil {
			t.Fatal(err)
		}
		if got := keyRevision(t, f.db, id, 1, f.u1.ID); got <= before {
			t.Errorf("revision %d not above %d", got, before)
		}
	})

	t.Run("group_rotation_pending alone keeps revisions", func(t *testing.T) {
		r1, r2 := keyRevision(t, f.db, id, 1, f.u1.ID), keyRevision(t, f.db, id, 1, f.u2.ID)
		if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ?", id); err != nil {
			t.Fatal(err)
		}
		if keyRevision(t, f.db, id, 1, f.u1.ID) != r1 || keyRevision(t, f.db, id, 1, f.u2.ID) != r2 {
			t.Error("setting group_rotation_pending changed a revision")
		}
	})

	t.Run("UpdatePayloadAndKeys", func(t *testing.T) {
		before := max()
		if err := f.repo.UpdatePayloadAndKeys(ctx, id, "p2", "iv2_123456789012", f.u1.ID, []models.WrappedKeyEntry{
			{UserID: f.u1.ID, WrappedDEK: "d1"}, {UserID: f.u2.ID, WrappedDEK: "d2"},
		}); err != nil {
			t.Fatal(err)
		}
		if got := keyRevision(t, f.db, id, 1, f.u1.ID); got <= before {
			t.Errorf("revision %d not above %d", got, before)
		}
	})

	t.Run("SubmitGroupRotation", func(t *testing.T) {
		before := max()
		if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ?", id); err != nil {
			t.Fatal(err)
		}
		if err := f.repo.SubmitGroupRotation(ctx, id, f.u1.ID, "p3", "iv3_123456789012", []models.WrappedKeyEntry{
			{UserID: f.u1.ID, WrappedDEK: "d1b"}, {UserID: f.u2.ID, WrappedDEK: "d2b"},
		}); err != nil {
			t.Fatal(err)
		}
		if a, b := keyRevision(t, f.db, id, 1, f.u1.ID), keyRevision(t, f.db, id, 1, f.u2.ID); a <= before || b <= before {
			t.Errorf("revisions %d, %d not above %d", a, b, before)
		}
	})
}

func TestEncryptedSecretVersions_RevisionNeverReused(t *testing.T) {
	f := newVersionFixture(t, "vreuse")
	ctx := context.Background()

	old := keyRevision(t, f.db, f.secret.ID, 1, f.u2.ID)
	if _, err := f.db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", f.secret.ID, f.u2.ID); err != nil {
		t.Fatal(err)
	}
	insertSecretKey(t, f.db, f.secret.ID, 1, f.u2.ID, "again", false)
	if got := keyRevision(t, f.db, f.secret.ID, 1, f.u2.ID); got <= old {
		t.Errorf("new revision %d not above deleted one %d", got, old)
	}
}

func TestEncryptedSecretVersions_OneCurrentVersion(t *testing.T) {
	f := newVersionFixture(t, "vone")
	_, err := f.db.ExecContext(context.Background(),
		"INSERT INTO encrypted_secret_versions (secret_id, version, state, encrypted_payload, encryption_iv) VALUES (?, 2, 'current', 'x', 'y')", f.secret.ID)
	if err == nil {
		t.Fatal("second current version should fail on the unique key")
	}
}

func TestEncryptedSecretVersions_RevocationCoversEveryVersion(t *testing.T) {
	ctx := context.Background()

	t.Run("RevokeGroupSecretKeysForUser", func(t *testing.T) {
		f := newVersionFixture(t, "vrevoke")
		f.withCandidate(t)
		// Make the secret owned by a group so the revoke query reaches it.
		g := encCreateGroup(t, f.db, f.u1.ID)
		t.Cleanup(func() {
			f.deleteSecretAndChat(t)
			_, _ = f.db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", g.ID)
		})
		if _, err := f.db.ExecContext(ctx, "UPDATE signal_groups SET region_id = NULL, owner_group_id = ? WHERE id = ?", g.ID, f.groupID); err != nil {
			t.Fatalf("cannot attach signal group to an owner group: %v", err)
		}
		// Start with no row flagged, so the revocation's own flagging is what is observed.
		if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET group_rotation_pending = FALSE WHERE secret_id = ?", f.secret.ID); err != nil {
			t.Fatal(err)
		}
		rev1, rev2 := keyRevision(t, f.db, f.secret.ID, 1, f.u1.ID), keyRevision(t, f.db, f.secret.ID, 2, f.u1.ID)
		if err := f.db.Transaction(ctx, func(tx *sql.Tx) error {
			return f.repo.RevokeGroupSecretKeysForUser(ctx, tx, g.ID, f.u2.ID)
		}); err != nil {
			t.Fatal(err)
		}
		if n := countKeys(t, f.db, f.secret.ID, f.u2.ID); n != 0 {
			t.Errorf("want no keys left for the revoked user in any version, got %d", n)
		}
		if n := countKeys(t, f.db, f.secret.ID, f.u1.ID); n != 2 {
			t.Errorf("want the other user's keys in both versions kept, got %d", n)
		}
		// The survivor's rows in both versions are flagged for rotation, and the flag takes no revision.
		var flagged int
		if err := f.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND version IN (1, 2) AND group_rotation_pending = TRUE",
			f.secret.ID, f.u1.ID).Scan(&flagged); err != nil {
			t.Fatal(err)
		}
		if flagged != 2 {
			t.Errorf("want the survivor's rows in both versions flagged, got %d", flagged)
		}
		if got1, got2 := keyRevision(t, f.db, f.secret.ID, 1, f.u1.ID), keyRevision(t, f.db, f.secret.ID, 2, f.u1.ID); got1 != rev1 || got2 != rev2 {
			t.Errorf("flagging changed revisions: v1 %d->%d, v2 %d->%d", rev1, got1, rev2, got2)
		}
	})

	t.Run("DeleteSuperuserKeys", func(t *testing.T) {
		f := newVersionFixture(t, "vsuper")
		f.withCandidate(t)
		if _, err := f.db.ExecContext(ctx, "UPDATE users SET is_superuser = TRUE WHERE id = ?", f.u2.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.repo.DeleteSuperuserKeys(ctx); err != nil {
			t.Fatal(err)
		}
		if n := countKeys(t, f.db, f.secret.ID, f.u2.ID); n != 0 {
			t.Errorf("want no superuser keys in any version, got %d", n)
		}
	})

	t.Run("soft account deletion", func(t *testing.T) {
		f := newVersionFixture(t, "vsoft")
		f.withCandidate(t)
		if err := NewUserRepository(f.db).SoftDelete(ctx, f.u2.ID, uuid.New().String(), "hmac:vsoft"+uuid.New().String()[:6]); err != nil {
			t.Fatal(err)
		}
		if n := countKeys(t, f.db, f.secret.ID, f.u2.ID); n != 0 {
			t.Errorf("want no keys in any version after soft delete, got %d", n)
		}
	})
}

func TestEncryptedSecretVersions_ReadersUseCurrentVersionOnly(t *testing.T) {
	f := newVersionFixture(t, "vread")
	f.withCandidate(t)
	ctx := context.Background()
	id := f.secret.ID

	for name, get := range map[string]func() (*models.EncryptedSecret, error){
		"GetByID":            func() (*models.EncryptedSecret, error) { return f.repo.GetByID(ctx, id) },
		"GetBySignalGroupID": func() (*models.EncryptedSecret, error) { return f.repo.GetBySignalGroupID(ctx, f.groupID) },
	} {
		s, err := get()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s.EncryptedPayload != "current_payload" || s.Version != 1 {
			t.Errorf("%s returned payload %q version %d", name, s.EncryptedPayload, s.Version)
		}
	}

	// A Meshtastic channel secret with a candidate of its own.
	channel := &models.MeshtasticChannel{
		RegionID:    strPtr(f.regionID),
		ChannelName: "vread-" + uuid.New().String()[:6],
		CreatedBy:   strPtr(f.u1.ID),
	}
	if err := NewMeshtasticChannelRepository(f.db).Create(ctx, channel); err != nil {
		t.Fatalf("create channel: %v", err)
	}
	meshSecret := &models.EncryptedSecret{
		SecretType:          models.SecretTypeMeshtasticChannel,
		MeshtasticChannelID: strPtr(channel.ID),
		EncryptedPayload:    "mesh_current_payload",
		EncryptionIV:        "mesh_iv_1234567890",
		UpdatedBy:           f.u1.ID,
	}
	if err := f.repo.Create(ctx, meshSecret, []models.WrappedKeyEntry{{UserID: f.u1.ID, WrappedDEK: "mesh_dek_u1"}}); err != nil {
		t.Fatalf("create channel secret: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", meshSecret.ID)
		_, _ = f.db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE id = ?", channel.ID)
	})
	insertCandidate(t, f.db, meshSecret.ID, "mesh_candidate_payload", "mesh_cand_iv_123456")
	if s, err := f.repo.GetByMeshtasticChannelID(ctx, channel.ID); err != nil || s.EncryptedPayload != "mesh_current_payload" || s.Version != 1 {
		t.Errorf("GetByMeshtasticChannelID = %+v, %v", s, err)
	}

	dek, err := f.repo.GetWrappedDEK(ctx, id, f.u1.ID)
	if err != nil || dek != "dek_u1" {
		t.Errorf("GetWrappedDEK = %q, %v", dek, err)
	}
	wantRev := keyRevision(t, f.db, id, 1, f.u2.ID)
	dek, rekey, rev, err := f.repo.GetWrappedDEKStatus(ctx, id, 1, f.u2.ID)
	if err != nil || dek != "dek_u2" || rekey || rev != wantRev {
		t.Errorf("GetWrappedDEKStatus = %q %v %d %v; want dek_u2 false %d", dek, rekey, rev, err, wantRev)
	}

	// The candidate holds a pending key for u2; the current version has none.
	if n, err := f.repo.CountPendingForUser(ctx, f.u2.ID); err != nil || n != 0 {
		t.Errorf("CountPendingForUser = %d, %v; want 0", n, err)
	}
	if shared, err := f.repo.GetUsersWithSharedSecrets(ctx, f.u1.ID); err != nil || len(shared) != 1 || shared[0] != f.u2.ID {
		t.Errorf("GetUsersWithSharedSecrets = %v, %v", shared, err)
	}
	// A user holding a key only in the candidate shares nothing, as a peer or as the caller.
	u3 := encCreateUser(t, f.db, "vread3_"+uuid.New().String()[:6])
	t.Cleanup(func() { _, _ = f.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", u3.ID) })
	insertSecretKey(t, f.db, id, 2, u3.ID, "cand_dek_u3", false)
	if shared, err := f.repo.GetUsersWithSharedSecrets(ctx, f.u1.ID); err != nil || len(shared) != 1 || shared[0] != f.u2.ID {
		t.Errorf("GetUsersWithSharedSecrets(u1) = %v, %v; want only u2", shared, err)
	}
	if shared, err := f.repo.GetUsersWithSharedSecrets(ctx, u3.ID); err != nil || len(shared) != 0 {
		t.Errorf("GetUsersWithSharedSecrets(candidate-only user) = %v, %v; want none", shared, err)
	}
	if pr, err := f.repo.GetPendingRekeys(ctx, f.u1.ID); err != nil || len(pr) != 0 {
		t.Errorf("GetPendingRekeys = %v, %v; want none", pr, err)
	}

	// Pending group rotation exists only in the candidate's rows.
	if rot, err := f.repo.GetPendingGroupRotations(ctx, f.u1.ID); err != nil || len(rot) != 0 {
		t.Errorf("GetPendingGroupRotations = %v, %v; want none", rot, err)
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND version = 1", id); err != nil {
		t.Fatal(err)
	}
	rot, err := f.repo.GetPendingGroupRotations(ctx, f.u1.ID)
	if err != nil || len(rot) != 1 {
		t.Fatalf("GetPendingGroupRotations = %v, %v; want one", rot, err)
	}
	if rot[0].EncryptedPayload != "current_payload" || rot[0].CallerWrappedDEK != "dek_u1" || len(rot[0].Recipients) != 2 {
		t.Errorf("rotation = %+v", rot[0])
	}

	// A pending current-version key for u2 is found; the candidate's is not double-counted.
	if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET rekey_needed = TRUE WHERE secret_id = ? AND version = 1 AND user_id = ?", id, f.u2.ID); err != nil {
		t.Fatal(err)
	}
	if n, _ := f.repo.CountPendingForUser(ctx, f.u2.ID); n != 1 {
		t.Errorf("CountPendingForUser = %d; want 1", n)
	}
	if pr, err := f.repo.GetPendingRekeys(ctx, f.u1.ID); err != nil || len(pr) != 1 || pr[0].CallerWrappedDEK != "dek_u1" {
		t.Errorf("GetPendingRekeys = %+v, %v", pr, err)
	}
}

// GetWrappedDEKStatus reads the key of the version it is given, not whichever is current, so a
// caller that read the payload of one version never gets the key of another.
func TestEncryptedSecretVersions_WrappedDEKStatusUsesGivenVersion(t *testing.T) {
	f := newVersionFixture(t, "vstatus")
	f.withCandidate(t)
	ctx := context.Background()
	id := f.secret.ID

	read, err := f.repo.GetByID(ctx, id)
	if err != nil || read.Version != 1 || read.EncryptedPayload != "current_payload" {
		t.Fatalf("GetByID = %+v, %v", read, err)
	}
	wantRev := keyRevision(t, f.db, id, read.Version, f.u2.ID)

	// The candidate becomes current after the payload was read; its key for u2 is pending.
	if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_versions SET state = 'retained' WHERE secret_id = ? AND version = 1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_versions SET state = 'current' WHERE secret_id = ? AND version = 2", id); err != nil {
		t.Fatal(err)
	}
	if now, err := f.repo.GetByID(ctx, id); err != nil || now.Version != 2 {
		t.Fatalf("after the switch GetByID = %+v, %v; want version 2", now, err)
	}

	dek, rekey, rev, err := f.repo.GetWrappedDEKStatus(ctx, id, read.Version, f.u2.ID)
	if err != nil || dek != "dek_u2" || rekey || rev != wantRev {
		t.Errorf("GetWrappedDEKStatus(version %d) = %q %v %d %v; want dek_u2 false %d", read.Version, dek, rekey, rev, err, wantRev)
	}
	if dek, rekey, _, err := f.repo.GetWrappedDEKStatus(ctx, id, 2, f.u2.ID); err != nil || dek != "" || !rekey {
		t.Errorf("GetWrappedDEKStatus(version 2) = %q %v %v; want the pending candidate key", dek, rekey, err)
	}
}

func TestEncryptedSecretVersions_WritersLeaveOtherVersionsAlone(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, f *versionFixture, before candidateState) {
		t.Helper()
		if after := f.candidateSnapshot(t); after != before {
			t.Errorf("candidate changed:\n before %+v\n after  %+v", before, after)
		}
	}
	setup := func(t *testing.T, suffix string) (*versionFixture, candidateState) {
		f := newVersionFixture(t, suffix)
		f.withCandidate(t)
		before := f.candidateSnapshot(t)
		if before.payload != "candidate_payload" || before.iv != "candidate_iv_1234" || strings.Count(before.keys, ";") != 1 {
			t.Fatalf("unexpected candidate fixture: %+v", before)
		}
		return f, before
	}
	both := func(f *versionFixture) []models.WrappedKeyEntry {
		return []models.WrappedKeyEntry{{UserID: f.u1.ID, WrappedDEK: "w1"}, {UserID: f.u2.ID, WrappedDEK: "w2"}}
	}

	t.Run("SubmitGroupRotation", func(t *testing.T) {
		f, before := setup(t, "wrot")
		if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ? AND version = 1", f.secret.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.repo.SubmitGroupRotation(ctx, f.secret.ID, f.u1.ID, "rot_payload", "rot_iv_1234567890", both(f)); err != nil {
			t.Fatal(err)
		}
		check(t, f, before)
		cur, err := f.repo.GetByID(ctx, f.secret.ID)
		if err != nil || cur.EncryptedPayload != "rot_payload" {
			t.Errorf("current payload = %v, %v", cur, err)
		}
	})
	t.Run("UpdatePayloadAndKeys", func(t *testing.T) {
		f, before := setup(t, "wupd")
		if err := f.repo.UpdatePayloadAndKeys(ctx, f.secret.ID, "upd_payload", "upd_iv_1234567890", f.u1.ID, both(f)); err != nil {
			t.Fatal(err)
		}
		check(t, f, before)
	})
	t.Run("SubmitRekey", func(t *testing.T) {
		f, before := setup(t, "wrek")
		if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET rekey_needed = TRUE WHERE secret_id = ? AND version = 1 AND user_id = ?", f.secret.ID, f.u2.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.repo.SubmitRekey(ctx, f.secret.ID, f.u1.ID, f.u2.ID, "rekeyed"); err != nil {
			t.Fatal(err)
		}
		check(t, f, before)
	})
	t.Run("FlagRekeyForCaller", func(t *testing.T) {
		f, before := setup(t, "wflag")
		if err := f.repo.FlagRekeyForCaller(ctx, f.secret.ID, f.u1.ID); err != nil {
			t.Fatal(err)
		}
		check(t, f, before)
	})
	t.Run("InsertMembershipPlaceholders", func(t *testing.T) {
		f, before := setup(t, "wplace")
		u3 := encCreateUser(t, f.db, "wplace3_"+uuid.New().String()[:6])
		g := encCreateGroup(t, f.db, f.u1.ID)
		encAddGroupMember(t, f.db, g.ID, u3.ID, false)
		sgID := uuid.New().String()
		if _, err := f.db.ExecContext(ctx,
			"INSERT INTO signal_groups (id, owner_group_id, group_name, access_tier) VALUES (?, ?, 'Placeholder chat', 'member')", sgID, g.ID); err != nil {
			t.Fatalf("cannot create an owned signal group: %v", err)
		}
		secretID := uuid.New().String()
		insertSecretWithVersion(t, f.db, secretID, sgID, f.u1.ID, "owned_payload", "owned_iv_123456789")
		insertCandidate(t, f.db, secretID, "owned_candidate", "owned_cand_iv_1234")
		if err := NewEncryptionKeyRepository(f.db).Create(ctx, &models.UserEncryptionKey{
			UserID: u3.ID, PublicKey: encGenerateTestRSA2048PublicKey(t), WrappedPrivateKey: "priv", KeySalt: "salt", KeyIV: "ivc",
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = f.db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secretID)
			_, _ = f.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", sgID)
			_, _ = f.db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", g.ID)
			_, _ = f.db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", u3.ID)
			_, _ = f.db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", g.ID)
			_, _ = f.db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", u3.ID)
		})

		var maxBefore uint64
		if err := f.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(wrap_revision), 0) FROM encrypted_secret_keys").Scan(&maxBefore); err != nil {
			t.Fatal(err)
		}
		if err := f.db.Transaction(ctx, func(tx *sql.Tx) error {
			return f.repo.InsertMembershipPlaceholders(ctx, tx, u3.ID, g.ID)
		}); err != nil {
			t.Fatal(err)
		}
		var rev uint64
		if err := f.db.QueryRowContext(ctx,
			"SELECT wrap_revision FROM encrypted_secret_keys WHERE secret_id = ? AND version = 1 AND user_id = ? AND wrapped_dek = ''", secretID, u3.ID).Scan(&rev); err != nil {
			t.Fatalf("placeholder in the current version: %v", err)
		}
		if rev <= maxBefore {
			t.Errorf("placeholder revision %d not above every earlier revision (%d)", rev, maxBefore)
		}
		var other int
		if err := f.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND version = 2", secretID).Scan(&other); err != nil || other != 0 {
			t.Errorf("placeholder leaked into the candidate: %d, %v", other, err)
		}
		check(t, f, before)
	})
}

func TestEncryptedSecretVersions_RotationMetadata(t *testing.T) {
	f := newVersionFixture(t, "vmeta")
	ctx := context.Background()

	var createdBy string
	var createdAt, changedAt interface{}
	read := func() (string, interface{}, interface{}) {
		if err := f.db.QueryRowContext(ctx,
			"SELECT created_by, created_at, state_changed_at FROM encrypted_secret_versions WHERE secret_id = ? AND version = 1", f.secret.ID).Scan(&createdBy, &createdAt, &changedAt); err != nil {
			t.Fatal(err)
		}
		return createdBy, createdAt, changedAt
	}
	cb0, ca0, sc0 := read()

	// Seed an old updated_at so the rotation's own update of it is observable.
	if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secrets SET updated_at = '2020-01-01 00:00:00' WHERE id = ?", f.secret.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET group_rotation_pending = TRUE WHERE secret_id = ?", f.secret.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.SubmitGroupRotation(ctx, f.secret.ID, f.u2.ID, "meta_payload", "meta_iv_1234567890", []models.WrappedKeyEntry{
		{UserID: f.u1.ID, WrappedDEK: "m1"}, {UserID: f.u2.ID, WrappedDEK: "m2"},
	}); err != nil {
		t.Fatal(err)
	}

	var updatedBy string
	if err := f.db.QueryRowContext(ctx, "SELECT updated_by FROM encrypted_secrets WHERE id = ?", f.secret.ID).Scan(&updatedBy); err != nil || updatedBy != f.u2.ID {
		t.Errorf("updated_by = %q, %v; want the rotating user", updatedBy, err)
	}
	var advanced bool
	if err := f.db.QueryRowContext(ctx,
		"SELECT updated_at > '2020-01-01 00:00:00' FROM encrypted_secrets WHERE id = ?", f.secret.ID).Scan(&advanced); err != nil || !advanced {
		t.Errorf("rotation should advance updated_at past the seeded value: %v, %v", advanced, err)
	}
	cb1, ca1, sc1 := read()
	if cb1 != cb0 || ca1 != ca0 || sc1 != sc0 {
		t.Errorf("rotation changed version metadata: (%v %v %v) -> (%v %v %v)", cb0, ca0, sc0, cb1, ca1, sc1)
	}

	if err := NewUserRepository(f.db).SoftDelete(ctx, f.u1.ID, uuid.New().String(), "hmac:vmeta"+uuid.New().String()[:6]); err != nil {
		t.Fatal(err)
	}
	var nullCreator int
	if err := f.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_versions WHERE secret_id = ? AND created_by IS NULL", f.secret.ID).Scan(&nullCreator); err != nil || nullCreator != 1 {
		t.Errorf("soft delete should null created_by: %d, %v", nullCreator, err)
	}
}

func TestEncryptedSecretVersions_ListConnectionSignalGroupsUsesCurrentVersion(t *testing.T) {
	f := newVersionFixture(t, "vlist")
	f.withCandidate(t)
	ctx := context.Background()

	connID := uuid.New().String()
	if _, err := f.db.ExecContext(ctx, "INSERT INTO connections (id) VALUES (?)", connID); err != nil {
		t.Fatalf("cannot create a connection row: %v", err)
	}
	t.Cleanup(func() {
		f.deleteSecretAndChat(t)
		_, _ = f.db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
	})
	if _, err := f.db.ExecContext(ctx, "UPDATE signal_groups SET owner_group_id = NULL, connection_id = ? WHERE id = ?", connID, f.groupID); err != nil {
		t.Fatalf("cannot attach the signal group to a connection: %v", err)
	}

	groups, err := NewConnectionRepository(f.db).ListConnectionSignalGroupsWithSecrets(ctx, connID, f.u1.ID)
	if err != nil || len(groups) != 1 || groups[0].EncryptedSecret == nil {
		t.Fatalf("ListConnectionSignalGroupsWithSecrets = %+v, %v", groups, err)
	}
	es := groups[0].EncryptedSecret
	if es.EncryptedPayload != "current_payload" || es.WrappedDEK != "dek_u1" || es.Version != 1 || es.WrapRevision == 0 {
		t.Errorf("response = %+v", es)
	}
}
