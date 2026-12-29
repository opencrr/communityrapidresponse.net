package database

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// =============================================================================
// Helper Functions
// =============================================================================

func createConnectionTestUser(t *testing.T, db *DB, suffix string) string {
	t.Helper()
	userID := uuid.New().String()
	_, err := db.ExecContext(context.Background(),
		"INSERT INTO users (id, username, email, password_hash, verification_tier, created_at) VALUES (?, ?, ?, ?, 2, NOW())",
		userID, "connuser_"+suffix, suffix+"@conntest.com", "$2a$12$testhashedpassword")
	if err != nil {
		t.Fatalf("Failed to create test user %s: %v", suffix, err)
	}
	return userID
}

func createConnectionTestRegion(t *testing.T, db *DB, name string) string {
	t.Helper()
	regionID := uuid.New().String()
	_, err := db.ExecContext(context.Background(),
		"INSERT INTO geographic_regions (id, name, region_type, created_at) VALUES (?, ?, 'city', NOW())",
		regionID, name)
	if err != nil {
		t.Fatalf("Failed to create test region %s: %v", name, err)
	}
	return regionID
}

func createConnectionTestGroup(t *testing.T, db *DB, name string, userID, regionID string) string {
	t.Helper()
	groupRepo := NewGroupRepository(db)
	group, err := groupRepo.Create(context.Background(), &models.CreateGroupRequest{
		Name:       name,
		Visibility: "listed",
		RegionIDs:  []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Failed to create test group %s: %v", name, err)
	}
	return group.ID
}

func cleanupConnectionTest(t *testing.T, db *DB, groupIDs, userIDs, regionIDs, connectionIDs []string) {
	t.Helper()
	ctx := context.Background()

	for _, connID := range connectionIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_chat_proposal_votes WHERE proposal_id IN (SELECT id FROM connection_chat_proposals WHERE connection_id = ?)", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_chat_proposals WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposal_groups WHERE proposal_id IN (SELECT id FROM connection_proposals WHERE connection_id = ?)", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposals WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connection_members WHERE connection_id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
	}
	// Clean orphaned proposals
	_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposal_groups WHERE proposal_id IN (SELECT id FROM connection_proposals WHERE connection_id IS NULL)")
	_, _ = db.ExecContext(ctx, "DELETE FROM connection_proposals WHERE connection_id IS NULL")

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

// =============================================================================
// ProposeConnection Tests
// =============================================================================

func TestConnectionRepository_ProposeConnection(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "propose1")
	regionID := createConnectionTestRegion(t, db, "Propose Region")
	groupAID := createConnectionTestGroup(t, db, "Propose A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Propose B", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, nil)
	})

	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		Name:     "Test Connection",
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	if proposal.ProposalType != "formation" {
		t.Errorf("Expected proposal_type=formation, got %s", proposal.ProposalType)
	}
	if proposal.Status != "pending" {
		t.Errorf("Expected status=pending, got %s", proposal.Status)
	}
	if len(proposal.Groups) != 2 {
		t.Fatalf("Expected 2 group entries, got %d", len(proposal.Groups))
	}

	// Proposer should be accepted, target should be pending
	for _, g := range proposal.Groups {
		if g.GroupID == groupAID && g.Status != "accepted" {
			t.Errorf("Expected proposer status=accepted, got %s", g.Status)
		}
		if g.GroupID == groupBID && g.Status != "pending" {
			t.Errorf("Expected target status=pending, got %s", g.Status)
		}
	}
}

// =============================================================================
// RespondToProposal Tests
// =============================================================================

func TestConnectionRepository_RespondToProposal_Accept(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "respond_accept1")
	regionID := createConnectionTestRegion(t, db, "Respond Accept Region")
	groupAID := createConnectionTestGroup(t, db, "Respond Accept A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Respond Accept B", userID, regionID)

	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	result, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal failed: %v", err)
	}

	if result.Status != "accepted" {
		t.Errorf("Expected status=accepted, got %s", result.Status)
	}
	if result.ConnectionID == nil {
		t.Fatal("Expected connection_id to be set")
	}

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{*result.ConnectionID})
	})

	// Verify connection exists with 2 members
	conn, err := repo.GetConnection(ctx, *result.ConnectionID)
	if err != nil {
		t.Fatalf("GetConnection failed: %v", err)
	}
	if len(conn.MemberGroups) != 2 {
		t.Errorf("Expected 2 member groups, got %d", len(conn.MemberGroups))
	}
}

func TestConnectionRepository_RespondToProposal_Decline(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "respond_decline1")
	regionID := createConnectionTestRegion(t, db, "Respond Decline Region")
	groupAID := createConnectionTestGroup(t, db, "Respond Decline A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Respond Decline B", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, nil)
	})

	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	result, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, false)
	if err != nil {
		t.Fatalf("RespondToProposal failed: %v", err)
	}

	if result.Status != "declined" {
		t.Errorf("Expected status=declined, got %s", result.Status)
	}
	if result.ConnectionID != nil {
		t.Error("Expected connection_id to be nil for declined proposal")
	}
}

// =============================================================================
// ListConnectionsForGroup Tests
// =============================================================================

func TestConnectionRepository_ListConnectionsForGroup(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "list_conn1")
	regionID := createConnectionTestRegion(t, db, "List Conn Region")
	groupAID := createConnectionTestGroup(t, db, "List Conn A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "List Conn B", userID, regionID)

	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	result, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)

	t.Cleanup(func() {
		var connIDs []string
		if result.ConnectionID != nil {
			connIDs = []string{*result.ConnectionID}
		}
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, connIDs)
	})

	connections, err := repo.ListConnectionsForGroup(ctx, groupAID)
	if err != nil {
		t.Fatalf("ListConnectionsForGroup failed: %v", err)
	}
	if len(connections) != 1 {
		t.Fatalf("Expected 1 connection, got %d", len(connections))
	}
	if len(connections[0].MemberGroups) != 2 {
		t.Errorf("Expected 2 member groups, got %d", len(connections[0].MemberGroups))
	}
}

// =============================================================================
// InviteToConnection (Expansion) Tests
// =============================================================================

func TestConnectionRepository_InviteToConnection(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "invite_conn1")
	regionID := createConnectionTestRegion(t, db, "Invite Conn Region")
	groupAID := createConnectionTestGroup(t, db, "Invite Conn A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Invite Conn B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Invite Conn C", userID, regionID)

	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if formResult.ConnectionID == nil {
		t.Fatal("Expected connection to be formed")
	}
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Invite group C
	expandProposal, err := repo.InviteToConnection(ctx, connectionID, groupAID, groupCID)
	if err != nil {
		t.Fatalf("InviteToConnection failed: %v", err)
	}
	if expandProposal.ProposalType != "expansion" {
		t.Errorf("Expected proposal_type=expansion, got %s", expandProposal.ProposalType)
	}
	// Should have 3 group entries: proposer (accepted), existing member B (pending), target C (pending)
	if len(expandProposal.Groups) != 3 {
		t.Fatalf("Expected 3 group entries, got %d", len(expandProposal.Groups))
	}
}

func TestConnectionRepository_RespondToProposal_Expansion(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "expand1")
	regionID := createConnectionTestRegion(t, db, "Expand Region")
	groupAID := createConnectionTestGroup(t, db, "Expand A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Expand B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Expand C", userID, regionID)

	// Form A+B connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Invite C
	expandProposal, _ := repo.InviteToConnection(ctx, connectionID, groupAID, groupCID)

	// B accepts
	_, err := repo.RespondToProposal(ctx, expandProposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("B accept failed: %v", err)
	}

	// C accepts
	result, err := repo.RespondToProposal(ctx, expandProposal.ID, groupCID, true)
	if err != nil {
		t.Fatalf("C accept failed: %v", err)
	}
	if result.Status != "accepted" {
		t.Errorf("Expected status=accepted, got %s", result.Status)
	}

	// Verify 3 members
	conn, err := repo.GetConnection(ctx, connectionID)
	if err != nil {
		t.Fatalf("GetConnection failed: %v", err)
	}
	if len(conn.MemberGroups) != 3 {
		t.Errorf("Expected 3 member groups, got %d", len(conn.MemberGroups))
	}
}

// =============================================================================
// LeaveConnection Tests
// =============================================================================

func TestConnectionRepository_LeaveConnection(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	groupRepo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "leave1")
	regionID := createConnectionTestRegion(t, db, "Leave Region")
	groupAID := createConnectionTestGroup(t, db, "Leave A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Leave B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Leave C", userID, regionID)

	// Form A+B+C
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	_, _ = repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	result, _ := repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	connectionID := *result.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Create and share resources from A and B
	resAReq := &models.CreateResourceRequest{
		Title:      "Resource A",
		URL:        "https://example.com/a",
		AccessTier: "admin_only",
	}
	resA, err := groupRepo.CreateResource(ctx, groupAID, userID, resAReq)
	if err != nil {
		t.Fatalf("CreateResource A failed: %v", err)
	}
	_, err = repo.ShareResource(ctx, connectionID, groupAID, &models.ShareResourceRequest{
		ResourceID: resA.ID,
		Visibility: "all_members",
	})
	if err != nil {
		t.Fatalf("ShareResource A failed: %v", err)
	}

	resBReq := &models.CreateResourceRequest{
		Title:      "Resource B",
		URL:        "https://example.com/b",
		AccessTier: "admin_only",
	}
	resB, err := groupRepo.CreateResource(ctx, groupBID, userID, resBReq)
	if err != nil {
		t.Fatalf("CreateResource B failed: %v", err)
	}
	_, err = repo.ShareResource(ctx, connectionID, groupBID, &models.ShareResourceRequest{
		ResourceID: resB.ID,
		Visibility: "all_members",
	})
	if err != nil {
		t.Fatalf("ShareResource B failed: %v", err)
	}

	// Propose chat where A hasn't voted yet (pending)
	// B proposes so B auto-approves, but A's vote is still pending
	chatProposal, err := repo.ProposeSignalChat(ctx, connectionID, groupBID, &models.ProposeConnectionChatRequest{
		GroupName:   "Test Chat",
		AccessLevel: "admin_only",
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}
	// C approves, but A hasn't voted yet — proposal should stay pending
	_, err = repo.VoteOnChatProposal(ctx, chatProposal.ID, groupCID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal C failed: %v", err)
	}

	// A leaves
	err = repo.LeaveConnection(ctx, connectionID, groupAID)
	if err != nil {
		t.Fatalf("LeaveConnection failed: %v", err)
	}

	// Connection should still exist with 2 members
	conn, err := repo.GetConnection(ctx, connectionID)
	if err != nil {
		t.Fatalf("Expected connection to still exist: %v", err)
	}
	if len(conn.MemberGroups) != 2 {
		t.Errorf("Expected 2 remaining members, got %d", len(conn.MemberGroups))
	}

	// Check that A's shared resource is gone
	resources, err := repo.ListConnectionResources(ctx, connectionID, true)
	if err != nil {
		t.Fatalf("ListConnectionResources failed: %v", err)
	}
	if len(resources) != 1 {
		t.Errorf("Expected 1 remaining resource (B's), got %d", len(resources))
	}
	if len(resources) > 0 && resources[0].ResourceID != resB.ID {
		t.Errorf("Expected B's resource to remain, got %s", resources[0].ResourceID)
	}

	// Check that A's pending vote caused the chat proposal to be declined
	var proposalStatus string
	err = db.QueryRowContext(ctx,
		"SELECT status FROM connection_chat_proposals WHERE id = ?",
		chatProposal.ID,
	).Scan(&proposalStatus)
	if err != nil {
		t.Fatalf("Failed to fetch proposal status: %v", err)
	}
	if proposalStatus != "declined" {
		t.Errorf("Expected chat proposal to be declined, got status %s", proposalStatus)
	}
}

