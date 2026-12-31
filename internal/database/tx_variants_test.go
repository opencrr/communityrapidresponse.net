package database

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// runInTx runs fn in a transaction that is then committed or rolled back.
func runInTx(t *testing.T, db *DB, commit bool, fn func(tx *sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	fnErr := fn(tx)
	if commit && fnErr == nil {
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return nil
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	return fnErr
}

func txCount(t *testing.T, db *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count query failed: %v", err)
	}
	return n
}

func requireFK1452(t *testing.T, err error) {
	t.Helper()
	var myErr *mysql.MySQLError
	if !errors.As(err, &myErr) || myErr.Number != 1452 {
		t.Fatalf("expected MySQL error 1452, got %v", err)
	}
}

func txTag() string { return uuid.New().String()[:8] }

// formTestConnection forms a connection among the groups; the first proposes.
func formTestConnection(t *testing.T, db *DB, groupIDs ...string) string {
	t.Helper()
	ctx := context.Background()
	repo := NewConnectionRepository(db)
	proposal, err := repo.ProposeConnection(ctx, groupIDs[0], &models.ProposeConnectionRequest{GroupIDs: groupIDs[1:]})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	var result *models.ConnectionProposalWithGroups
	for _, g := range groupIDs[1:] {
		result, err = repo.RespondToProposal(ctx, proposal.ID, g, true)
		if err != nil {
			t.Fatalf("RespondToProposal failed: %v", err)
		}
	}
	if result.ConnectionID == nil {
		t.Fatal("expected the connection to form")
	}
	return *result.ConnectionID
}

// =============================================================================
// GroupRepository: BlockAndRemoveMemberTx, DeleteResourceTx
// =============================================================================

type banFixture struct {
	groupID, adminID, memberID, secretID, resourceID string
}

func newBanFixture(t *testing.T, db *DB) banFixture {
	t.Helper()
	ctx := context.Background()
	repo := NewGroupRepository(db)
	tag := txTag()

	admin := createGroupTestUser(t, db, "txb_a_"+tag)
	member := createGroupTestUser(t, db, "txb_m_"+tag)
	regionID := createGroupTestRegion(t, db, "Tx Ban Region "+tag)
	group, err := repo.Create(ctx, &models.CreateGroupRequest{Name: "Tx Ban " + tag, RegionIDs: []string{regionID}}, admin)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_blocked_users WHERE group_id = ?", group.ID)
		cleanupGroupTest(t, db, []string{group.ID}, []string{admin, member}, []string{regionID})
	})
	if err := repo.AddMember(ctx, group.ID, member, false, false); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}

	sg := &models.SignalGroup{OwnerGroupID: &group.ID, GroupName: "Tx Ban SG " + tag, AccessTier: models.AccessTierMember, CreatedBy: &admin}
	if err := NewSignalGroupRepository(db).CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Create signal group failed: %v", err)
	}
	secret := &models.EncryptedSecret{
		SecretType: models.SecretTypeSignalInvite, SignalGroupID: &sg.ID,
		EncryptedPayload: "txb_payload", EncryptionIV: "txb_iv_12345678", UpdatedBy: admin,
	}
	keys := []models.WrappedKeyEntry{{UserID: admin, WrappedDEK: "dek_txb_a"}, {UserID: member, WrappedDEK: "dek_txb_m"}}
	if err := NewEncryptedSecretRepository(db).Create(ctx, secret, keys); err != nil {
		t.Fatalf("Create secret failed: %v", err)
	}
	res, err := repo.CreateResource(ctx, group.ID, admin, &models.CreateResourceRequest{Title: "Tx Res", URL: "https://tx.example.com", AccessTier: "member"})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}
	return banFixture{groupID: group.ID, adminID: admin, memberID: member, secretID: secret.ID, resourceID: res.ID}
}