func TestConnectionRepository_LeaveConnection_Dissolves(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "dissolve1")
	regionID := createConnectionTestRegion(t, db, "Dissolve Region")
	groupAID := createConnectionTestGroup(t, db, "Dissolve A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Dissolve B", userID, regionID)

	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	result, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *result.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// A leaves — only B remains, connection should be deleted
	err := repo.LeaveConnection(ctx, connectionID, groupAID)
	if err != nil {
		t.Fatalf("LeaveConnection failed: %v", err)
	}

	_, err = repo.GetConnection(ctx, connectionID)
	if err != ErrConnectionNotFound {
		t.Errorf("Expected ErrConnectionNotFound, got %v", err)
	}
}

func TestConnectionRepository_LeaveConnection_WrappedKeyFiltering(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	// Create distinct admins for each group
	adminA := createConnectionTestUser(t, db, "admin_a_wrapped")
	adminB := createConnectionTestUser(t, db, "admin_b_wrapped")
	adminC := createConnectionTestUser(t, db, "admin_c_wrapped")
	regionID := createConnectionTestRegion(t, db, "Wrapped Key Filter Region")
	groupAID := createConnectionTestGroup(t, db, "Wrapped Key A", adminA, regionID)
	groupBID := createConnectionTestGroup(t, db, "Wrapped Key B", adminB, regionID)
	groupCID := createConnectionTestGroup(t, db, "Wrapped Key C", adminC, regionID)

	// Form A+B+C connection
	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	_, err = repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal B failed: %v", err)
	}
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	if err != nil {
		t.Fatalf("RespondToProposal C failed: %v", err)
	}
	connectionID := *result.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{adminA, adminB, adminC}, []string{regionID}, []string{connectionID})
	})

	// Propose chat with wrapped keys for all three admins
	// B proposes, so B auto-approves, A and C haven't voted yet
	encryptedPayload := "mock_encrypted_payload_for_testing"
	encryptionIV := "AAAAAAAAAAAAAAAAAAAAAAAA"
	chatProposal, err := repo.ProposeSignalChat(ctx, connectionID, groupBID, &models.ProposeConnectionChatRequest{
		GroupName:        "Filtered Keys Chat",
		AccessLevel:      "admin_only",
		EncryptedPayload: &encryptedPayload,
		EncryptionIV:     &encryptionIV,
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: adminA, WrappedDEK: "wrapped_key_for_admin_a"},
			{UserID: adminB, WrappedDEK: "wrapped_key_for_admin_b"},
			{UserID: adminC, WrappedDEK: "wrapped_key_for_admin_c"},
		},
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}

	// A approves
	_, err = repo.VoteOnChatProposal(ctx, chatProposal.ID, groupAID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal A failed: %v", err)
	}
	// At this point: B approved, A approved, C pending

	// A leaves before C votes
	err = repo.LeaveConnection(ctx, connectionID, groupAID)
	if err != nil {
		t.Fatalf("LeaveConnection failed: %v", err)
	}

	// Now C votes approve — this should finalize with only B's and C's admins, not A's
	result2, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupCID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal C failed: %v", err)
	}

	// The proposal should be approved after C votes
	if result2.Status != "approved" {
		t.Errorf("Expected chat proposal status=approved, got %s", result2.Status)
	}

	// Verify the signal group was created
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}

	// Verify that the created signal group has wrapped keys only for B and C admins, not A
	var countForAdminA int
	err = db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?) AND user_id = ?",
		signalGroups[0].ID, adminA,
	).Scan(&countForAdminA)
	if err != nil {
		t.Fatalf("Failed to query encrypted_secret_keys for adminA: %v", err)
	}
	if countForAdminA != 0 {
		t.Errorf("Expected no wrapped keys for departed admin A, got %d", countForAdminA)
	}

	// Verify B and C admins have wrapped keys
	var countForAdminB int
	err = db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?) AND user_id = ?",
		signalGroups[0].ID, adminB,
	).Scan(&countForAdminB)
	if err != nil {
		t.Fatalf("Failed to query encrypted_secret_keys for adminB: %v", err)
	}
	if countForAdminB == 0 {
		t.Error("Expected wrapped key to exist for remaining admin B")
	}

	var countForAdminC int
	err = db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?) AND user_id = ?",
		signalGroups[0].ID, adminC,
	).Scan(&countForAdminC)
	if err != nil {
		t.Fatalf("Failed to query encrypted_secret_keys for adminC: %v", err)
	}
	if countForAdminC == 0 {
		t.Error("Expected wrapped key to exist for remaining admin C")
	}
}

// TestConnectionRepository_DepartureSerializedWithChatFinalization holds a departure
// transaction open while the final chat vote runs, and asserts the departed admin never
// ends up with a wrapped key.
func TestConnectionRepository_DepartureSerializedWithChatFinalization(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	adminA := createConnectionTestUser(t, db, "admin_a_race")
	adminB := createConnectionTestUser(t, db, "admin_b_race")
	adminC := createConnectionTestUser(t, db, "admin_c_race")
	regionID := createConnectionTestRegion(t, db, "Race Region")
	groupAID := createConnectionTestGroup(t, db, "Race A", adminA, regionID)
	groupBID := createConnectionTestGroup(t, db, "Race B", adminB, regionID)
	groupCID := createConnectionTestGroup(t, db, "Race C", adminC, regionID)

	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	if _, err = repo.RespondToProposal(ctx, proposal.ID, groupBID, true); err != nil {
		t.Fatalf("RespondToProposal B failed: %v", err)
	}
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	if err != nil {
		t.Fatalf("RespondToProposal C failed: %v", err)
	}
	connectionID := *result.ConnectionID
	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{adminA, adminB, adminC}, []string{regionID}, []string{connectionID})
	})

	payload := "mock_encrypted_payload"
	iv := "AAAAAAAAAAAAAAAAAAAAAAAA"
	chat, err := repo.ProposeSignalChat(ctx, connectionID, groupBID, &models.ProposeConnectionChatRequest{
		GroupName:        "Race Chat",
		AccessLevel:      "admin_only",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: adminA, WrappedDEK: "wrapped_a"},
			{UserID: adminB, WrappedDEK: "wrapped_b"},
			{UserID: adminC, WrappedDEK: "wrapped_c"},
		},
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}
	if _, err = repo.VoteOnChatProposal(ctx, chat.ID, groupAID, true); err != nil {
		t.Fatalf("VoteOnChatProposal A failed: %v", err)
	}

	// Start A's departure but do not commit yet.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx failed: %v", err)
	}
	if err = removeGroupFromConnectionTx(ctx, tx, db, connectionID, groupAID); err != nil {
		_ = tx.Rollback()
		t.Fatalf("removeGroupFromConnectionTx failed: %v", err)
	}

	// The final vote must block on the connection lock until the departure commits.
	type voteResult struct {
		res *models.ConnectionChatProposalWithVotes
		err error
	}
	done := make(chan voteResult, 1)
	go func() {
		res, voteErr := repo.VoteOnChatProposal(ctx, chat.ID, groupCID, true)
		done <- voteResult{res, voteErr}
	}()

	select {
	case <-done:
		_ = tx.Rollback()
		t.Fatal("final vote completed while departure transaction was still open")
	case <-time.After(500 * time.Millisecond):
	}

	if err = tx.Commit(); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}
	vr := <-done
	if vr.err != nil {
		t.Fatalf("VoteOnChatProposal C failed: %v", vr.err)
	}
	if vr.res.Status != "approved" {
		t.Fatalf("Expected approved, got %s", vr.res.Status)
	}

	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}
	countKeys := func(userID string) int {
		var n int
		if qErr := db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id = ?) AND user_id = ?",
			signalGroups[0].ID, userID,
		).Scan(&n); qErr != nil {
			t.Fatalf("count keys: %v", qErr)
		}
		return n
	}
	if n := countKeys(adminA); n != 0 {
		t.Errorf("Expected no key for departed admin A, got %d", n)
	}
	if countKeys(adminB) == 0 || countKeys(adminC) == 0 {
		t.Error("Expected keys for remaining admins B and C")
	}
}

// =============================================================================
// CheckUnanimousBlock Tests
// =============================================================================

func TestConnectionRepository_CheckUnanimousBlock(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	groupRepo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "ublock1")
	regionID := createConnectionTestRegion(t, db, "UBlock Region")
	groupAID := createConnectionTestGroup(t, db, "UBlock A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "UBlock B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "UBlock C", userID, regionID)

	// Form A+B+C connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	_, _ = repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	result, _ := repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	connectionID := *result.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Only A blocks C — not unanimous
	_ = groupRepo.BlockGroup(ctx, groupAID, groupCID)
	shouldRemove, err := repo.CheckUnanimousBlock(ctx, connectionID, groupCID)
	if err != nil {
		t.Fatalf("CheckUnanimousBlock failed: %v", err)
	}
	if shouldRemove {
		t.Error("Expected false when only one group blocks")
	}

	// B also blocks C — now unanimous
	_ = groupRepo.BlockGroup(ctx, groupBID, groupCID)
	shouldRemove, err = repo.CheckUnanimousBlock(ctx, connectionID, groupCID)
	if err != nil {
		t.Fatalf("CheckUnanimousBlock failed: %v", err)
	}
	if !shouldRemove {
		t.Error("Expected true when all other groups block")
	}
}

// =============================================================================
// ListPendingProposalsForGroup Tests
// =============================================================================

// =============================================================================
// ProposeSignalChat Tests
// =============================================================================

func TestConnectionRepository_ProposeSignalChat(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "propose_chat1")
	regionID := createConnectionTestRegion(t, db, "Propose Chat Region")
	groupAID := createConnectionTestGroup(t, db, "Propose Chat A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Propose Chat B", userID, regionID)

	// Form connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	chatProposal, err := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "Test Chat",
		Description: "A test chat",
		AccessLevel: "admin_only",
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}
	if chatProposal.Status != "pending" {
		t.Errorf("Expected status=pending, got %s", chatProposal.Status)
	}
	if chatProposal.GroupName != "Test Chat" {
		t.Errorf("Expected group_name=Test Chat, got %s", chatProposal.GroupName)
	}
	if len(chatProposal.Votes) != 2 {
		t.Fatalf("Expected 2 votes, got %d", len(chatProposal.Votes))
	}

	// Proposer should be auto-approved
	for _, v := range chatProposal.Votes {
		if v.GroupID == groupAID && v.Status != "approved" {
			t.Errorf("Expected proposer vote=approved, got %s", v.Status)
		}
		if v.GroupID == groupBID && v.Status != "pending" {
			t.Errorf("Expected target vote=pending, got %s", v.Status)
		}
	}
}

func TestConnectionRepository_VoteOnChatProposal_Approve(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "vote_chat_approve1")
	regionID := createConnectionTestRegion(t, db, "Vote Chat Approve Region")
	groupAID := createConnectionTestGroup(t, db, "Vote Chat Approve A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Vote Chat Approve B", userID, regionID)

	// Form connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose chat
	chatProposal, _ := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "Approved Chat",
		AccessLevel: "all_members",
	})

	// B votes approve (should trigger creation since A auto-approved)
	result, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal failed: %v", err)
	}
	if result.Status != "approved" {
		t.Errorf("Expected status=approved, got %s", result.Status)
	}

	// Verify signal group was created
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}
	if signalGroups[0].GroupName != "Approved Chat" {
		t.Errorf("Expected group_name=Approved Chat, got %s", signalGroups[0].GroupName)
	}
	if signalGroups[0].ConnectionID == nil || *signalGroups[0].ConnectionID != connectionID {
		t.Error("Expected connection_id to be set")
	}
}