// assertBanState checks the ban row, the membership and the revoked key of the member.
func assertBanState(t *testing.T, db *DB, f banFixture, banned bool) {
	t.Helper()
	repo := NewGroupRepository(db)
	ctx := context.Background()
	isBlocked, err := repo.IsUserBlockedFromGroup(ctx, f.groupID, f.memberID)
	if err != nil {
		t.Fatalf("IsUserBlockedFromGroup failed: %v", err)
	}
	isMember, err := repo.IsUserMember(ctx, f.groupID, f.memberID)
	if err != nil {
		t.Fatalf("IsUserMember failed: %v", err)
	}
	keys := txCount(t, db, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", f.secretID, f.memberID)
	if isBlocked != banned || isMember == banned || (keys == 0) != banned {
		t.Fatalf("banned=%v: got blocked=%v member=%v keys=%d", banned, isBlocked, isMember, keys)
	}
	// The admin's key is never revoked.
	if txCount(t, db, "SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?", f.secretID, f.adminID) != 1 {
		t.Fatal("expected the admin's key to survive")
	}
}

func assertResourceExists(t *testing.T, db *DB, id string, want bool) {
	t.Helper()
	if got := txCount(t, db, "SELECT COUNT(*) FROM group_resources WHERE id = ?", id) == 1; got != want {
		t.Fatalf("resource exists=%v, want %v", got, want)
	}
}

func TestGroupRepository_BlockAndRemoveMemberTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	t.Run("rollback leaves data unchanged", func(t *testing.T) {
		f := newBanFixture(t, db)
		err := runInTx(t, db, false, func(tx *sql.Tx) error {
			return repo.BlockAndRemoveMemberTx(ctx, tx, f.groupID, f.memberID, &f.adminID, nil)
		})
		if err != nil {
			t.Fatalf("BlockAndRemoveMemberTx failed: %v", err)
		}
		assertBanState(t, db, f, false)
	})

	t.Run("commit bans, removes and revokes keys", func(t *testing.T) {
		f := newBanFixture(t, db)
		err := runInTx(t, db, true, func(tx *sql.Tx) error {
			return repo.BlockAndRemoveMemberTx(ctx, tx, f.groupID, f.memberID, &f.adminID, nil)
		})
		if err != nil {
			t.Fatalf("BlockAndRemoveMemberTx failed: %v", err)
		}
		assertBanState(t, db, f, true)
	})

	t.Run("with DeleteResourceTx, both commit", func(t *testing.T) {
		f := newBanFixture(t, db)
		err := runInTx(t, db, true, func(tx *sql.Tx) error {
			if err := repo.BlockAndRemoveMemberTx(ctx, tx, f.groupID, f.memberID, &f.adminID, nil); err != nil {
				return err
			}
			return repo.DeleteResourceTx(ctx, tx, f.resourceID)
		})
		if err != nil {
			t.Fatalf("transaction failed: %v", err)
		}
		assertBanState(t, db, f, true)
		assertResourceExists(t, db, f.resourceID, false)
	})

	t.Run("with DeleteResourceTx, neither survives a rollback", func(t *testing.T) {
		f := newBanFixture(t, db)
		err := runInTx(t, db, false, func(tx *sql.Tx) error {
			if err := repo.BlockAndRemoveMemberTx(ctx, tx, f.groupID, f.memberID, &f.adminID, nil); err != nil {
				return err
			}
			return repo.DeleteResourceTx(ctx, tx, f.resourceID)
		})
		if err != nil {
			t.Fatalf("transaction failed: %v", err)
		}
		assertBanState(t, db, f, false)
		assertResourceExists(t, db, f.resourceID, true)
	})

	t.Run("unknown IDs return FK error 1452", func(t *testing.T) {
		err := runInTx(t, db, false, func(tx *sql.Tx) error {
			return repo.BlockAndRemoveMemberTx(ctx, tx, uuid.New().String(), uuid.New().String(), nil, nil)
		})
		requireFK1452(t, err)
	})
}