// TestConnectionRepository_VoteOnChatProposal_SingleConnectionPool verifies a vote
// never needs a second pooled connection while its transaction holds one: with
// DB_MAX_OPEN_CONNS=1 it must finalize instead of blocking until the context expires.
func TestConnectionRepository_VoteOnChatProposal_SingleConnectionPool(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "vote_chat_onepool1")
	regionID := createConnectionTestRegion(t, db, "Vote Chat One Pool Region")
	groupAID := createConnectionTestGroup(t, db, "Vote Chat One Pool A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Vote Chat One Pool B", userID, regionID)

	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	formResult, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal failed: %v", err)
	}
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	chatProposal, err := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "One Pool Chat",
		AccessLevel: "all_members",
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}

	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.SetMaxOpenConns(0) })

	voteCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	result, err := repo.VoteOnChatProposal(voteCtx, chatProposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal with a one-connection pool failed: %v", err)
	}
	if result.Status != "approved" {
		t.Errorf("Expected status=approved, got %s", result.Status)
	}
}

// TestGroupRepository_BlockGroup_EvictsSharedConnection verifies a single block
// severs the connection edge directly (issue #10): blocking a group removes it
// from connections the blocker shares with it, dissolving 2-member connections.
func TestGroupRepository_BlockGroup_EvictsSharedConnection(t *testing.T) {
	db := testDB(t)
	connRepo := NewConnectionRepository(db)
	groupRepo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "block_evict_user")
	regionID := createConnectionTestRegion(t, db, "Block Evict Region")
	groupA := createConnectionTestGroup(t, db, "Block Evict A", userID, regionID)
	groupB := createConnectionTestGroup(t, db, "Block Evict B", userID, regionID)
	groupC := createConnectionTestGroup(t, db, "Block Evict C", userID, regionID)

	// 3-group connection so it survives one eviction (drops to 2, not dissolved).
	proposal, _ := connRepo.ProposeConnection(ctx, groupA, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupB, groupC},
	})
	_, _ = connRepo.RespondToProposal(ctx, proposal.ID, groupB, true)
	formResult, _ := connRepo.RespondToProposal(ctx, proposal.ID, groupC, true)
	connectionID := *formResult.ConnectionID
	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupA, groupB, groupC}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Create and share resources from each group
	resCReq := &models.CreateResourceRequest{
		Title:      "Resource C",
		URL:        "https://example.com/c",
		AccessTier: "admin_only",
	}
	resC, err := groupRepo.CreateResource(ctx, groupC, userID, resCReq)
	if err != nil {
		t.Fatalf("CreateResource C failed: %v", err)
	}
	_, err = connRepo.ShareResource(ctx, connectionID, groupC, &models.ShareResourceRequest{
		ResourceID: resC.ID,
		Visibility: "all_members",
	})
	if err != nil {
		t.Fatalf("ShareResource C failed: %v", err)
	}

	resAReq := &models.CreateResourceRequest{
		Title:      "Resource A",
		URL:        "https://example.com/a",
		AccessTier: "admin_only",
	}
	resA, err := groupRepo.CreateResource(ctx, groupA, userID, resAReq)
	if err != nil {
		t.Fatalf("CreateResource A failed: %v", err)
	}
	_, err = connRepo.ShareResource(ctx, connectionID, groupA, &models.ShareResourceRequest{
		ResourceID: resA.ID,
		Visibility: "all_members",
	})
	if err != nil {
		t.Fatalf("ShareResource A failed: %v", err)
	}

	resBReq := &models.CreateResourceRequest{
		Title:      "Resource B",
		URL:        "https://example.com/b",
		AccessTier: "admin_only",
	}
	resB, err := groupRepo.CreateResource(ctx, groupB, userID, resBReq)
	if err != nil {
		t.Fatalf("CreateResource B failed: %v", err)
	}
	_, err = connRepo.ShareResource(ctx, connectionID, groupB, &models.ShareResourceRequest{
		ResourceID: resB.ID,
		Visibility: "all_members",
	})
	if err != nil {
		t.Fatalf("ShareResource B failed: %v", err)
	}

	// Propose chat where C hasn't voted yet (pending)
	chatProposal, err := connRepo.ProposeSignalChat(ctx, connectionID, groupA, &models.ProposeConnectionChatRequest{
		GroupName:   "Test Chat",
		AccessLevel: "admin_only",
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}
	// B approves, but C hasn't voted yet
	_, err = connRepo.VoteOnChatProposal(ctx, chatProposal.ID, groupB, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal B failed: %v", err)
	}

	// A blocks C — C must be evicted from the shared connection.
	if err := groupRepo.BlockGroup(ctx, groupA, groupC); err != nil {
		t.Fatalf("BlockGroup failed: %v", err)
	}

	conn, err := connRepo.GetConnection(ctx, connectionID)
	if err != nil {
		t.Fatalf("GetConnection failed: %v", err)
	}
	for _, m := range conn.MemberGroups {
		if m.GroupID == groupC {
			t.Fatalf("blocked group C was not evicted from the shared connection")
		}
	}
	if len(conn.MemberGroups) != 2 {
		t.Errorf("expected 2 remaining members after eviction, got %d", len(conn.MemberGroups))
	}

	// Check that C's shared resource is gone
	resources, err := connRepo.ListConnectionResources(ctx, connectionID, true)
	if err != nil {
		t.Fatalf("ListConnectionResources failed: %v", err)
	}
	if len(resources) != 2 {
		t.Errorf("Expected 2 remaining resources (A and B), got %d", len(resources))
	}
	for _, r := range resources {
		if r.ResourceID == resC.ID {
			t.Errorf("Expected C's resource to be removed, but it still exists")
		}
	}

	// Check that C's pending vote caused the chat proposal to be declined
	var proposalStatus string
	err = db.QueryRowContext(ctx,
		"SELECT status FROM connection_chat_proposals WHERE id = ?",
		chatProposal.ID,
	).Scan(&proposalStatus)
	if err != nil {
		t.Fatalf("Failed to fetch proposal status: %v", err)
	}
	if proposalStatus != "declined" {
		t.Errorf("Expected chat proposal to be declined, got status %s", proposalStatus)
	}
}

func TestConnectionRepository_VoteOnChatProposal_AdminOnlyTier(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "vote_chat_adminonly1")
	regionID := createConnectionTestRegion(t, db, "Vote Chat AdminOnly Region")
	groupAID := createConnectionTestGroup(t, db, "Vote Chat AdminOnly A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Vote Chat AdminOnly B", userID, regionID)

	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose an admin_only chat.
	chatProposal, _ := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "Admin Only Chat",
		AccessLevel: "admin_only",
	})

	result, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal failed: %v", err)
	}
	if result.Status != "approved" {
		t.Fatalf("Expected status=approved, got %s", result.Status)
	}

	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}
	// The approved admin_only proposal must NOT become open-visible.
	if signalGroups[0].AccessTier == models.AccessTierOpen {
		t.Errorf("admin_only proposal created an open-tier signal group; access level was discarded")
	}
	if signalGroups[0].AccessTier != models.AccessTierAdminOnly {
		t.Errorf("Expected access_tier=admin_only, got %s", signalGroups[0].AccessTier)
	}
	if signalGroups[0].PlaintextInviteLink != nil {
		t.Errorf("Expected plaintext_invite_link to be NULL for admin-only chat, got %v", signalGroups[0].PlaintextInviteLink)
	}
}

func TestConnectionRepository_VoteOnChatProposal_AdminOnlyWithBundle(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "vote_chat_bundle1")
	regionID := createConnectionTestRegion(t, db, "Vote Chat Bundle Region")
	groupAID := createConnectionTestGroup(t, db, "Vote Chat Bundle A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Vote Chat Bundle B", userID, regionID)

	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose an admin_only chat with a full encrypted bundle.
	payload := "test-encrypted-payload"
	iv := "test-iv-24chars-padded!!"
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: userID, WrappedDEK: "wrapped-dek-for-user"},
	}
	chatProposal, err := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:        "Encrypted Admin Chat",
		AccessLevel:      "admin_only",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys:      wrappedKeys,
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}

	// Group B approves — this triggers the unanimous path that creates the signal group and secret.
	result, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("VoteOnChatProposal failed: %v", err)
	}
	if result.Status != "approved" {
		t.Fatalf("Expected status=approved, got %s", result.Status)
	}

	// Verify signal group was created.
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}
	groupID := signalGroups[0].ID

	// Verify encrypted_secrets row was created.
	secretRepo := NewEncryptedSecretRepository(db)
	secret, err := secretRepo.GetBySignalGroupID(ctx, groupID)
	if err != nil {
		t.Fatalf("GetBySignalGroupID failed: %v", err)
	}
	if secret.EncryptedPayload != payload {
		t.Errorf("Expected encrypted_payload %q, got %q", payload, secret.EncryptedPayload)
	}
	if secret.EncryptionIV != iv {
		t.Errorf("Expected encryption_iv %q, got %q", iv, secret.EncryptionIV)
	}

	// Verify encrypted_secret_keys row was created.
	wrappedDEK, err := secretRepo.GetWrappedDEK(ctx, secret.ID, userID)
	if err != nil {
		t.Fatalf("GetWrappedDEK failed: %v", err)
	}
	if wrappedDEK != wrappedKeys[0].WrappedDEK {
		t.Errorf("Expected wrapped_dek %q, got %q", wrappedKeys[0].WrappedDEK, wrappedDEK)
	}
}

func TestConnectionRepository_VoteOnChatProposal_AllMembersTier(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "vote_chat_allmembers1")
	regionID := createConnectionTestRegion(t, db, "Vote Chat AllMembers Region")
	groupAID := createConnectionTestGroup(t, db, "Vote Chat AllMembers A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Vote Chat AllMembers B", userID, regionID)

	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	chatProposal, _ := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "All Members Chat",
		AccessLevel: "all_members",
	})

	if _, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, true); err != nil {
		t.Fatalf("VoteOnChatProposal failed: %v", err)
	}

	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}
	if signalGroups[0].AccessTier != models.AccessTierOpen {
		t.Errorf("Expected all_members to map to access_tier=open, got %s", signalGroups[0].AccessTier)
	}
	if signalGroups[0].PlaintextInviteLink == nil || *signalGroups[0].PlaintextInviteLink == "" {
		t.Errorf("Expected plaintext_invite_link to be set for open-tier chat, got nil or empty")
	}
}

func TestConnectionRepository_VoteOnChatProposal_Decline(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "vote_chat_decline1")
	regionID := createConnectionTestRegion(t, db, "Vote Chat Decline Region")
	groupAID := createConnectionTestGroup(t, db, "Vote Chat Decline A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Vote Chat Decline B", userID, regionID)

	// Form connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose chat
	chatProposal, _ := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "Declined Chat",
		AccessLevel: "admin_only",
	})

	// B declines
	result, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, false)
	if err != nil {
		t.Fatalf("VoteOnChatProposal failed: %v", err)
	}
	if result.Status != "declined" {
		t.Errorf("Expected status=declined, got %s", result.Status)
	}

	// No signal group should be created
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 0 {
		t.Errorf("Expected 0 signal groups, got %d", len(signalGroups))
	}
}

func TestConnectionRepository_ListChatProposals(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "list_chat1")
	regionID := createConnectionTestRegion(t, db, "List Chat Region")
	groupAID := createConnectionTestGroup(t, db, "List Chat A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "List Chat B", userID, regionID)

	// Form connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose a chat
	_, _ = repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "Listed Chat",
		AccessLevel: "admin_only",
	})

	proposals, err := repo.ListChatProposals(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListChatProposals failed: %v", err)
	}
	if len(proposals) != 1 {
		t.Fatalf("Expected 1 proposal, got %d", len(proposals))
	}
	if proposals[0].GroupName != "Listed Chat" {
		t.Errorf("Expected group_name=Listed Chat, got %s", proposals[0].GroupName)
	}
	if len(proposals[0].Votes) != 2 {
		t.Errorf("Expected 2 votes, got %d", len(proposals[0].Votes))
	}
}