func TestGroupRepository_DeleteResourceTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	t.Run("rollback keeps the resource, commit deletes it", func(t *testing.T) {
		f := newBanFixture(t, db)
		if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeleteResourceTx(ctx, tx, f.resourceID) }); err != nil {
			t.Fatalf("DeleteResourceTx failed: %v", err)
		}
		assertResourceExists(t, db, f.resourceID, true)
		if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.DeleteResourceTx(ctx, tx, f.resourceID) }); err != nil {
			t.Fatalf("DeleteResourceTx failed: %v", err)
		}
		assertResourceExists(t, db, f.resourceID, false)
	})

	t.Run("unknown ID returns ErrResourceNotFound", func(t *testing.T) {
		err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeleteResourceTx(ctx, tx, uuid.New().String()) })
		if !errors.Is(err, ErrResourceNotFound) {
			t.Fatalf("expected ErrResourceNotFound, got %v", err)
		}
	})
}

// =============================================================================
// GroupRepository: DeleteTx, UnblockUserTx
// =============================================================================

func TestGroupRepository_DeleteTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	f := newBanFixture(t, db)
	exists := func() bool { return txCount(t, db, "SELECT COUNT(*) FROM `groups` WHERE id = ?", f.groupID) == 1 }

	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeleteTx(ctx, tx, f.groupID) }); err != nil {
		t.Fatalf("DeleteTx failed: %v", err)
	}
	if !exists() {
		t.Fatal("group must survive a rollback")
	}
	if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.DeleteTx(ctx, tx, f.groupID) }); err != nil {
		t.Fatalf("DeleteTx failed: %v", err)
	}
	if exists() {
		t.Fatal("group must be gone after commit")
	}

	err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeleteTx(ctx, tx, uuid.New().String()) })
	if !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("expected ErrGroupNotFound, got %v", err)
	}
}

func TestGroupRepository_UnblockUserTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	f := newBanFixture(t, db)
	if err := repo.BlockUser(ctx, f.groupID, f.memberID, &f.adminID, nil); err != nil {
		t.Fatalf("BlockUser failed: %v", err)
	}
	blocked := func() bool {
		b, err := repo.IsUserBlockedFromGroup(ctx, f.groupID, f.memberID)
		if err != nil {
			t.Fatalf("IsUserBlockedFromGroup failed: %v", err)
		}
		return b
	}

	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.UnblockUserTx(ctx, tx, f.groupID, f.memberID) }); err != nil {
		t.Fatalf("UnblockUserTx failed: %v", err)
	}
	if !blocked() {
		t.Fatal("ban must survive a rollback")
	}
	if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.UnblockUserTx(ctx, tx, f.groupID, f.memberID) }); err != nil {
		t.Fatalf("UnblockUserTx failed: %v", err)
	}
	if blocked() {
		t.Fatal("ban must be lifted after commit")
	}

	// Unknown IDs are a no-op.
	if err := runInTx(t, db, false, func(tx *sql.Tx) error {
		return repo.UnblockUserTx(ctx, tx, uuid.New().String(), uuid.New().String())
	}); err != nil {
		t.Fatalf("expected nil for unknown IDs, got %v", err)
	}
}

// =============================================================================
// GroupRepository: BlockGroupTx, UnblockGroupTx
// =============================================================================

func TestGroupRepository_BlockGroupTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	blockRows := func(blocker, blocked string) int {
		return txCount(t, db, "SELECT COUNT(*) FROM group_blocks WHERE blocker_group_id = ? AND blocked_group_id = ?", blocker, blocked)
	}

	// threeGroupConnection returns groups A, B, C joined in one connection.
	threeGroupConnection := func(t *testing.T) (a, b, c, connID string) {
		tag := txTag()
		user := createConnectionTestUser(t, db, "txbg_"+tag)
		region := createConnectionTestRegion(t, db, "Tx BlockGroup Region "+tag)
		a = createConnectionTestGroup(t, db, "TxBG A "+tag, user, region)
		b = createConnectionTestGroup(t, db, "TxBG B "+tag, user, region)
		c = createConnectionTestGroup(t, db, "TxBG C "+tag, user, region)
		connID = formTestConnection(t, db, a, b, c)
		t.Cleanup(func() {
			txCleanup(t, db, []string{a, b, c}, []string{user}, []string{region}, []string{connID})
		})
		return
	}

	for _, commit := range []bool{false, true} {
		name := "rollback"
		if commit {
			name = "commit"
		}

		t.Run(name+" evicts the blocked group", func(t *testing.T) {
			a, b, _, connID := threeGroupConnection(t)
			if err := runInTx(t, db, commit, func(tx *sql.Tx) error { return repo.BlockGroupTx(ctx, tx, a, b) }); err != nil {
				t.Fatalf("BlockGroupTx failed: %v", err)
			}
			wantBlocks, wantMembers := 0, 1
			if commit {
				wantBlocks, wantMembers = 1, 0
			}
			if got := blockRows(a, b); got != wantBlocks {
				t.Errorf("block rows = %d, want %d", got, wantBlocks)
			}
			if got := txCount(t, db, "SELECT COUNT(*) FROM connection_members WHERE connection_id = ? AND group_id = ?", connID, b); got != wantMembers {
				t.Errorf("blocked group's membership = %d, want %d", got, wantMembers)
			}
		})

		t.Run(name+" declines formation proposals with both groups", func(t *testing.T) {
			tag := txTag()
			user := createConnectionTestUser(t, db, "txbp_"+tag)
			region := createConnectionTestRegion(t, db, "Tx BlockProposal Region "+tag)
			a := createConnectionTestGroup(t, db, "TxBP A "+tag, user, region)
			b := createConnectionTestGroup(t, db, "TxBP B "+tag, user, region)
			t.Cleanup(func() {
				txCleanup(t, db, []string{a, b}, []string{user}, []string{region}, nil)
			})
			proposal, err := NewConnectionRepository(db).ProposeConnection(ctx, a, &models.ProposeConnectionRequest{GroupIDs: []string{b}})
			if err != nil {
				t.Fatalf("ProposeConnection failed: %v", err)
			}
			if err := runInTx(t, db, commit, func(tx *sql.Tx) error { return repo.BlockGroupTx(ctx, tx, b, a) }); err != nil {
				t.Fatalf("BlockGroupTx failed: %v", err)
			}
			want := "pending"
			if commit {
				want = "declined"
			}
			var status string
			if err := db.QueryRowContext(ctx, "SELECT status FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status); err != nil {
				t.Fatalf("query proposal: %v", err)
			}
			if status != want {
				t.Errorf("proposal status = %s, want %s", status, want)
			}
		})
	}

	t.Run("self block and duplicate block", func(t *testing.T) {
		a, b, _, _ := threeGroupConnection(t)
		err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.BlockGroupTx(ctx, tx, a, a) })
		if !errors.Is(err, ErrCannotBlockSelf) {
			t.Fatalf("expected ErrCannotBlockSelf, got %v", err)
		}
		if err := repo.BlockGroup(ctx, a, b); err != nil {
			t.Fatalf("BlockGroup failed: %v", err)
		}
		err = runInTx(t, db, false, func(tx *sql.Tx) error { return repo.BlockGroupTx(ctx, tx, a, b) })
		if !errors.Is(err, ErrGroupAlreadyBlocked) {
			t.Fatalf("expected ErrGroupAlreadyBlocked, got %v", err)
		}
	})

	t.Run("unknown IDs return FK error 1452", func(t *testing.T) {
		err := runInTx(t, db, false, func(tx *sql.Tx) error {
			return repo.BlockGroupTx(ctx, tx, uuid.New().String(), uuid.New().String())
		})
		requireFK1452(t, err)
	})
}