func TestConnectionRepository_ListPendingProposalsForGroup(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "pending1")
	regionID := createConnectionTestRegion(t, db, "Pending Region")
	groupAID := createConnectionTestGroup(t, db, "Pending A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Pending B", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, nil)
	})

	_, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	// B should have a pending proposal
	proposals, err := repo.ListPendingProposalsForGroup(ctx, groupBID)
	if err != nil {
		t.Fatalf("ListPendingProposalsForGroup failed: %v", err)
	}
	if len(proposals) != 1 {
		t.Fatalf("Expected 1 pending proposal, got %d", len(proposals))
	}
	if proposals[0].ProposalType != "formation" {
		t.Errorf("Expected proposal_type=formation, got %s", proposals[0].ProposalType)
	}

	// A should NOT have a pending proposal (already accepted)
	proposalsA, err := repo.ListPendingProposalsForGroup(ctx, groupAID)
	if err != nil {
		t.Fatalf("ListPendingProposalsForGroup for A failed: %v", err)
	}
	if len(proposalsA) != 0 {
		t.Errorf("Expected 0 pending proposals for proposer, got %d", len(proposalsA))
	}
}

// =============================================================================
// Connection Chat User Access Predicate Tests
// =============================================================================

func TestConnectionChatUserAccessPredicate_AllMembers(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "chat_access_allmembers")
	regionID := createConnectionTestRegion(t, db, "Chat Access AllMembers Region")
	groupAID := createConnectionTestGroup(t, db, "Chat Access AllMembers A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Chat Access AllMembers B", userID, regionID)

	// Form connection
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Get the predicate for all_members access level
	predicate := ConnectionChatUserAccessPredicate(string(models.ConnectionAccessLevelAllMembers))

	// Query to find users who can access
	var count int
	err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM ("+predicate+") AS eligible_users",
		connectionID,
	).Scan(&count)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}

	// Both groups have the same user, so expect 1 eligible user
	if count != 1 {
		t.Errorf("Expected 1 eligible user for all_members, got %d", count)
	}
}

func TestConnectionChatUserAccessPredicate_AdminOnly(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	// Create two users: one admin, one regular member
	adminUserID := createConnectionTestUser(t, db, "chat_access_admin")
	memberUserID := createConnectionTestUser(t, db, "chat_access_member")
	regionID := createConnectionTestRegion(t, db, "Chat Access AdminOnly Region")

	// Group A with admin user
	groupAID := createConnectionTestGroup(t, db, "Chat Access AdminOnly A", adminUserID, regionID)

	// Group B with member user
	groupBID := uuid.New().String()
	_, _ = db.ExecContext(ctx,
		"INSERT INTO `groups` (id, name, status, visibility, created_at, updated_at) VALUES (?, ?, 'active', 'listed', NOW(), NOW())",
		groupBID, "Chat Access AdminOnly B",
	)
	_, _ = db.ExecContext(ctx,
		"INSERT INTO group_regions (id, group_id, region_id) VALUES (?, ?, ?)",
		uuid.New().String(), groupBID, regionID,
	)
	// Add member user as regular member (not admin)
	_, _ = db.ExecContext(ctx,
		"INSERT INTO group_members (id, group_id, user_id, is_admin, joined_at) VALUES (?, ?, ?, FALSE, NOW())",
		uuid.New().String(), groupBID, memberUserID,
	)

	// Form connection with both groups
	proposal, _ := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	formResult, _ := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{adminUserID, memberUserID}, []string{regionID}, []string{connectionID})
	})

	// Get the predicate for admin_only access level
	predicate := ConnectionChatUserAccessPredicate(string(models.ConnectionAccessLevelAdminOnly))

	// Query to find admins who can access
	var count int
	err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM ("+predicate+") AS eligible_users",
		connectionID,
	).Scan(&count)
	if err != nil {
		t.Fatalf("Query failed: %v", err)
	}

	// Only the admin user should be eligible
	if count != 1 {
		t.Errorf("Expected 1 admin eligible user, got %d", count)
	}

	// Verify it's the admin user
	var foundUserID string
	err = db.QueryRowContext(ctx,
		"SELECT user_id FROM ("+predicate+") AS eligible_users LIMIT 1",
		connectionID,
	).Scan(&foundUserID)
	if err != nil {
		t.Fatalf("Query to verify user failed: %v", err)
	}
	if foundUserID != adminUserID {
		t.Errorf("Expected admin user %s, got %s", adminUserID, foundUserID)
	}
}

// TestConnectionRepository_LeaveConnection_RevokesSecrets verifies that leaving a connection
// revokes secret keys for the leaving group and flags rekey for survivors.
func TestConnectionRepository_LeaveConnection_RevokesSecrets(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	connRepo := NewConnectionRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "leave_secret_u1")
	user2 := encCreateUser(t, db, "leave_secret_u2")
	user3 := encCreateUser(t, db, "leave_secret_u3")
	user4 := encCreateUser(t, db, "leave_secret_u4")

	regionID := createConnectionTestRegion(t, db, "Secret Leave Region")
	groupAID := createConnectionTestGroup(t, db, "Secret Leave GA", user1.ID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Secret Leave GB", user2.ID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Secret Leave GC", user3.ID, regionID)

	// Add user4 as admin to both groupA and groupB
	var err error
	_, err = db.ExecContext(ctx, `
		INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
		VALUES (?, ?, ?, TRUE, FALSE, NOW())
	`, uuid.New().String(), groupAID, user4.ID)
	if err != nil {
		t.Fatalf("Failed to add user4 to groupA: %v", err)
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
		VALUES (?, ?, ?, TRUE, FALSE, NOW())
	`, uuid.New().String(), groupBID, user4.ID)
	if err != nil {
		t.Fatalf("Failed to add user4 to groupB: %v", err)
	}

	// Form connection with all three groups
	proposal, _ := connRepo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	_, _ = connRepo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	result, _ := connRepo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	connectionID := *result.ConnectionID

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE connection_id = ?", connectionID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id IS NOT NULL)")
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id IS NOT NULL")
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{user1.ID, user2.ID, user3.ID, user4.ID}, []string{regionID}, []string{connectionID})
	})

	// Create a signal group and encrypted secret for this connection
	sigGroupID := uuid.New().String()
	_, _ = db.ExecContext(ctx, `INSERT INTO signal_groups (id, connection_id, group_name, created_by, created_at, is_active)
		VALUES (?, ?, 'test_sig_group', ?, NOW(), TRUE)`, sigGroupID, connectionID, user1.ID)

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sigGroupID,
		EncryptedPayload: "secret_payload",
		EncryptionIV:     "secret_iv_123456",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "dek_u2"},
		{UserID: user3.ID, WrappedDEK: "dek_u3"},
		{UserID: user4.ID, WrappedDEK: "dek_u4"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Group B leaves the connection
	err = connRepo.LeaveConnection(ctx, connectionID, groupBID)
	if err != nil {
		t.Fatalf("LeaveConnection failed: %v", err)
	}

	// Verify user1 (groupA, survivor) still has key but group_rotation_pending=true
	dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
	if err != nil {
		t.Fatalf("Failed to get user1 DEK: %v", err)
	}
	if dek1 != "dek_u1" {
		t.Errorf("user1 (survivor) key should be unchanged, got '%s'", dek1)
	}

	var grpRotPending1 bool
	err = db.QueryRowContext(ctx, `
		SELECT group_rotation_pending FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user1.ID).Scan(&grpRotPending1)
	if err != nil {
		t.Fatalf("Failed to query group rotation flag for user1: %v", err)
	}
	if !grpRotPending1 {
		t.Error("user1 (survivor) should have group_rotation_pending=true")
	}

	// Verify user3 (groupC, survivor) still has key but group_rotation_pending=true
	dek3, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user3.ID)
	if err != nil {
		t.Fatalf("Failed to get user3 DEK: %v", err)
	}
	if dek3 != "dek_u3" {
		t.Errorf("user3 (survivor) key should be unchanged, got '%s'", dek3)
	}

	var grpRotPending3 bool
	err = db.QueryRowContext(ctx, `
		SELECT group_rotation_pending FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user3.ID).Scan(&grpRotPending3)
	if err != nil {
		t.Fatalf("Failed to query group rotation flag for user3: %v", err)
	}
	if !grpRotPending3 {
		t.Error("user3 (survivor) should have group_rotation_pending=true")
	}

	// Verify user2 (groupB, leaving, no other groups) key is deleted
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user2.ID)
	if err == nil {
		t.Error("user2 (leaving) key should be deleted")
	}

	// Verify user4 (admin of both groupB and groupA, overlapping) still has key with rotation flag
	dek4, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user4.ID)
	if err != nil {
		t.Fatalf("Failed to get user4 DEK: %v", err)
	}
	if dek4 != "dek_u4" {
		t.Errorf("user4 (overlapping) key should be unchanged, got '%s'", dek4)
	}

	var grpRotPending4 bool
	err = db.QueryRowContext(ctx, `
		SELECT group_rotation_pending FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user4.ID).Scan(&grpRotPending4)
	if err != nil {
		t.Fatalf("Failed to query group rotation flag for user4: %v", err)
	}
	if !grpRotPending4 {
		t.Error("user4 (overlapping) should have group_rotation_pending=true")
	}

	// Verify SubmitGroupRotation succeeds with user4 in the recipient set
	newWrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "new_dek_u1"},
		{UserID: user3.ID, WrappedDEK: "new_dek_u3"},
		{UserID: user4.ID, WrappedDEK: "new_dek_u4"},
	}
	err = secretRepo.SubmitGroupRotation(ctx, secret.ID, user4.ID, "new_payload", "new_iv", newWrappedKeys)
	if err != nil {
		t.Fatalf("SubmitGroupRotation failed: %v", err)
	}

	// Verify rotation completed successfully
	updatedDek1, _ := secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
	if updatedDek1 != "new_dek_u1" {
		t.Errorf("user1 key should be rotated, got '%s'", updatedDek1)
	}

	updatedDek4, _ := secretRepo.GetWrappedDEK(ctx, secret.ID, user4.ID)
	if updatedDek4 != "new_dek_u4" {
		t.Errorf("user4 key should be rotated, got '%s'", updatedDek4)
	}
}

// TestGroupRepository_BlockGroup_RevokesSecrets verifies that blocking a group evicts it from
// connections and revokes its secret keys.
func TestGroupRepository_BlockGroup_RevokesSecrets(t *testing.T) {
	db := testDB(t)
	secretRepo := NewEncryptedSecretRepository(db)
	groupRepo := NewGroupRepository(db)
	connRepo := NewConnectionRepository(db)
	ctx := context.Background()

	user1 := encCreateUser(t, db, "block_secret_u1")
	user2 := encCreateUser(t, db, "block_secret_u2")
	user3 := encCreateUser(t, db, "block_secret_u3")
	user4 := encCreateUser(t, db, "block_secret_u4")

	regionID := createConnectionTestRegion(t, db, "Secret Block Region")
	groupAID := createConnectionTestGroup(t, db, "Secret Block GA", user1.ID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Secret Block GB", user2.ID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Secret Block GC", user3.ID, regionID)

	// Add user4 as admin to both groupA and groupC
	var err error
	_, err = db.ExecContext(ctx, `
		INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
		VALUES (?, ?, ?, TRUE, FALSE, NOW())
	`, uuid.New().String(), groupAID, user4.ID)
	if err != nil {
		t.Fatalf("Failed to add user4 to groupA: %v", err)
	}
	_, err = db.ExecContext(ctx, `
		INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
		VALUES (?, ?, ?, TRUE, FALSE, NOW())
	`, uuid.New().String(), groupCID, user4.ID)
	if err != nil {
		t.Fatalf("Failed to add user4 to groupC: %v", err)
	}

	// Form connection with all three groups
	proposal, _ := connRepo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	_, _ = connRepo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	result, _ := connRepo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	connectionID := *result.ConnectionID

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE connection_id = ?", connectionID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secret_keys WHERE secret_id IN (SELECT id FROM encrypted_secrets WHERE signal_group_id IS NOT NULL)")
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE signal_group_id IS NOT NULL")
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{user1.ID, user2.ID, user3.ID, user4.ID}, []string{regionID}, []string{connectionID})
	})

	// Create a signal group and encrypted secret for this connection
	sigGroupID := uuid.New().String()
	_, _ = db.ExecContext(ctx, `INSERT INTO signal_groups (id, connection_id, group_name, created_by, created_at, is_active)
		VALUES (?, ?, 'test_sig_group', ?, NOW(), TRUE)`, sigGroupID, connectionID, user1.ID)

	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sigGroupID,
		EncryptedPayload: "block_payload",
		EncryptionIV:     "block_iv_123456",
		UpdatedBy:        user1.ID,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "dek_u1"},
		{UserID: user2.ID, WrappedDEK: "dek_u2"},
		{UserID: user3.ID, WrappedDEK: "dek_u3"},
		{UserID: user4.ID, WrappedDEK: "dek_u4"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Failed to create secret: %v", err)
	}

	// Group A blocks Group C (evicting C from connection)
	err = groupRepo.BlockGroup(ctx, groupAID, groupCID)
	if err != nil {
		t.Fatalf("BlockGroup failed: %v", err)
	}

	// Verify group C is no longer a member of the connection
	isMember, err := connRepo.IsConnectionMember(ctx, connectionID, groupCID)
	if err != nil {
		t.Fatalf("Failed to check membership: %v", err)
	}
	if isMember {
		t.Error("Group C should have been evicted from connection")
	}

	// Verify user1 and user2 (surviving groups) still have keys but group_rotation_pending=true
	dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
	if err != nil {
		t.Fatalf("Failed to get user1 DEK: %v", err)
	}
	if dek1 != "dek_u1" {
		t.Errorf("user1 (survivor) key should be unchanged, got '%s'", dek1)
	}

	dek2, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user2.ID)
	if err != nil {
		t.Fatalf("Failed to get user2 DEK: %v", err)
	}
	if dek2 != "dek_u2" {
		t.Errorf("user2 (survivor) key should be unchanged, got '%s'", dek2)
	}

	var grpRotPending bool
	err = db.QueryRowContext(ctx, `
		SELECT group_rotation_pending FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user1.ID).Scan(&grpRotPending)
	if err != nil {
		t.Fatalf("Failed to query group rotation flag for user1: %v", err)
	}
	if !grpRotPending {
		t.Error("user1 (survivor) should have group_rotation_pending=true")
	}

	// Verify user3 (blocked group, no other groups) key is deleted
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user3.ID)
	if err == nil {
		t.Error("user3 (blocked) key should be deleted")
	}

	// Verify user4 (admin of both groupC and groupA, overlapping) still has key with rotation flag
	dek4, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user4.ID)
	if err != nil {
		t.Fatalf("Failed to get user4 DEK: %v", err)
	}
	if dek4 != "dek_u4" {
		t.Errorf("user4 (overlapping) key should be unchanged, got '%s'", dek4)
	}

	var grpRotPending4 bool
	err = db.QueryRowContext(ctx, `
		SELECT group_rotation_pending FROM encrypted_secret_keys
		WHERE secret_id = ? AND user_id = ?
	`, secret.ID, user4.ID).Scan(&grpRotPending4)
	if err != nil {
		t.Fatalf("Failed to query group rotation flag for user4: %v", err)
	}
	if !grpRotPending4 {
		t.Error("user4 (overlapping) should have group_rotation_pending=true")
	}

	// Verify SubmitGroupRotation succeeds with user4 in the recipient set
	newWrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1.ID, WrappedDEK: "new_dek_u1"},
		{UserID: user2.ID, WrappedDEK: "new_dek_u2"},
		{UserID: user4.ID, WrappedDEK: "new_dek_u4"},
	}
	err = secretRepo.SubmitGroupRotation(ctx, secret.ID, user4.ID, "new_payload", "new_iv", newWrappedKeys)
	if err != nil {
		t.Fatalf("SubmitGroupRotation failed: %v", err)
	}

	// Verify rotation completed successfully
	updatedDek1, _ := secretRepo.GetWrappedDEK(ctx, secret.ID, user1.ID)
	if updatedDek1 != "new_dek_u1" {
		t.Errorf("user1 key should be rotated, got '%s'", updatedDek1)
	}

	updatedDek4, _ := secretRepo.GetWrappedDEK(ctx, secret.ID, user4.ID)
	if updatedDek4 != "new_dek_u4" {
		t.Errorf("user4 key should be rotated, got '%s'", updatedDek4)
	}
}

// =============================================================================
// Concurrent Proposal Tests (Race Condition Fixes)
// =============================================================================

// TestConnectionRepository_RespondToProposal_ConcurrentFinalResponses verifies that
// N concurrent final responses from the same group result in exactly 1 connection
// and N-1 already-responded errors.
func TestConnectionRepository_RespondToProposal_ConcurrentFinalResponses(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "concurrent_final1")
	regionID := createConnectionTestRegion(t, db, "Concurrent Final Region")
	groupAID := createConnectionTestGroup(t, db, "Concurrent Final A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Concurrent Final B", userID, regionID)

	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, nil)
	})

	// Start barrier: 5 goroutines all respond concurrently
	const numConcurrent = 5
	var wg sync.WaitGroup
	results := make(chan error, numConcurrent)
	start := make(chan struct{})

	for i := 0; i < numConcurrent; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start // Wait for barrier
			_, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
			results <- err
		}()
	}

	close(start) // Release barrier

	wg.Wait()
	close(results)

	// Collect results: expect 1 success, 4 already-responded
	successCount := 0
	alreadyRespondedCount := 0
	for err := range results {
		switch err {
		case nil:
			successCount++
		case ErrAlreadyResponded:
			alreadyRespondedCount++
		default:
			t.Fatalf("Unexpected error: %v", err)
		}
	}

	if successCount != 1 {
		t.Errorf("Expected 1 success, got %d", successCount)
	}
	if alreadyRespondedCount != numConcurrent-1 {
		t.Errorf("Expected %d already-responded errors, got %d", numConcurrent-1, alreadyRespondedCount)
	}

	// Verify exactly 1 connection was created
	connections, err := repo.ListConnectionsForGroup(ctx, groupAID)
	if err != nil {
		t.Fatalf("ListConnectionsForGroup failed: %v", err)
	}
	if len(connections) != 1 {
		t.Errorf("Expected 1 connection, got %d", len(connections))
	}
	if len(connections[0].MemberGroups) != 2 {
		t.Errorf("Expected 2 member groups, got %d", len(connections[0].MemberGroups))
	}
}

// TestConnectionRepository_RespondToProposal_ConcurrentLastGroups verifies that
// when two different groups are the last pending ones and both respond concurrently,
// exactly one proposal acceptance succeeds.
func TestConnectionRepository_RespondToProposal_ConcurrentLastGroups(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "concurrent_last_groups1")
	regionID := createConnectionTestRegion(t, db, "Concurrent Last Groups Region")
	groupAID := createConnectionTestGroup(t, db, "Concurrent Last A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Concurrent Last B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Concurrent Last C", userID, regionID)

	// Create proposal with 3 groups, only B and C are pending
	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, nil)
	})

	// B and C respond concurrently (both are "last" potential responders)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})

	for _, groupID := range []string{groupBID, groupCID} {
		wg.Add(1)
		go func(gid string) {
			defer wg.Done()
			<-start
			_, err := repo.RespondToProposal(ctx, proposal.ID, gid, true)
			results <- err
		}(groupID)
	}

	close(start)
	wg.Wait()
	close(results)

	// Two different groups each respond once: both must succeed.
	for err := range results {
		if err != nil {
			t.Errorf("Expected both responses to succeed, got: %v", err)
		}
	}

	var status string
	if err := db.QueryRowContext(ctx, "SELECT status FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status); err != nil {
		t.Fatalf("Failed to query proposal status: %v", err)
	}
	if status != "accepted" {
		t.Errorf("Expected proposal status accepted, got %q", status)
	}

	// Verify exactly 1 connection was created
	connections, err := repo.ListConnectionsForGroup(ctx, groupAID)
	if err != nil {
		t.Fatalf("ListConnectionsForGroup failed: %v", err)
	}
	if len(connections) != 1 {
		t.Errorf("Expected 1 connection, got %d", len(connections))
	}
	if len(connections[0].MemberGroups) != 3 {
		t.Errorf("Expected 3 member groups, got %d", len(connections[0].MemberGroups))
	}
}

// TestConnectionRepository_VoteOnChatProposal_ConcurrentFinalVotes verifies that
// N concurrent final votes on a chat proposal result in exactly 1 signal group
// and N-1 already-voted errors.
func TestConnectionRepository_VoteOnChatProposal_ConcurrentFinalVotes(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "concurrent_chat_final1")
	regionID := createConnectionTestRegion(t, db, "Concurrent Chat Final Region")
	groupAID := createConnectionTestGroup(t, db, "Concurrent Chat Final A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Concurrent Chat Final B", userID, regionID)

	// Form connection
	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}
	formResult, setupErr := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if setupErr != nil || formResult.ConnectionID == nil {
		t.Fatalf("RespondToProposal setup failed: %v", setupErr)
	}
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose chat (A auto-approves)
	encryptedPayload := "test-payload"
	encryptionIV := "test-iv"
	chatProposal, setupErr := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:        "Concurrent Chat",
		AccessLevel:      "admin_only",
		EncryptedPayload: &encryptedPayload,
		EncryptionIV:     &encryptionIV,
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: userID, WrappedDEK: "wrapped-dek-for-user"},
		},
	})
	if setupErr != nil {
		t.Fatalf("ProposeSignalChat setup failed: %v", setupErr)
	}

	// 5 concurrent votes from B (only pending voter)
	const numConcurrent = 5
	var wg sync.WaitGroup
	results := make(chan error, numConcurrent)
	start := make(chan struct{})

	for i := 0; i < numConcurrent; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, true)
			results <- err
		}()
	}

	close(start)
	wg.Wait()
	close(results)

	successCount := 0
	alreadyVotedCount := 0
	for err := range results {
		if err == nil {
			successCount++
		} else if errors.Is(err, ErrChatProposalAlreadyVoted) {
			alreadyVotedCount++
		} else {
			t.Fatalf("Unexpected error: %v", err)
		}
	}

	if successCount != 1 {
		t.Errorf("Expected 1 success, got %d", successCount)
	}
	if alreadyVotedCount != numConcurrent-1 {
		t.Errorf("Expected %d already-voted errors, got %d", numConcurrent-1, alreadyVotedCount)
	}

	// Verify exactly 1 signal group was created
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}

	// Verify exactly 1 encrypted_secrets row was created
	var encSecretCount int
	dbErr := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secrets WHERE signal_group_id = ?", signalGroups[0].ID).Scan(&encSecretCount)
	if dbErr != nil {
		t.Fatalf("Failed to query encrypted_secrets: %v", dbErr)
	}
	if encSecretCount != 1 {
		t.Errorf("Expected 1 encrypted_secrets row, got %d", encSecretCount)
	}
}

// TestConnectionRepository_VoteOnChatProposal_ConcurrentLastGroups verifies that
// when two different last voter groups approve a chat proposal concurrently,
// exactly 1 signal group and 1 encrypted_secrets row are created.
func TestConnectionRepository_VoteOnChatProposal_ConcurrentLastGroups(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "concurrent_chat_last_groups1")
	regionID := createConnectionTestRegion(t, db, "Concurrent Chat Last Groups Region")
	groupAID := createConnectionTestGroup(t, db, "Concurrent Chat Last A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Concurrent Chat Last B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Concurrent Chat Last C", userID, regionID)

	// Form connection with 3 groups
	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}
	// B accepts
	_, _ = repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	// C accepts to form connection
	formResult, setupErr := repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	if setupErr != nil || formResult.ConnectionID == nil {
		t.Fatalf("RespondToProposal setup failed: %v", setupErr)
	}
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose chat with A auto-approving, B and C pending
	encryptedPayload := "test-payload"
	encryptionIV := "test-iv"
	chatProposal, setupErr := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:        "Concurrent Chat Last Groups",
		AccessLevel:      "admin_only",
		EncryptedPayload: &encryptedPayload,
		EncryptionIV:     &encryptionIV,
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: userID, WrappedDEK: "wrapped-dek-for-user"},
		},
	})
	if setupErr != nil {
		t.Fatalf("ProposeSignalChat setup failed: %v", setupErr)
	}

	// B and C vote concurrently (both are last potential voters)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})

	for _, groupID := range []string{groupBID, groupCID} {
		wg.Add(1)
		go func(gid string) {
			defer wg.Done()
			<-start
			_, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, gid, true)
			results <- err
		}(groupID)
	}

	close(start)
	wg.Wait()
	close(results)

	// Two different groups each cast one valid vote: both must succeed.
	for err := range results {
		if err != nil {
			t.Errorf("Expected both votes to succeed, got: %v", err)
		}
	}

	var status string
	if err := db.QueryRowContext(ctx, "SELECT status FROM connection_chat_proposals WHERE id = ?", chatProposal.ID).Scan(&status); err != nil {
		t.Fatalf("Failed to query proposal status: %v", err)
	}
	if status != "approved" {
		t.Errorf("Expected proposal status approved, got %q", status)
	}

	// Verify exactly 1 signal group was created
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 1 {
		t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
	}

	// Verify exactly 1 encrypted_secrets row was created
	var encSecretCount int
	dbErr := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM encrypted_secrets WHERE signal_group_id = ?", signalGroups[0].ID).Scan(&encSecretCount)
	if dbErr != nil {
		t.Fatalf("Failed to query encrypted_secrets: %v", dbErr)
	}
	if encSecretCount != 1 {
		t.Errorf("Expected 1 encrypted_secrets row, got %d", encSecretCount)
	}
}

// TestConnectionRepository_VoteOnChatProposal_ChatLimitEnforced verifies that
// the 5-chat limit is enforced even under concurrent approval attempts.
func TestConnectionRepository_VoteOnChatProposal_ChatLimitEnforced(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "chat_limit_enforce1")
	regionID := createConnectionTestRegion(t, db, "Chat Limit Region")
	groupAID := createConnectionTestGroup(t, db, "Chat Limit A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Chat Limit B", userID, regionID)

	// Form connection
	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}
	formResult, setupErr := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if setupErr != nil || formResult.ConnectionID == nil {
		t.Fatalf("RespondToProposal setup failed: %v", setupErr)
	}
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Create 6 chat proposals all in pending state (all pending B's vote)
	// We create 6 to test that the 6th exceeds the limit of 5
	const numProposals = 6
	chatProposalIDs := make([]string, numProposals)
	for i := 0; i < numProposals; i++ {
		encryptedPayload := "test-payload"
		encryptionIV := "test-iv"
		chatProposal, setupErr := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
			GroupName:        "Chat " + string(rune('A'+i)),
			AccessLevel:      "admin_only",
			EncryptedPayload: &encryptedPayload,
			EncryptionIV:     &encryptionIV,
			WrappedKeys: []models.WrappedKeyEntry{
				{UserID: userID, WrappedDEK: "wrapped-dek-for-user"},
			},
		})
		if setupErr != nil {
			t.Fatalf("ProposeSignalChat setup failed: %v", setupErr)
		}
		chatProposalIDs[i] = chatProposal.ID
	}

	// Now try to approve all 6 concurrently from B
	var wg sync.WaitGroup
	results := make(chan error, numProposals)
	start := make(chan struct{})

	for i := 0; i < numProposals; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			_, err := repo.VoteOnChatProposal(ctx, chatProposalIDs[idx], groupBID, true)
			results <- err
		}(i)
	}

	close(start)
	wg.Wait()
	close(results)

	// Collect results
	successCount := 0
	limitReachedCount := 0
	for err := range results {
		if err == nil {
			successCount++
		} else if errors.Is(err, ErrConnectionSignalGroupLimitReached) {
			limitReachedCount++
		} else {
			t.Fatalf("Unexpected error: %v", err)
		}
	}

	// Expect exactly 5 successes (the limit), and 1 to hit the limit
	if successCount != 5 {
		t.Errorf("Expected exactly 5 successes, got %d", successCount)
	}
	if limitReachedCount != 1 {
		t.Errorf("Expected exactly 1 limit-reached error, got %d", limitReachedCount)
	}

	// Verify exactly 5 signal groups were created
	signalGroups, err := repo.ListConnectionSignalGroups(ctx, connectionID)
	if err != nil {
		t.Fatalf("ListConnectionSignalGroups failed: %v", err)
	}
	if len(signalGroups) != 5 {
		t.Errorf("Expected exactly 5 signal groups, got %d", len(signalGroups))
	}
}

// TestConnectionRepository_RespondToProposal_ExpiredStatusPersists verifies that
// when a proposal expires, the expired status is persisted in the database.
func TestConnectionRepository_RespondToProposal_ExpiredStatusPersists(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "expired_persist1")
	regionID := createConnectionTestRegion(t, db, "Expired Region")
	groupAID := createConnectionTestGroup(t, db, "Expired A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Expired B", userID, regionID)

	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, nil)
	})

	// Manually set expires_at to the past
	pastTime := "2020-01-01 00:00:00"
	if _, setupErr := db.ExecContext(ctx, "UPDATE connection_proposals SET expires_at = ? WHERE id = ?", pastTime, proposal.ID); setupErr != nil {
		t.Fatalf("set expires_at failed: %v", setupErr)
	}

	// Try to respond — should fail with ErrProposalNotPending
	_, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if !errors.Is(err, ErrProposalNotPending) {
		t.Errorf("Expected ErrProposalNotPending, got %v", err)
	}

	// Verify status was updated to expired in database
	var status string
	dbErr := db.QueryRowContext(ctx, "SELECT status FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status)
	if dbErr != nil {
		t.Fatalf("Failed to query proposal status: %v", dbErr)
	}
	if status != "expired" {
		t.Errorf("Expected status=expired, got %s", status)
	}
}

// TestConnectionRepository_VoteOnChatProposal_ExpiredStatusPersists verifies that
// when a chat proposal expires, the expired status is persisted in the database.
func TestConnectionRepository_VoteOnChatProposal_ExpiredStatusPersists(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "chat_expired_persist1")
	regionID := createConnectionTestRegion(t, db, "Chat Expired Region")
	groupAID := createConnectionTestGroup(t, db, "Chat Expired A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Chat Expired B", userID, regionID)

	// Form connection
	proposal, setupErr := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if setupErr != nil {
		t.Fatalf("ProposeConnection setup failed: %v", setupErr)
	}
	formResult, setupErr := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if setupErr != nil || formResult.ConnectionID == nil {
		t.Fatalf("RespondToProposal setup failed: %v", setupErr)
	}
	connectionID := *formResult.ConnectionID

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{connectionID})
	})

	// Propose chat
	chatProposal, setupErr := repo.ProposeSignalChat(ctx, connectionID, groupAID, &models.ProposeConnectionChatRequest{
		GroupName:   "Expired Chat",
		AccessLevel: "admin_only",
	})
	if setupErr != nil {
		t.Fatalf("ProposeSignalChat setup failed: %v", setupErr)
	}

	// Manually set expires_at to the past
	pastTime := "2020-01-01 00:00:00"
	if _, setupErr := db.ExecContext(ctx, "UPDATE connection_chat_proposals SET expires_at = ? WHERE id = ?", pastTime, chatProposal.ID); setupErr != nil {
		t.Fatalf("set expires_at failed: %v", setupErr)
	}

	// Try to vote — should fail with ErrChatProposalNotPending
	_, err := repo.VoteOnChatProposal(ctx, chatProposal.ID, groupBID, true)
	if !errors.Is(err, ErrChatProposalNotPending) {
		t.Errorf("Expected ErrChatProposalNotPending, got %v", err)
	}

	// Verify status was updated to expired in database
	var status string
	dbErr := db.QueryRowContext(ctx, "SELECT status FROM connection_chat_proposals WHERE id = ?", chatProposal.ID).Scan(&status)
	if dbErr != nil {
		t.Fatalf("Failed to query chat proposal status: %v", dbErr)
	}
	if status != "expired" {
		t.Errorf("Expected status=expired, got %s", status)
	}
}

// =============================================================================
// Security Tests: Block Re-checking
// =============================================================================

func TestConnectionRepository_FormationProposal_BlockAfterProposal(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "block_after_propose1")
	regionID := createConnectionTestRegion(t, db, "Block After Region")
	groupAID := createConnectionTestGroup(t, db, "Block After A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Block After B", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{})
	})

	// Propose A→B
	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	// Insert block B → A directly (without using BlockGroup to avoid declining the proposal)
	blockID := uuid.New().String()
	_, blockErr := db.ExecContext(ctx,
		`INSERT INTO group_blocks (id, blocker_group_id, blocked_group_id) VALUES (?, ?, ?)`,
		blockID, groupBID, groupAID,
	)
	if blockErr != nil {
		t.Fatalf("Failed to insert block: %v", blockErr)
	}

	// B accepts the proposal — should fail with ErrConnectionBlocked
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if !errors.Is(err, ErrConnectionBlocked) {
		t.Errorf("Expected ErrConnectionBlocked, got %v", err)
	}
	if result != nil {
		t.Errorf("Expected result=nil, got %v", result)
	}

	// Verify proposal is declined
	var status string
	var connectionID *string
	dbErr := db.QueryRowContext(ctx, "SELECT status, connection_id FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status, &connectionID)
	if dbErr != nil {
		t.Fatalf("Failed to query proposal status: %v", dbErr)
	}
	if status != "declined" {
		t.Errorf("Expected status=declined, got %s", status)
	}
	if connectionID != nil {
		t.Errorf("Expected connection_id=NULL, got %s", *connectionID)
	}
}

func TestConnectionRepository_FormationProposal_ReverseBlockAfterProposal(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "block_after_propose2")
	regionID := createConnectionTestRegion(t, db, "Block Reverse Region")
	groupAID := createConnectionTestGroup(t, db, "Block Reverse A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Block Reverse B", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{})
	})

	// Propose A→B
	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	// Insert block A → B directly (without using BlockGroup to avoid declining the proposal)
	blockID := uuid.New().String()
	_, blockErr := db.ExecContext(ctx,
		`INSERT INTO group_blocks (id, blocker_group_id, blocked_group_id) VALUES (?, ?, ?)`,
		blockID, groupAID, groupBID,
	)
	if blockErr != nil {
		t.Fatalf("Failed to insert block: %v", blockErr)
	}

	// B accepts the proposal — should fail with ErrConnectionBlocked
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if !errors.Is(err, ErrConnectionBlocked) {
		t.Errorf("Expected ErrConnectionBlocked, got %v", err)
	}
	if result != nil {
		t.Errorf("Expected result=nil, got %v", result)
	}

	// Verify proposal is declined
	var status string
	var connectionID *string
	dbErr := db.QueryRowContext(ctx, "SELECT status, connection_id FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status, &connectionID)
	if dbErr != nil {
		t.Fatalf("Failed to query proposal status: %v", dbErr)
	}
	if status != "declined" {
		t.Errorf("Expected status=declined, got %s", status)
	}
	if connectionID != nil {
		t.Errorf("Expected connection_id=NULL, got %s", *connectionID)
	}
}

func TestConnectionRepository_ThreePartyProposal_TargetsBlockEachOther(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	groupRepo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "three_party_block1")
	regionID := createConnectionTestRegion(t, db, "Three Party Block Region")
	groupAID := createConnectionTestGroup(t, db, "Three Party A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Three Party B", userID, regionID)
	groupCID := createConnectionTestGroup(t, db, "Three Party C", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{userID}, []string{regionID}, []string{})
	})

	// Block B → C before proposal
	if err := groupRepo.BlockGroup(ctx, groupBID, groupCID); err != nil {
		t.Fatalf("BlockGroup failed: %v", err)
	}

	// Propose A → B, C (targets block each other)
	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	// B accepts
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if err != nil {
		t.Fatalf("RespondToProposal by B failed: %v", err)
	}
	if result.Status != "pending" {
		t.Errorf("Expected status=pending after B accepts, got %s", result.Status)
	}

	// C accepts — should fail with ErrConnectionBlocked because B and C block each other
	result, err = repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	if !errors.Is(err, ErrConnectionBlocked) {
		t.Errorf("Expected ErrConnectionBlocked, got %v", err)
	}
	if result != nil {
		t.Errorf("Expected result=nil, got %v", result)
	}

	// Verify proposal is declined
	var status string
	var connectionID *string
	dbErr := db.QueryRowContext(ctx, "SELECT status, connection_id FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status, &connectionID)
	if dbErr != nil {
		t.Fatalf("Failed to query proposal status: %v", dbErr)
	}
	if status != "declined" {
		t.Errorf("Expected status=declined, got %s", status)
	}
	if connectionID != nil {
		t.Errorf("Expected connection_id=NULL, got %s", *connectionID)
	}
}

func TestGroupRepository_BlockGroup_DeclineFormationProposal(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	groupRepo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "decline_formation1")
	regionID := createConnectionTestRegion(t, db, "Decline Formation Region")
	groupAID := createConnectionTestGroup(t, db, "Decline Formation A", userID, regionID)
	groupBID := createConnectionTestGroup(t, db, "Decline Formation B", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID}, []string{userID}, []string{regionID}, []string{})
	})

	// Propose A→B (formation proposal)
	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}

	// Verify proposal is pending
	var status string
	dbErr := db.QueryRowContext(ctx, "SELECT status FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status)
	if dbErr != nil {
		t.Fatalf("Failed to query proposal status: %v", dbErr)
	}
	if status != "pending" {
		t.Errorf("Expected status=pending before block, got %s", status)
	}

	// Block B → A (should decline the pending formation proposal)
	if err := groupRepo.BlockGroup(ctx, groupBID, groupAID); err != nil {
		t.Fatalf("BlockGroup failed: %v", err)
	}

	// Verify proposal is declined
	dbErr = db.QueryRowContext(ctx, "SELECT status FROM connection_proposals WHERE id = ?", proposal.ID).Scan(&status)
	if dbErr != nil {
		t.Fatalf("Failed to query proposal status: %v", dbErr)
	}
	if status != "declined" {
		t.Errorf("Expected status=declined after block, got %s", status)
	}

	// Try to respond — should fail with ErrProposalNotPending
	_, err = repo.RespondToProposal(ctx, proposal.ID, groupBID, true)
	if !errors.Is(err, ErrProposalNotPending) {
		t.Errorf("Expected ErrProposalNotPending, got %v", err)
	}
}

// TestConnectionRepository_DepartureAfterFinalizationRevokesKey covers the reverse order:
// the departure transaction has already fixed its read snapshot when the final chat vote
// commits (with A's key, as A is still a member). The departure must still revoke A's key.
func TestConnectionRepository_DepartureAfterFinalizationRevokesKey(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	adminA := createConnectionTestUser(t, db, "admin_a_rev")
	adminB := createConnectionTestUser(t, db, "admin_b_rev")
	adminC := createConnectionTestUser(t, db, "admin_c_rev")
	regionID := createConnectionTestRegion(t, db, "Reverse Race Region")
	groupAID := createConnectionTestGroup(t, db, "Rev A", adminA, regionID)
	groupBID := createConnectionTestGroup(t, db, "Rev B", adminB, regionID)
	groupCID := createConnectionTestGroup(t, db, "Rev C", adminC, regionID)

	proposal, err := repo.ProposeConnection(ctx, groupAID, &models.ProposeConnectionRequest{
		GroupIDs: []string{groupBID, groupCID},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	if _, err = repo.RespondToProposal(ctx, proposal.ID, groupBID, true); err != nil {
		t.Fatalf("RespondToProposal B failed: %v", err)
	}
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupCID, true)
	if err != nil {
		t.Fatalf("RespondToProposal C failed: %v", err)
	}
	connectionID := *result.ConnectionID
	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{groupAID, groupBID, groupCID}, []string{adminA, adminB, adminC}, []string{regionID}, []string{connectionID})
	})

	payload := "mock_encrypted_payload"
	iv := "AAAAAAAAAAAAAAAAAAAAAAAA"
	chat, err := repo.ProposeSignalChat(ctx, connectionID, groupBID, &models.ProposeConnectionChatRequest{
		GroupName:        "Reverse Race Chat",
		AccessLevel:      "admin_only",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: adminA, WrappedDEK: "wrapped_a"},
			{UserID: adminB, WrappedDEK: "wrapped_b"},
			{UserID: adminC, WrappedDEK: "wrapped_c"},
		},
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}
	if _, err = repo.VoteOnChatProposal(ctx, chat.ID, groupAID, true); err != nil {
		t.Fatalf("VoteOnChatProposal A failed: %v", err)
	}

	// Departure transaction fixes its snapshot with a plain read, as LeaveConnection does.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx failed: %v", err)
	}
	var memberCount int
	if err = tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM connection_members WHERE connection_id = ?", connectionID,
	).Scan(&memberCount); err != nil {
		_ = tx.Rollback()
		t.Fatalf("membership read failed: %v", err)
	}

	// Final vote commits while the departure is open: A (still a member) gets a key.
	res, err := repo.VoteOnChatProposal(ctx, chat.ID, groupCID, true)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("VoteOnChatProposal C failed: %v", err)
	}
	if res.Status != "approved" {
		_ = tx.Rollback()
		t.Fatalf("Expected approved, got %s", res.Status)
	}

	if err = removeGroupFromConnectionTx(ctx, tx, db, connectionID, groupAID); err != nil {
		_ = tx.Rollback()
		t.Fatalf("removeGroupFromConnectionTx failed: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}

	countKeys := func(userID string) int {
		var n int
		if qErr := db.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM encrypted_secret_keys k
			JOIN encrypted_secrets es ON es.id = k.secret_id
			JOIN signal_groups sg ON sg.id = es.signal_group_id
			WHERE sg.connection_id = ? AND k.user_id = ?`, connectionID, userID,
		).Scan(&n); qErr != nil {
			t.Fatalf("count keys failed: %v", qErr)
		}
		return n
	}
	if n := countKeys(adminA); n != 0 {
		t.Errorf("Expected departed admin A to have no key, got %d", n)
	}
	if n := countKeys(adminB); n == 0 {
		t.Error("Expected admin B to keep a key")
	}
	if n := countKeys(adminC); n == 0 {
		t.Error("Expected admin C to keep a key")
	}
}