func TestGroupRepository_UnblockGroupTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	tag := txTag()
	user := createConnectionTestUser(t, db, "txug_"+tag)
	region := createConnectionTestRegion(t, db, "Tx Unblock Region "+tag)
	a := createConnectionTestGroup(t, db, "TxUG A "+tag, user, region)
	b := createConnectionTestGroup(t, db, "TxUG B "+tag, user, region)
	t.Cleanup(func() {
		txCleanup(t, db, []string{a, b}, []string{user}, []string{region}, nil)
	})
	if err := repo.BlockGroup(ctx, a, b); err != nil {
		t.Fatalf("BlockGroup failed: %v", err)
	}
	blocked := func() bool {
		v, err := repo.IsGroupBlocked(ctx, a, b)
		if err != nil {
			t.Fatalf("IsGroupBlocked failed: %v", err)
		}
		return v
	}

	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.UnblockGroupTx(ctx, tx, a, b) }); err != nil {
		t.Fatalf("UnblockGroupTx failed: %v", err)
	}
	if !blocked() {
		t.Fatal("block must survive a rollback")
	}
	if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.UnblockGroupTx(ctx, tx, a, b) }); err != nil {
		t.Fatalf("UnblockGroupTx failed: %v", err)
	}
	if blocked() {
		t.Fatal("block must be gone after commit")
	}

	err := runInTx(t, db, false, func(tx *sql.Tx) error {
		return repo.UnblockGroupTx(ctx, tx, uuid.New().String(), uuid.New().String())
	})
	if !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("expected ErrGroupNotFound, got %v", err)
	}
}

// =============================================================================
// ConnectionRepository: LeaveConnectionTx
// =============================================================================

func TestConnectionRepository_LeaveConnectionTx(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	tag := txTag()
	user := createConnectionTestUser(t, db, "txlv_"+tag)
	region := createConnectionTestRegion(t, db, "Tx Leave Region "+tag)
	a := createConnectionTestGroup(t, db, "TxLV A "+tag, user, region)
	b := createConnectionTestGroup(t, db, "TxLV B "+tag, user, region)
	connID := formTestConnection(t, db, a, b)
	t.Cleanup(func() {
		txCleanup(t, db, []string{a, b}, []string{user}, []string{region}, []string{connID})
	})
	connections := func() int { return txCount(t, db, "SELECT COUNT(*) FROM connections WHERE id = ?", connID) }
	members := func() int {
		return txCount(t, db, "SELECT COUNT(*) FROM connection_members WHERE connection_id = ?", connID)
	}

	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.LeaveConnectionTx(ctx, tx, connID, a) }); err != nil {
		t.Fatalf("LeaveConnectionTx failed: %v", err)
	}
	if connections() != 1 || members() != 2 {
		t.Fatalf("rollback must leave the connection: connections=%d members=%d", connections(), members())
	}

	// A group that is not a member.
	err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.LeaveConnectionTx(ctx, tx, connID, uuid.New().String()) })
	if !errors.Is(err, ErrNotConnectionMember) {
		t.Fatalf("expected ErrNotConnectionMember, got %v", err)
	}
	// A connection that does not exist.
	err = runInTx(t, db, false, func(tx *sql.Tx) error { return repo.LeaveConnectionTx(ctx, tx, uuid.New().String(), a) })
	if !errors.Is(err, ErrNotConnectionMember) {
		t.Fatalf("expected ErrNotConnectionMember for an unknown connection, got %v", err)
	}
	if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.LeaveConnectionTx(ctx, tx, connID, a) }); err != nil {
		t.Fatalf("LeaveConnectionTx failed: %v", err)
	}
	if connections() != 0 {
		t.Fatal("a connection left with one group must be dissolved")
	}
}

// =============================================================================
// DeactivateTx
// =============================================================================