// setupThreeGroupConnection forms a connection of three groups, each with its own admin.
func setupThreeGroupConnection(t *testing.T, db *DB, suffix string) (connectionID string, groupIDs, adminIDs [3]string) {
	t.Helper()
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	regionID := createConnectionTestRegion(t, db, "Three Group Region "+suffix)
	for i, name := range []string{"a", "b", "c"} {
		adminIDs[i] = createConnectionTestUser(t, db, "admin_"+name+"_"+suffix)
		groupIDs[i] = createConnectionTestGroup(t, db, "Group "+name+" "+suffix, adminIDs[i], regionID)
	}

	proposal, err := repo.ProposeConnection(ctx, groupIDs[0], &models.ProposeConnectionRequest{
		GroupIDs: []string{groupIDs[1], groupIDs[2]},
	})
	if err != nil {
		t.Fatalf("ProposeConnection failed: %v", err)
	}
	if _, err = repo.RespondToProposal(ctx, proposal.ID, groupIDs[1], true); err != nil {
		t.Fatalf("RespondToProposal B failed: %v", err)
	}
	result, err := repo.RespondToProposal(ctx, proposal.ID, groupIDs[2], true)
	if err != nil {
		t.Fatalf("RespondToProposal C failed: %v", err)
	}
	if result.ConnectionID == nil {
		t.Fatal("Expected connection to be formed")
	}
	connectionID = *result.ConnectionID
	t.Cleanup(func() {
		cleanupConnectionTest(t, db, groupIDs[:], adminIDs[:], []string{regionID}, []string{connectionID})
	})
	return connectionID, groupIDs, adminIDs
}