func TestSignalGroupRepository_DeactivateTx(t *testing.T) {
	db := testDB(t)
	repo := NewSignalGroupRepository(db)
	ctx := context.Background()

	f := newBanFixture(t, db)
	var sgID string
	if err := db.QueryRowContext(ctx, "SELECT id FROM signal_groups WHERE owner_group_id = ?", f.groupID).Scan(&sgID); err != nil {
		t.Fatalf("find signal group: %v", err)
	}
	active := func() bool {
		sg, err := repo.GetByID(ctx, sgID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		return sg.IsActive
	}

	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeactivateTx(ctx, tx, sgID) }); err != nil {
		t.Fatalf("DeactivateTx failed: %v", err)
	}
	if !active() {
		t.Fatal("rollback must leave the chat active")
	}
	if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.DeactivateTx(ctx, tx, sgID) }); err != nil {
		t.Fatalf("DeactivateTx failed: %v", err)
	}
	if active() {
		t.Fatal("commit must deactivate the chat")
	}
	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeactivateTx(ctx, tx, uuid.New().String()) }); err != nil {
		t.Fatalf("expected nil for unknown ID, got %v", err)
	}
}

func TestMeshtasticChannelRepository_DeactivateTx(t *testing.T) {
	db := testDB(t)
	repo := NewMeshtasticChannelRepository(db)
	ctx := context.Background()

	user := encCreateUser(t, db, "mc_dtx_"+txTag())
	region := encCreateRegion(t, db, user.ID, "Meshtastic DeactivateTx Region "+txTag())
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE region_id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	})
	channel := &models.MeshtasticChannel{RegionID: strPtr(region.ID), ChannelName: "To DeactivateTx", CreatedBy: strPtr(user.ID)}
	if err := repo.Create(ctx, channel); err != nil {
		t.Fatalf("Create channel failed: %v", err)
	}
	active := func() bool {
		c, err := repo.GetByID(ctx, channel.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		return c.IsActive
	}

	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeactivateTx(ctx, tx, channel.ID) }); err != nil {
		t.Fatalf("DeactivateTx failed: %v", err)
	}
	if !active() {
		t.Fatal("rollback must leave the channel active")
	}
	if err := runInTx(t, db, true, func(tx *sql.Tx) error { return repo.DeactivateTx(ctx, tx, channel.ID) }); err != nil {
		t.Fatalf("DeactivateTx failed: %v", err)
	}
	if active() {
		t.Fatal("commit must deactivate the channel")
	}
	if err := runInTx(t, db, false, func(tx *sql.Tx) error { return repo.DeactivateTx(ctx, tx, uuid.New().String()) }); err != nil {
		t.Fatalf("expected nil for unknown ID, got %v", err)
	}
}

// =============================================================================
// Connection lock order in BlockGroupTx
// =============================================================================