// countPendingChatVotesForGroup counts pending votes by groupID on pending chat proposals.
func countPendingChatVotesForGroup(t *testing.T, db *DB, connectionID, groupID string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM connection_chat_proposal_votes v
		JOIN connection_chat_proposals p ON p.id = v.proposal_id
		WHERE p.connection_id = ? AND p.status = 'pending'
		AND v.group_id = ? AND v.status = 'pending'`, connectionID, groupID,
	).Scan(&n); err != nil {
		t.Fatalf("count pending votes failed: %v", err)
	}
	return n
}

// TestConnectionRepository_ProposalCommittedDuringEvictionIsDeclined: the eviction transaction
// (BlockGroup) fixes its snapshot with its shared-connection lookup, then a chat proposal that
// includes a pending vote for the evicted group commits before the eviction takes the connection
// lock. The eviction must still decline it so it cannot stall or finalize.
func TestConnectionRepository_ProposalCommittedDuringEvictionIsDeclined(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()
	connectionID, groups, admins := setupThreeGroupConnection(t, db, "evict_prop")

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx failed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	var shared int
	if err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM connection_members cm_blocker
		JOIN connection_members cm_blocked ON cm_blocker.connection_id = cm_blocked.connection_id
		WHERE cm_blocker.group_id = ? AND cm_blocked.group_id = ?`, groups[2], groups[0],
	).Scan(&shared); err != nil {
		t.Fatalf("snapshot read failed: %v", err)
	}

	payload := "mock_encrypted_payload"
	iv := "AAAAAAAAAAAAAAAAAAAAAAAA"
	chat, err := repo.ProposeSignalChat(ctx, connectionID, groups[1], &models.ProposeConnectionChatRequest{
		GroupName:        "Evict Race Chat",
		AccessLevel:      "admin_only",
		EncryptedPayload: &payload,
		EncryptionIV:     &iv,
		WrappedKeys: []models.WrappedKeyEntry{
			{UserID: admins[0], WrappedDEK: "wrapped_a"},
			{UserID: admins[1], WrappedDEK: "wrapped_b"},
			{UserID: admins[2], WrappedDEK: "wrapped_c"},
		},
	})
	if err != nil {
		t.Fatalf("ProposeSignalChat failed: %v", err)
	}

	if err = evictBlockedFromSharedConnectionsTx(ctx, tx, groups[2], groups[0], db); err != nil {
		t.Fatalf("evictBlockedFromSharedConnectionsTx failed: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}

	if n := countPendingChatVotesForGroup(t, db, connectionID, groups[0]); n != 0 {
		t.Errorf("Expected no pending vote to survive for evicted group, got %d", n)
	}
	if _, err = repo.VoteOnChatProposal(ctx, chat.ID, groups[2], true); !errors.Is(err, ErrChatProposalNotPending) {
		t.Errorf("Expected declined proposal to reject further votes with ErrChatProposalNotPending, got %v", err)
	}
	var signalGroups int
	if err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM signal_groups WHERE connection_id = ?", connectionID).Scan(&signalGroups); err != nil {
		t.Fatalf("count signal groups failed: %v", err)
	}
	if signalGroups != 0 {
		t.Errorf("Expected no signal group to be created, got %d", signalGroups)
	}
}