// TestGroupRepository_BlockGroupTx_ConnectionLockOrder shows that a group block locks
// the shared connections in ID order. Two connections A < B are shared by both groups,
// and B's membership rows sort before A's, so without the ORDER BY the eviction would
// reach B first.
func TestGroupRepository_BlockGroupTx_ConnectionLockOrder(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	tag := txTag()
	user := createConnectionTestUser(t, db, "txlo_"+tag)
	region := createConnectionTestRegion(t, db, "Tx LockOrder Region "+tag)
	blocker := createConnectionTestGroup(t, db, "TxLO Blocker "+tag, user, region)
	blocked := createConnectionTestGroup(t, db, "TxLO Blocked "+tag, user, region)

	ids := []string{uuid.New().String(), uuid.New().String()}
	sort.Strings(ids)
	connA, connB := ids[0], ids[1]
	t.Cleanup(func() {
		txCleanup(t, db, []string{blocker, blocked}, []string{user}, []string{region}, []string{connA, connB})
	})
	for _, c := range []string{connA, connB} {
		if _, err := db.ExecContext(ctx, "INSERT INTO connections (id, name) VALUES (?, ?)", c, "lock order "+tag); err != nil {
			t.Fatalf("insert connection: %v", err)
		}
	}
	// Explicit membership IDs: B's rows sort before A's.
	members := []struct{ id, conn, group string }{
		{"00000000-0000-4000-8000-" + tag + "0001", connB, blocker},
		{"00000000-0000-4000-8000-" + tag + "0002", connB, blocked},
		{"ffffffff-0000-4000-8000-" + tag + "0001", connA, blocker},
		{"ffffffff-0000-4000-8000-" + tag + "0002", connA, blocked},
	}
	for _, m := range members {
		if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", m.id, m.conn, m.group); err != nil {
			t.Fatalf("insert member: %v", err)
		}
	}

	// The blocker transaction holds A.
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin holder: %v", err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, "SELECT id FROM connections WHERE id = ? FOR UPDATE", connA); err != nil {
		t.Fatalf("lock A: %v", err)
	}

	// The second transaction runs BlockGroupTx and must wait on A.
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer func() { _ = tx2.Rollback() }()
	var threadID int64
	if err := tx2.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&threadID); err != nil {
		t.Fatalf("connection id: %v", err)
	}
	blockErr := make(chan error, 1)
	blockDone := false
	// Registered after tx2's rollback so it runs first: release A so a failed
	// assertion does not leave tx2 waiting out the lock timeout.
	defer func() {
		_ = holder.Rollback()
		if !blockDone {
			select {
			case <-blockErr:
			case <-time.After(10 * time.Second):
			}
		}
	}()
	go func() { blockErr <- repo.BlockGroupTx(ctx, tx2, blocker, blocked) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.INNODB_TRX WHERE trx_mysql_thread_id = ? AND trx_state = 'LOCK WAIT'",
			threadID).Scan(&waiting); err != nil {
			t.Fatalf("poll INNODB_TRX: %v", err)
		}
		if waiting == 1 {
			break
		}
		select {
		case err := <-blockErr:
			blockDone = true
			t.Fatalf("BlockGroupTx returned before waiting on A: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("BlockGroupTx never waited on connection A")
		}
		time.Sleep(250 * time.Millisecond)
	}

	// B must not be locked by the waiting transaction.
	tx3, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx3: %v", err)
	}
	if _, err := tx3.ExecContext(ctx, "SELECT id FROM connections WHERE id = ? FOR UPDATE NOWAIT", connB); err != nil {
		_ = tx3.Rollback()
		t.Fatalf("B was locked before A: %v", err)
	}
	if err := tx3.Rollback(); err != nil {
		t.Fatalf("rollback tx3: %v", err)
	}

	if err := holder.Rollback(); err != nil {
		t.Fatalf("rollback holder: %v", err)
	}
	select {
	case err := <-blockErr:
		blockDone = true
		if err != nil {
			t.Fatalf("BlockGroupTx failed after A was released: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("BlockGroupTx did not finish after A was released")
	}
	if err := tx2.Commit(); err != nil {
		t.Fatalf("commit tx2: %v", err)
	}
	if v, err := repo.IsGroupBlocked(ctx, blocker, blocked); err != nil || !v {
		t.Fatalf("expected the block to exist, got %v, %v", v, err)
	}
}

// txCleanup removes only the fixtures a test created. Unlike cleanupConnectionTest it
// leaves other tests' formation proposals that have no connection alone.
func txCleanup(t *testing.T, db *DB, groupIDs, userIDs, regionIDs, connectionIDs []string) {
	t.Helper()
	ctx := context.Background()
	for _, g := range groupIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposals WHERE id IN (SELECT proposal_id FROM connection_proposal_groups WHERE group_id = ?)", g)
	}
	for _, connID := range connectionIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_chat_proposal_votes WHERE proposal_id IN (SELECT id FROM connection_chat_proposals WHERE connection_id = ?)", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_chat_proposals WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposal_groups WHERE proposal_id IN (SELECT id FROM connection_proposals WHERE connection_id = ?)", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposals WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_members WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
	}
	for _, groupID := range groupIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_blocks WHERE blocker_group_id = ? OR blocked_group_id = ?", groupID, groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_topic_tags WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_regions WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", groupID)
	}
	for _, regionID := range regionIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", regionID)
	}
	for _, userID := range userIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", userID)
	}
}