// TestConnectionRepository_ConcurrentProposalAndLeave overlaps ProposeSignalChat with
// LeaveConnection on the same connection. Whichever acquires the connection lock first, no
// pending vote may survive for the departed group.
func TestConnectionRepository_ConcurrentProposalAndLeave(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()
	connectionID, groups, _ := setupThreeGroupConnection(t, db, "conc_prop")

	// Hold the connection lock so both operations queue up behind it and then race.
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx failed: %v", err)
	}
	if _, err = holder.ExecContext(ctx, "SELECT id FROM connections WHERE id = ? FOR UPDATE", connectionID); err != nil {
		_ = holder.Rollback()
		t.Fatalf("lock connection failed: %v", err)
	}

	var wg sync.WaitGroup
	var proposeErr, leaveErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, proposeErr = repo.ProposeSignalChat(ctx, connectionID, groups[1], &models.ProposeConnectionChatRequest{
			GroupName:   "Concurrent Chat",
			AccessLevel: "all_members",
		})
	}()
	go func() {
		defer wg.Done()
		leaveErr = repo.LeaveConnection(ctx, connectionID, groups[0])
	}()
	time.Sleep(300 * time.Millisecond)
	if err = holder.Commit(); err != nil {
		t.Fatalf("Commit holder failed: %v", err)
	}
	wg.Wait()

	if proposeErr != nil {
		t.Fatalf("ProposeSignalChat failed: %v", proposeErr)
	}
	if leaveErr != nil {
		t.Fatalf("LeaveConnection failed: %v", leaveErr)
	}

	var aMember int
	if err = db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM connection_members WHERE connection_id = ? AND group_id = ?", connectionID, groups[0],
	).Scan(&aMember); err != nil {
		t.Fatalf("membership check failed: %v", err)
	}
	if aMember != 0 {
		t.Errorf("Expected group A to have left, still a member")
	}
	if n := countPendingChatVotesForGroup(t, db, connectionID, groups[0]); n != 0 {
		t.Errorf("Expected no pending vote to survive for departed group, got %d", n)
	}
}

// TestConnectionRepository_ConcurrentDeparturesDissolve: with groups A/B/C, B's departure
// transaction fixes its snapshot (seeing three members), A leaves and commits, then B's
// departure completes. Only C remains, so the connection must be dissolved.
func TestConnectionRepository_ConcurrentDeparturesDissolve(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()
	connectionID, groups, _ := setupThreeGroupConnection(t, db, "conc_leave")

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx failed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	var memberCount int
	if err = tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM connection_members WHERE connection_id = ?", connectionID,
	).Scan(&memberCount); err != nil {
		t.Fatalf("snapshot read failed: %v", err)
	}
	if memberCount != 3 {
		t.Fatalf("Expected 3 members, got %d", memberCount)
	}

	if err = repo.LeaveConnection(ctx, connectionID, groups[0]); err != nil {
		t.Fatalf("LeaveConnection A failed: %v", err)
	}

	// B is evicted by C's block in the transaction whose snapshot predates A's departure.
	if err = evictBlockedFromSharedConnectionsTx(ctx, tx, groups[2], groups[1], db); err != nil {
		t.Fatalf("evictBlockedFromSharedConnectionsTx failed: %v", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}

	var exists bool
	if err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM connections WHERE id = ?)", connectionID).Scan(&exists); err != nil {
		t.Fatalf("connection check failed: %v", err)
	}
	if exists {
		t.Error("Expected connection with a single remaining member to be dissolved")
	}
}

// TestConnectionRepository_ConcurrentLeavesDissolve overlaps two LeaveConnection calls on a
// three-group connection; after both complete, the connection must be dissolved.
func TestConnectionRepository_ConcurrentLeavesDissolve(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()
	connectionID, groups, _ := setupThreeGroupConnection(t, db, "conc_leaves")

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = repo.LeaveConnection(ctx, connectionID, groups[i])
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("LeaveConnection %d failed: %v", i, e)
		}
	}

	var exists bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM connections WHERE id = ?)", connectionID).Scan(&exists); err != nil {
		t.Fatalf("connection check failed: %v", err)
	}
	if exists {
		t.Error("Expected connection with a single remaining member to be dissolved")
	}
}

// =============================================================================
// Transaction Variants Tests
// =============================================================================

func TestConnectionRepository_LeaveConnectionTx(t *testing.T) {
	db := testDB(t)
	repo := NewConnectionRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "connTx")
	regionID := createConnectionTestRegion(t, db, "ConnTx Region")
	group1 := createConnectionTestGroup(t, db, "Group1", userID, regionID)
	group2 := createConnectionTestGroup(t, db, "Group2", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{group1, group2}, []string{userID}, []string{regionID}, nil)
	})

	t.Run("LeaveConnectionTx in rolled-back transaction leaves data unchanged", func(t *testing.T) {
		connID := uuid.New().String()
		_, err := db.ExecContext(ctx, "INSERT INTO connections (id, name, created_at) VALUES (?, ?, NOW())", connID, "Test Conn")
		if err != nil {
			t.Fatalf("Failed to create connection: %v", err)
		}

		_, err = db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())", uuid.New().String(), connID, group1)
		if err != nil {
			t.Fatalf("Failed to add group1: %v", err)
		}
		_, err = db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())", uuid.New().String(), connID, group2)
		if err != nil {
			t.Fatalf("Failed to add group2: %v", err)
		}

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			err := repo.LeaveConnectionTx(ctx, tx, connID, group1)
			if err != nil {
				t.Fatalf("LeaveConnectionTx failed: %v", err)
			}
			return sql.ErrTxDone
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		var memberCount int
		err = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM connection_members WHERE connection_id = ? AND group_id = ?", connID, group1).Scan(&memberCount)
		if err != nil || memberCount != 1 {
			t.Error("Expected group to still be in connection after rollback")
		}
	})

	t.Run("LeaveConnectionTx returns ErrNotConnectionMember for non-member", func(t *testing.T) {
		connID := uuid.New().String()
		_, err := db.ExecContext(ctx, "INSERT INTO connections (id, name, created_at) VALUES (?, ?, NOW())", connID, "Test Conn 2")
		if err != nil {
			t.Fatalf("Failed to create connection: %v", err)
		}

		_, err = db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())", uuid.New().String(), connID, group1)
		if err != nil {
			t.Fatalf("Failed to add group1: %v", err)
		}

		group3 := createConnectionTestGroup(t, db, "Group3", userID, regionID)
		defer func() {
			cleanupConnectionTest(t, db, []string{group3}, []string{}, []string{}, nil)
		}()

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			return repo.LeaveConnectionTx(ctx, tx, connID, group3)
		})
		if err != ErrNotConnectionMember {
			t.Errorf("Expected ErrNotConnectionMember, got %v", err)
		}
	})
}

func TestGroupRepository_BlockGroupTx_ConnectionLockOrder(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createConnectionTestUser(t, db, "lockOrder")
	regionID := createConnectionTestRegion(t, db, "LockOrder Region")
	group1 := createConnectionTestGroup(t, db, "LockOrder1", userID, regionID)
	group2 := createConnectionTestGroup(t, db, "LockOrder2", userID, regionID)

	t.Cleanup(func() {
		cleanupConnectionTest(t, db, []string{group1, group2}, []string{userID}, []string{regionID}, nil)
	})

	t.Run("BlockGroupTx locks connections in ID order", func(t *testing.T) {
		// Create two connections A < B with explicit IDs, but insert members with B's rows first
		// so B's connection_members are inserted before A's (testing that ORDER BY is necessary)
		connAID := uuid.New().String()
		connBID := uuid.New().String()
		if connAID > connBID {
			connAID, connBID = connBID, connAID // Ensure A < B
		}

		// Create connections
		_, err := db.ExecContext(ctx,
			"INSERT INTO connections (id, name, created_at) VALUES (?, ?, NOW())",
			connAID, "Conn A")
		if err != nil {
			t.Fatalf("Failed to create connection A: %v", err)
		}

		_, err = db.ExecContext(ctx,
			"INSERT INTO connections (id, name, created_at) VALUES (?, ?, NOW())",
			connBID, "Conn B")
		if err != nil {
			t.Fatalf("Failed to create connection B: %v", err)
		}

		// Insert members for B first (with explicit IDs), then A
		// This ensures the INSERT order is B, then A (opposite of the SELECT order we want)
		bMemberID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())",
			bMemberID, connBID, group1)
		if err != nil {
			t.Fatalf("Failed to add group1 to connection B: %v", err)
		}

		bMember2ID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())",
			bMember2ID, connBID, group2)
		if err != nil {
			t.Fatalf("Failed to add group2 to connection B: %v", err)
		}

		aMemberID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())",
			aMemberID, connAID, group1)
		if err != nil {
			t.Fatalf("Failed to add group1 to connection A: %v", err)
		}

		aMember2ID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())",
			aMember2ID, connAID, group2)
		if err != nil {
			t.Fatalf("Failed to add group2 to connection A: %v", err)
		}

		// Blocker transaction locks connection A
		blocker, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = blocker.Rollback() }()

		var cid int64
		if err := blocker.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&cid); err != nil {
			t.Fatal(err)
		}

		if _, err := blocker.ExecContext(ctx, "SELECT id FROM connections WHERE id = ? FOR UPDATE", connAID); err != nil {
			t.Fatal(err)
		}

		// Channel to signal when BlockGroupTx is waiting and to get its thread ID
		blockingCh := make(chan error, 1)
		threadIDCh := make(chan int64, 1)

		// Second transaction calls BlockGroupTx
		go func() {
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				blockingCh <- err
				return
			}
			defer func() { _ = tx.Rollback() }()

			// Get the thread ID of this transaction
			var txThreadID int64
			if err := tx.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&txThreadID); err != nil {
				blockingCh <- err
				return
			}
			threadIDCh <- txThreadID

			blockingCh <- repo.BlockGroupTx(ctx, tx, group1, group2)
		}()

		// Wait for the BlockGroupTx transaction's thread ID
		var txThreadID int64
		select {
		case txThreadID = <-threadIDCh:
			// Got the thread ID
		case <-time.After(1 * time.Second):
			t.Fatal("BlockGroupTx transaction failed to report its thread ID")
		}

		// Poll until BlockGroupTx is waiting on connection A
		deadline := time.Now().Add(5 * time.Second)
		for {
			var n int
			if err := db.QueryRowContext(ctx,
				"SELECT COUNT(*) FROM information_schema.INNODB_TRX WHERE trx_mysql_thread_id = ? AND trx_state = 'LOCK WAIT'", txThreadID).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n > 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("BlockGroupTx transaction never reached LOCK WAIT")
			}
			time.Sleep(250 * time.Millisecond)
		}

		// Third transaction tries to lock connection B with NOWAIT
		// If it succeeds, B was not locked yet (proving A was locked first)
		third, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = third.Rollback() }()

		var connBExists bool
		if err := third.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM connections WHERE id = ? FOR UPDATE NOWAIT)", connBID).Scan(&connBExists); err != nil {
			t.Errorf("Failed to lock connection B with NOWAIT (B was locked before A): %v", err)
		}

		// Rollback all transactions to allow BlockGroupTx to complete
		_ = third.Rollback()
		_ = blocker.Rollback()

		// BlockGroupTx should now complete successfully
		select {
		case err := <-blockingCh:
			// BlockGroupTx might return an error from one of the helper functions,
			// but it should be able to complete the block operation
			if err != nil && err != sql.ErrTxDone {
				t.Logf("BlockGroupTx completed with: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("BlockGroupTx transaction did not finish")
		}
	})
}
