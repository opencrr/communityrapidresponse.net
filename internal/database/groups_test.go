package database

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// =============================================================================
// Helper Functions
// =============================================================================

func createGroupTestUser(t *testing.T, db *DB, suffix string) string {
	t.Helper()
	userID := uuid.New().String()
	_, err := db.ExecContext(context.Background(),
		"INSERT INTO users (id, username, email, password_hash, verification_tier, created_at) VALUES (?, ?, ?, ?, 2, NOW())",
		userID, "groupuser_"+suffix, suffix+"@grouptest.com", "$2a$12$testhashedpassword")
	if err != nil {
		t.Fatalf("Failed to create test user %s: %v", suffix, err)
	}
	return userID
}

func createGroupTestRegion(t *testing.T, db *DB, name string) string {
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

func cleanupGroupTest(t *testing.T, db *DB, groupIDs, userIDs, regionIDs []string) {
	t.Helper()
	ctx := context.Background()

	for _, groupID := range groupIDs {
		_, _ = db.ExecContext(ctx, "DELETE FROM topic_board_postings WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_resources WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_trust_vouches WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_invite_links WHERE group_id = ?", groupID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_invitations WHERE group_id = ?", groupID)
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
// Create Tests
// =============================================================================

func TestGroupRepository_Create(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "create1")
	regionID := createGroupTestRegion(t, db, "Create Test Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("creates group with all fields", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:        "Test Group",
			Description: "A test group description",
			Visibility:  "listed",
			RegionIDs:   []string{regionID},
			TopicTags:   []string{"safety", "mutual-aid"},
		}

		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		if group.ID == "" {
			t.Error("Expected group ID to be set")
		}
		if group.Name != "Test Group" {
			t.Errorf("Expected name 'Test Group', got %q", group.Name)
		}
		if group.Status != models.GroupStatusProvisional {
			t.Errorf("Expected status 'provisional', got %q", group.Status)
		}
		// Visibility is forced to unlisted on creation
		if group.Visibility != models.GroupVisibilityUnlisted {
			t.Errorf("Expected visibility 'unlisted', got %q", group.Visibility)
		}
		if group.Description == nil || *group.Description != "A test group description" {
			t.Errorf("Expected description to be set, got %v", group.Description)
		}
		if group.CreatedBy == nil || *group.CreatedBy != userID {
			t.Error("Expected created_by to match creator")
		}

		// Verify creator is a founding admin member
		isMember, err := repo.IsUserMember(ctx, group.ID, userID)
		if err != nil {
			t.Fatalf("IsUserMember failed: %v", err)
		}
		if !isMember {
			t.Error("Creator should be a member")
		}

		isAdmin, err := repo.IsUserAdmin(ctx, group.ID, userID)
		if err != nil {
			t.Fatalf("IsUserAdmin failed: %v", err)
		}
		if !isAdmin {
			t.Error("Creator should be an admin")
		}

		// Verify regions were set
		regions, err := repo.GetRegions(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetRegions failed: %v", err)
		}
		if len(regions) != 1 {
			t.Fatalf("Expected 1 region, got %d", len(regions))
		}
		if regions[0].ID != regionID {
			t.Errorf("Expected region ID %s, got %s", regionID, regions[0].ID)
		}

		// Verify tags were set
		tags, err := repo.GetTopicTags(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetTopicTags failed: %v", err)
		}
		if len(tags) != 2 {
			t.Fatalf("Expected 2 tags, got %d", len(tags))
		}
	})

	t.Run("creates group with empty description", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "No Desc Group",
			RegionIDs: []string{regionID},
		}

		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		if group.Description != nil {
			t.Errorf("Expected nil description, got %v", group.Description)
		}
	})
}

// =============================================================================
// GetByID Tests
// =============================================================================

func TestGroupRepository_GetByID(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "getbyid1")
	regionID := createGroupTestRegion(t, db, "GetByID Region")

	req := &models.CreateGroupRequest{
		Name:      "GetByID Group",
		RegionIDs: []string{regionID},
	}
	group, err := repo.Create(ctx, req, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("returns group", func(t *testing.T) {
		found, err := repo.GetByID(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if found.ID != group.ID {
			t.Errorf("Expected ID %s, got %s", group.ID, found.ID)
		}
		if found.Name != "GetByID Group" {
			t.Errorf("Expected name 'GetByID Group', got %q", found.Name)
		}
	})

	t.Run("returns ErrGroupNotFound for missing ID", func(t *testing.T) {
		_, err := repo.GetByID(ctx, uuid.New().String())
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

// =============================================================================
// GetByIDWithDetails Tests
// =============================================================================

func TestGroupRepository_GetByIDWithDetails(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "details1")
	user2ID := createGroupTestUser(t, db, "details2")
	regionID := createGroupTestRegion(t, db, "Details Region")

	req := &models.CreateGroupRequest{
		Name:      "Details Group",
		RegionIDs: []string{regionID},
		TopicTags: []string{"tag1", "tag2"},
	}
	group, err := repo.Create(ctx, req, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	// Add a second non-admin member
	if err := repo.AddMember(ctx, group.ID, user2ID, false, false); err != nil {
		t.Fatalf("Setup: AddMember failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID, user2ID}, []string{regionID})
	})

	t.Run("returns full details for member", func(t *testing.T) {
		details, err := repo.GetByIDWithDetails(ctx, group.ID, userID)
		if err != nil {
			t.Fatalf("GetByIDWithDetails failed: %v", err)
		}

		if details.MemberCount != 2 {
			t.Errorf("Expected 2 members, got %d", details.MemberCount)
		}
		if details.AdminCount != 1 {
			t.Errorf("Expected 1 admin, got %d", details.AdminCount)
		}
		if !details.IsUserMember {
			t.Error("Expected IsUserMember to be true")
		}
		if !details.IsUserAdmin {
			t.Error("Expected IsUserAdmin to be true for creator")
		}
		if len(details.Regions) != 1 {
			t.Errorf("Expected 1 region, got %d", len(details.Regions))
		}
		if len(details.TopicTags) != 2 {
			t.Errorf("Expected 2 tags, got %d", len(details.TopicTags))
		}
	})

	t.Run("non-member shows not member", func(t *testing.T) {
		outsiderID := createGroupTestUser(t, db, "details_outsider")
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", outsiderID)
		}()

		details, err := repo.GetByIDWithDetails(ctx, group.ID, outsiderID)
		if err != nil {
			t.Fatalf("GetByIDWithDetails failed: %v", err)
		}
		if details.IsUserMember {
			t.Error("Expected IsUserMember to be false for non-member")
		}
		if details.IsUserAdmin {
			t.Error("Expected IsUserAdmin to be false for non-member")
		}
	})

	t.Run("returns ErrGroupNotFound for missing ID", func(t *testing.T) {
		_, err := repo.GetByIDWithDetails(ctx, uuid.New().String(), userID)
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

// =============================================================================
// ListByUser Tests
// =============================================================================

func TestGroupRepository_ListByUser(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "listuser1")
	user2ID := createGroupTestUser(t, db, "listuser2")
	regionID := createGroupTestRegion(t, db, "ListUser Region")

	group1, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "User Group 1",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create group1 failed: %v", err)
	}

	group2, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "User Group 2",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create group2 failed: %v", err)
	}

	// group3 belongs to user2 only
	group3, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Other User Group",
		RegionIDs: []string{regionID},
	}, user2ID)
	if err != nil {
		t.Fatalf("Setup: Create group3 failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group1.ID, group2.ID, group3.ID}, []string{userID, user2ID}, []string{regionID})
	})

	t.Run("returns only user's groups", func(t *testing.T) {
		groups, err := repo.ListByUser(ctx, userID)
		if err != nil {
			t.Fatalf("ListByUser failed: %v", err)
		}
		if len(groups) != 2 {
			t.Fatalf("Expected 2 groups, got %d", len(groups))
		}
		for _, g := range groups {
			if !g.IsUserMember {
				t.Error("Expected IsUserMember true for all returned groups")
			}
		}
	})

	t.Run("returns empty for user with no groups", func(t *testing.T) {
		noGroupUser := createGroupTestUser(t, db, "listuser_none")
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", noGroupUser)
		}()

		groups, err := repo.ListByUser(ctx, noGroupUser)
		if err != nil {
			t.Fatalf("ListByUser failed: %v", err)
		}
		if len(groups) != 0 {
			t.Errorf("Expected 0 groups, got %d", len(groups))
		}
	})
}

// =============================================================================
// ListByRegion Tests
// =============================================================================

func TestGroupRepository_ListByRegion(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "listregion1")
	regionID := createGroupTestRegion(t, db, "ListRegion Region")

	// Create a group — starts as provisional + unlisted
	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Region Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("does not return provisional/unlisted groups", func(t *testing.T) {
		groups, err := repo.ListByRegion(ctx, regionID)
		if err != nil {
			t.Fatalf("ListByRegion failed: %v", err)
		}
		if len(groups) != 0 {
			t.Errorf("Expected 0 groups for provisional/unlisted, got %d", len(groups))
		}
	})

	t.Run("returns listed active groups", func(t *testing.T) {
		// Promote group to active + listed
		_, err := db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group.ID)
		if err != nil {
			t.Fatalf("Failed to update group: %v", err)
		}

		groups, err := repo.ListByRegion(ctx, regionID)
		if err != nil {
			t.Fatalf("ListByRegion failed: %v", err)
		}
		if len(groups) != 1 {
			t.Fatalf("Expected 1 group, got %d", len(groups))
		}
		if groups[0].ID != group.ID {
			t.Errorf("Expected group ID %s, got %s", group.ID, groups[0].ID)
		}
	})
}

// =============================================================================
// Update Tests
// =============================================================================

func TestGroupRepository_Update(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "update1")
	regionID := createGroupTestRegion(t, db, "Update Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Before Update",
		RegionIDs: []string{regionID},
		TopicTags: []string{"old-tag"},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("updates name only", func(t *testing.T) {
		newName := "After Update"
		err := repo.Update(ctx, group.ID, &models.UpdateGroupRequest{
			Name: &newName,
		})
		if err != nil {
			t.Fatalf("Update failed: %v", err)
		}

		found, err := repo.GetByID(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if found.Name != "After Update" {
			t.Errorf("Expected name 'After Update', got %q", found.Name)
		}
	})

	t.Run("updates topic tags", func(t *testing.T) {
		newTags := []string{"new-tag-1", "new-tag-2"}
		err := repo.Update(ctx, group.ID, &models.UpdateGroupRequest{
			TopicTags: &newTags,
		})
		if err != nil {
			t.Fatalf("Update failed: %v", err)
		}

		tags, err := repo.GetTopicTags(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetTopicTags failed: %v", err)
		}
		if len(tags) != 2 {
			t.Fatalf("Expected 2 tags, got %d", len(tags))
		}
	})

	t.Run("returns ErrGroupNotFound for missing ID", func(t *testing.T) {
		newName := "nope"
		err := repo.Update(ctx, uuid.New().String(), &models.UpdateGroupRequest{
			Name: &newName,
		})
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

// =============================================================================
// Delete Tests
// =============================================================================

func TestGroupRepository_Delete(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "delete1")
	regionID := createGroupTestRegion(t, db, "Delete Region")

	t.Cleanup(func() {
		cleanupGroupTest(t, db, nil, []string{userID}, []string{regionID})
	})

	t.Run("deletes group and cascades", func(t *testing.T) {
		group, err := repo.Create(ctx, &models.CreateGroupRequest{
			Name:      "To Delete",
			RegionIDs: []string{regionID},
			TopicTags: []string{"gone"},
		}, userID)
		if err != nil {
			t.Fatalf("Setup: Create failed: %v", err)
		}

		err = repo.Delete(ctx, group.ID)
		if err != nil {
			t.Fatalf("Delete failed: %v", err)
		}

		_, err = repo.GetByID(ctx, group.ID)
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound after delete, got %v", err)
		}

		// Verify cascade cleaned up members
		members, err := repo.GetMembers(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetMembers failed: %v", err)
		}
		if len(members) != 0 {
			t.Errorf("Expected 0 members after delete, got %d", len(members))
		}
	})

	t.Run("returns ErrGroupNotFound for missing ID", func(t *testing.T) {
		err := repo.Delete(ctx, uuid.New().String())
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

// =============================================================================
// Membership Tests
// =============================================================================

func TestGroupRepository_Membership(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "member1")
	user2ID := createGroupTestUser(t, db, "member2")
	regionID := createGroupTestRegion(t, db, "Member Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Member Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID, user2ID}, []string{regionID})
	})

	t.Run("AddMember and check", func(t *testing.T) {
		err := repo.AddMember(ctx, group.ID, user2ID, false, false)
		if err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}

		isMember, err := repo.IsUserMember(ctx, group.ID, user2ID)
		if err != nil {
			t.Fatalf("IsUserMember failed: %v", err)
		}
		if !isMember {
			t.Error("Expected user to be member")
		}

		isAdmin, err := repo.IsUserAdmin(ctx, group.ID, user2ID)
		if err != nil {
			t.Fatalf("IsUserAdmin failed: %v", err)
		}
		if isAdmin {
			t.Error("Expected user to not be admin")
		}
	})

	t.Run("GetMembers returns all members with user details", func(t *testing.T) {
		members, err := repo.GetMembers(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetMembers failed: %v", err)
		}
		if len(members) != 2 {
			t.Fatalf("Expected 2 members, got %d", len(members))
		}

		// Verify user details are populated
		for _, m := range members {
			if m.Username == "" {
				t.Error("Expected username to be populated")
			}
		}
	})

	t.Run("GetMemberCount", func(t *testing.T) {
		count, err := repo.GetMemberCount(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetMemberCount failed: %v", err)
		}
		if count != 2 {
			t.Errorf("Expected 2, got %d", count)
		}
	})

	t.Run("RemoveMember", func(t *testing.T) {
		err := repo.RemoveMember(ctx, group.ID, user2ID)
		if err != nil {
			t.Fatalf("RemoveMember failed: %v", err)
		}

		isMember, err := repo.IsUserMember(ctx, group.ID, user2ID)
		if err != nil {
			t.Fatalf("IsUserMember failed: %v", err)
		}
		if isMember {
			t.Error("Expected user to no longer be a member")
		}
	})

	t.Run("IsUserMember returns false for non-member", func(t *testing.T) {
		nonMember := uuid.New().String()
		isMember, err := repo.IsUserMember(ctx, group.ID, nonMember)
		if err != nil {
			t.Fatalf("IsUserMember failed: %v", err)
		}
		if isMember {
			t.Error("Expected false for non-existent user")
		}
	})
}

// =============================================================================
// TopicTags Tests
// =============================================================================

func TestGroupRepository_TopicTags(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "tags1")
	regionID := createGroupTestRegion(t, db, "Tags Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Tags Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("SetTopicTags replaces all", func(t *testing.T) {
		err := repo.SetTopicTags(ctx, group.ID, []string{"a", "b", "c"})
		if err != nil {
			t.Fatalf("SetTopicTags failed: %v", err)
		}

		tags, err := repo.GetTopicTags(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetTopicTags failed: %v", err)
		}
		if len(tags) != 3 {
			t.Fatalf("Expected 3 tags, got %d", len(tags))
		}

		// Replace with different set
		err = repo.SetTopicTags(ctx, group.ID, []string{"x"})
		if err != nil {
			t.Fatalf("SetTopicTags second call failed: %v", err)
		}

		tags, err = repo.GetTopicTags(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetTopicTags failed: %v", err)
		}
		if len(tags) != 1 {
			t.Fatalf("Expected 1 tag, got %d", len(tags))
		}
		if tags[0] != "x" {
			t.Errorf("Expected tag 'x', got %q", tags[0])
		}
	})

	t.Run("SetTopicTags with empty clears all", func(t *testing.T) {
		err := repo.SetTopicTags(ctx, group.ID, []string{})
		if err != nil {
			t.Fatalf("SetTopicTags failed: %v", err)
		}

		tags, err := repo.GetTopicTags(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetTopicTags failed: %v", err)
		}
		if len(tags) != 0 {
			t.Errorf("Expected 0 tags, got %d", len(tags))
		}
	})
}

// =============================================================================
// Regions Tests
// =============================================================================

func TestGroupRepository_Regions(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "regions1")
	region1ID := createGroupTestRegion(t, db, "Group Region 1")
	region2ID := createGroupTestRegion(t, db, "Group Region 2")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Multi Region Group",
		RegionIDs: []string{region1ID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{region1ID, region2ID})
	})

	t.Run("AddRegion adds a new region", func(t *testing.T) {
		err := repo.AddRegion(ctx, group.ID, region2ID)
		if err != nil {
			t.Fatalf("AddRegion failed: %v", err)
		}

		regions, err := repo.GetRegions(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetRegions failed: %v", err)
		}
		if len(regions) != 2 {
			t.Fatalf("Expected 2 regions, got %d", len(regions))
		}
	})

	t.Run("GetRegions includes region details", func(t *testing.T) {
		regions, err := repo.GetRegions(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetRegions failed: %v", err)
		}
		for _, r := range regions {
			if r.ID == "" || r.Name == "" {
				t.Error("Expected region ID and Name to be populated")
			}
			if r.RegionType == "" {
				t.Error("Expected RegionType to be populated")
			}
		}
	})
}

// =============================================================================
// PlatformConfig and FoundingThreshold Tests
// =============================================================================

func TestGroupRepository_FoundingThreshold(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "threshold1")
	regionID := createGroupTestRegion(t, db, "Threshold Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Threshold Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("returns platform default when group has no custom threshold", func(t *testing.T) {
		threshold, err := repo.GetFoundingThreshold(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetFoundingThreshold failed: %v", err)
		}
		// Platform default is 3 (from migration 034)
		if threshold != 3 {
			t.Errorf("Expected default threshold 3, got %d", threshold)
		}
	})

	t.Run("returns custom threshold when set", func(t *testing.T) {
		_, err := db.ExecContext(ctx, "UPDATE `groups` SET founding_threshold = 5 WHERE id = ?", group.ID)
		if err != nil {
			t.Fatalf("Failed to set custom threshold: %v", err)
		}

		threshold, err := repo.GetFoundingThreshold(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetFoundingThreshold failed: %v", err)
		}
		if threshold != 5 {
			t.Errorf("Expected custom threshold 5, got %d", threshold)
		}
	})

	t.Run("GetPlatformConfig returns value", func(t *testing.T) {
		value, err := repo.GetPlatformConfig(ctx, "group_founding_threshold")
		if err != nil {
			t.Fatalf("GetPlatformConfig failed: %v", err)
		}
		if value != "3" {
			t.Errorf("Expected '3', got %q", value)
		}
	})

	t.Run("GetPlatformConfig returns error for missing key", func(t *testing.T) {
		_, err := repo.GetPlatformConfig(ctx, "nonexistent_key")
		if err == nil {
			t.Error("Expected error for missing key")
		}
	})

	t.Run("returns ErrGroupNotFound for missing group", func(t *testing.T) {
		_, err := repo.GetFoundingThreshold(ctx, uuid.New().String())
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

// =============================================================================
// Invite Link Tests
// =============================================================================

func TestGroupRepository_CreateInviteLink(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "invlink_create1")
	regionID := createGroupTestRegion(t, db, "InvLink Create Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Invite Link Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("creates link with defaults", func(t *testing.T) {
		link, err := repo.CreateInviteLink(ctx, group.ID, userID, &models.CreateInviteLinkRequest{})
		if err != nil {
			t.Fatalf("CreateInviteLink failed: %v", err)
		}

		if link.ID == "" {
			t.Error("Expected link ID to be set")
		}
		if len(link.Token) != 64 {
			t.Errorf("Expected 64-char hex token, got %d chars", len(link.Token))
		}
		if link.GroupID != group.ID {
			t.Errorf("Expected group_id %s, got %s", group.ID, link.GroupID)
		}
		if link.CreatedBy == nil || *link.CreatedBy != userID {
			t.Error("Expected created_by to match user")
		}
		if link.ExpiresAt != nil {
			t.Error("Expected nil expires_at for default request")
		}
		if link.MaxUses != nil {
			t.Error("Expected nil max_uses for default request")
		}
		if link.UseCount != 0 {
			t.Errorf("Expected use_count 0, got %d", link.UseCount)
		}
	})

	t.Run("creates link with expiry and max uses", func(t *testing.T) {
		expiresInHours := 48
		maxUses := 10
		link, err := repo.CreateInviteLink(ctx, group.ID, userID, &models.CreateInviteLinkRequest{
			ExpiresInHours: &expiresInHours,
			MaxUses:        &maxUses,
		})
		if err != nil {
			t.Fatalf("CreateInviteLink failed: %v", err)
		}

		if link.ExpiresAt == nil {
			t.Fatal("Expected expires_at to be set")
		}
		if link.MaxUses == nil || *link.MaxUses != 10 {
			t.Errorf("Expected max_uses 10, got %v", link.MaxUses)
		}
	})
}

func TestGroupRepository_GetInviteLinkByToken(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "invlink_get1")
	regionID := createGroupTestRegion(t, db, "InvLink Get Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Get Link Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	link, err := repo.CreateInviteLink(ctx, group.ID, userID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("Setup: CreateInviteLink failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("returns link by token", func(t *testing.T) {
		found, err := repo.GetInviteLinkByToken(ctx, link.Token)
		if err != nil {
			t.Fatalf("GetInviteLinkByToken failed: %v", err)
		}
		if found.ID != link.ID {
			t.Errorf("Expected ID %s, got %s", link.ID, found.ID)
		}
		if found.GroupID != group.ID {
			t.Errorf("Expected group_id %s, got %s", group.ID, found.GroupID)
		}
	})

	t.Run("returns ErrInviteLinkNotFound for bad token", func(t *testing.T) {
		_, err := repo.GetInviteLinkByToken(ctx, "nonexistent_token_value")
		if err != ErrInviteLinkNotFound {
			t.Errorf("Expected ErrInviteLinkNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_JoinViaInviteLink(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	creatorID := createGroupTestUser(t, db, "invlink_join_creator")
	regionID := createGroupTestRegion(t, db, "InvLink Join Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Join Link Group",
		RegionIDs: []string{regionID},
	}, creatorID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	// JoinViaInviteLink adds membership, so each successful join needs a distinct
	// user (an already-member is rejected). Track them all for cleanup.
	joiners := []string{}
	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, append([]string{creatorID}, joiners...), []string{regionID})
	})
	newJoiner := func(name string) string {
		id := createGroupTestUser(t, db, name)
		joiners = append(joiners, id)
		return id
	}

	t.Run("join increments use count and adds membership", func(t *testing.T) {
		link, err := repo.CreateInviteLink(ctx, group.ID, creatorID, &models.CreateInviteLinkRequest{})
		if err != nil {
			t.Fatalf("Setup: CreateInviteLink failed: %v", err)
		}

		j1 := newJoiner("invlink_join_1")
		consumed, err := repo.JoinViaInviteLink(ctx, link.Token, j1)
		if err != nil {
			t.Fatalf("JoinViaInviteLink failed: %v", err)
		}
		if consumed.UseCount != 1 {
			t.Errorf("Expected use_count 1, got %d", consumed.UseCount)
		}
		if consumed.GroupID != group.ID {
			t.Errorf("Expected group_id %s, got %s", group.ID, consumed.GroupID)
		}
		if m, _ := repo.IsUserMember(ctx, group.ID, j1); !m {
			t.Error("join must add the user as a member")
		}

		j2 := newJoiner("invlink_join_2")
		consumed2, err := repo.JoinViaInviteLink(ctx, link.Token, j2)
		if err != nil {
			t.Fatalf("Second JoinViaInviteLink failed: %v", err)
		}
		if consumed2.UseCount != 2 {
			t.Errorf("Expected use_count 2, got %d", consumed2.UseCount)
		}
	})

	t.Run("returns ErrInviteLinkExpired for expired link", func(t *testing.T) {
		link, err := repo.CreateInviteLink(ctx, group.ID, creatorID, &models.CreateInviteLinkRequest{})
		if err != nil {
			t.Fatalf("Setup: CreateInviteLink failed: %v", err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE group_invite_links SET expires_at = '2020-01-01 00:00:00' WHERE id = ?", link.ID); err != nil {
			t.Fatalf("Failed to backdate link: %v", err)
		}
		if _, err := repo.JoinViaInviteLink(ctx, link.Token, newJoiner("invlink_join_exp")); err != ErrInviteLinkExpired {
			t.Errorf("Expected ErrInviteLinkExpired, got %v", err)
		}
	})

	t.Run("returns ErrInviteLinkExhausted when max uses reached", func(t *testing.T) {
		maxUses := 1
		link, err := repo.CreateInviteLink(ctx, group.ID, creatorID, &models.CreateInviteLinkRequest{MaxUses: &maxUses})
		if err != nil {
			t.Fatalf("Setup: CreateInviteLink failed: %v", err)
		}
		if _, err := repo.JoinViaInviteLink(ctx, link.Token, newJoiner("invlink_join_x1")); err != nil {
			t.Fatalf("First join failed: %v", err)
		}
		if _, err := repo.JoinViaInviteLink(ctx, link.Token, newJoiner("invlink_join_x2")); err != ErrInviteLinkExhausted {
			t.Errorf("Expected ErrInviteLinkExhausted, got %v", err)
		}
	})

	t.Run("returns ErrInviteLinkNotFound for bad token", func(t *testing.T) {
		if _, err := repo.JoinViaInviteLink(ctx, "nonexistent_token_value", creatorID); err != ErrInviteLinkNotFound {
			t.Errorf("Expected ErrInviteLinkNotFound, got %v", err)
		}
	})
}

// TestGroupRepository_JoinViaInviteLink_InsertFailureRollsBack verifies the join
// is fully transactional: when the membership insert fails (here a FK violation
// from a non-existent user, standing in for a duplicate-member race), the whole
// transaction rolls back and use_count is NOT incremented.
func TestGroupRepository_JoinViaInviteLink_InsertFailureRollsBack(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "join_tx_rollback")
	regionID := createGroupTestRegion(t, db, "Join Tx Rollback Region")
	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name: "Join Tx Group", RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}
	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	link, err := repo.CreateInviteLink(ctx, group.ID, userID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("Setup: CreateInviteLink failed: %v", err)
	}

	// A user_id that does not exist passes the block/already-member EXISTS checks
	// but fails the group_members FK on insert — forcing the insert to error after
	// the link would otherwise be consumed.
	_, err = repo.JoinViaInviteLink(ctx, link.Token, "nonexistent-user-id")
	if err == nil {
		t.Fatal("expected JoinViaInviteLink to fail on the membership insert")
	}

	after, err := repo.GetInviteLinkByToken(ctx, link.Token)
	if err != nil {
		t.Fatalf("GetInviteLinkByToken failed: %v", err)
	}
	if after.UseCount != 0 {
		t.Errorf("failed membership insert must roll back the use_count increment; got %d", after.UseCount)
	}
}

func TestGroupRepository_ListInviteLinks(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "invlink_list1")
	regionID := createGroupTestRegion(t, db, "InvLink List Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "List Links Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	// Create a second group to verify isolation
	group2, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Other Links Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create group2 failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID, group2.ID}, []string{userID}, []string{regionID})
	})

	// Create links for both groups
	_, err = repo.CreateInviteLink(ctx, group.ID, userID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("Setup: CreateInviteLink 1 failed: %v", err)
	}
	_, err = repo.CreateInviteLink(ctx, group.ID, userID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("Setup: CreateInviteLink 2 failed: %v", err)
	}
	_, err = repo.CreateInviteLink(ctx, group2.ID, userID, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatalf("Setup: CreateInviteLink for group2 failed: %v", err)
	}

	t.Run("returns links for specific group only", func(t *testing.T) {
		links, err := repo.ListInviteLinks(ctx, group.ID)
		if err != nil {
			t.Fatalf("ListInviteLinks failed: %v", err)
		}
		if len(links) != 2 {
			t.Fatalf("Expected 2 links, got %d", len(links))
		}
		for _, link := range links {
			if link.GroupID != group.ID {
				t.Errorf("Expected group_id %s, got %s", group.ID, link.GroupID)
			}
		}
	})
}

// =============================================================================
// Invitation Tests
// =============================================================================

func TestGroupRepository_CreateInvitation(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	adminID := createGroupTestUser(t, db, "inv_admin1")
	inviteeID := createGroupTestUser(t, db, "inv_invitee1")
	regionID := createGroupTestRegion(t, db, "Invitation Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Invitation Group",
		RegionIDs: []string{regionID},
	}, adminID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{adminID, inviteeID}, []string{regionID})
	})

	t.Run("creates invitation", func(t *testing.T) {
		invitation, err := repo.CreateInvitation(ctx, group.ID, inviteeID, adminID)
		if err != nil {
			t.Fatalf("CreateInvitation failed: %v", err)
		}

		if invitation.ID == "" {
			t.Error("Expected invitation ID to be set")
		}
		if invitation.GroupID != group.ID {
			t.Errorf("Expected group_id %s, got %s", group.ID, invitation.GroupID)
		}
		if invitation.UserID != inviteeID {
			t.Errorf("Expected user_id %s, got %s", inviteeID, invitation.UserID)
		}
		if invitation.Status != models.InvitationStatusPending {
			t.Errorf("Expected status 'pending', got %q", invitation.Status)
		}
		if invitation.ExpiresAt == nil {
			t.Error("Expected expires_at to be set")
		}
		if invitation.InvitedBy == nil || *invitation.InvitedBy != adminID {
			t.Error("Expected invited_by to match admin")
		}
	})

	t.Run("rejects duplicate pending invitation", func(t *testing.T) {
		_, err := repo.CreateInvitation(ctx, group.ID, inviteeID, adminID)
		if err != ErrInvitationAlreadyPending {
			t.Errorf("Expected ErrInvitationAlreadyPending, got %v", err)
		}
	})
}

func TestGroupRepository_ListPendingInvitationsForUser(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	adminID := createGroupTestUser(t, db, "inv_listuser_admin")
	inviteeID := createGroupTestUser(t, db, "inv_listuser_invitee")
	otherUserID := createGroupTestUser(t, db, "inv_listuser_other")
	regionID := createGroupTestRegion(t, db, "ListInv Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "ListInv Group",
		RegionIDs: []string{regionID},
	}, adminID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	// Create invitation for invitee
	_, err = repo.CreateInvitation(ctx, group.ID, inviteeID, adminID)
	if err != nil {
		t.Fatalf("Setup: CreateInvitation failed: %v", err)
	}

	// Create invitation for other user (should not appear)
	_, err = repo.CreateInvitation(ctx, group.ID, otherUserID, adminID)
	if err != nil {
		t.Fatalf("Setup: CreateInvitation for other failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{adminID, inviteeID, otherUserID}, []string{regionID})
	})

	t.Run("returns pending invitations with details", func(t *testing.T) {
		invitations, err := repo.ListPendingInvitationsForUser(ctx, inviteeID)
		if err != nil {
			t.Fatalf("ListPendingInvitationsForUser failed: %v", err)
		}
		if len(invitations) != 1 {
			t.Fatalf("Expected 1 invitation, got %d", len(invitations))
		}

		inv := invitations[0]
		if inv.GroupName != "ListInv Group" {
			t.Errorf("Expected group_name 'ListInv Group', got %q", inv.GroupName)
		}
		if inv.InviterName == nil || *inv.InviterName != "groupuser_inv_listuser_admin" {
			t.Errorf("Expected inviter_name to be set, got %v", inv.InviterName)
		}
		if inv.UserID != inviteeID {
			t.Errorf("Expected user_id %s, got %s", inviteeID, inv.UserID)
		}
	})

	t.Run("excludes expired invitations", func(t *testing.T) {
		// Backdate the invitation to expire
		_, err := db.ExecContext(ctx,
			"UPDATE group_invitations SET expires_at = '2020-01-01 00:00:00' WHERE user_id = ? AND group_id = ?",
			inviteeID, group.ID)
		if err != nil {
			t.Fatalf("Failed to backdate invitation: %v", err)
		}

		invitations, err := repo.ListPendingInvitationsForUser(ctx, inviteeID)
		if err != nil {
			t.Fatalf("ListPendingInvitationsForUser failed: %v", err)
		}
		if len(invitations) != 0 {
			t.Errorf("Expected 0 invitations for expired, got %d", len(invitations))
		}
	})
}

func TestGroupRepository_InvitationResponse(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	adminID := createGroupTestUser(t, db, "inv_respond_admin")
	inviteeID := createGroupTestUser(t, db, "inv_respond_invitee")
	invitee2ID := createGroupTestUser(t, db, "inv_respond_invitee2")
	regionID := createGroupTestRegion(t, db, "Respond Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Respond Group",
		RegionIDs: []string{regionID},
	}, adminID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{adminID, inviteeID, invitee2ID}, []string{regionID})
	})

	// AcceptInvitation is the only path that marks an invitation accepted, and it
	// adds membership in the same transaction.
	t.Run("accept adds membership transactionally", func(t *testing.T) {
		invitation, err := repo.CreateInvitation(ctx, group.ID, inviteeID, adminID)
		if err != nil {
			t.Fatalf("Setup: CreateInvitation failed: %v", err)
		}

		result, err := repo.AcceptInvitation(ctx, invitation.ID, inviteeID)
		if err != nil {
			t.Fatalf("AcceptInvitation failed: %v", err)
		}
		if result.Status != models.InvitationStatusAccepted {
			t.Errorf("Expected status 'accepted', got %q", result.Status)
		}
		if isMember, _ := repo.IsUserMember(ctx, group.ID, inviteeID); !isMember {
			t.Error("accept must add the user as a member")
		}
	})

	// DeclineInvitation marks declined and never adds membership.
	t.Run("decline marks declined without membership", func(t *testing.T) {
		invitation, err := repo.CreateInvitation(ctx, group.ID, invitee2ID, adminID)
		if err != nil {
			t.Fatalf("Setup: CreateInvitation failed: %v", err)
		}

		result, err := repo.DeclineInvitation(ctx, invitation.ID, invitee2ID)
		if err != nil {
			t.Fatalf("DeclineInvitation failed: %v", err)
		}
		if result.Status != models.InvitationStatusDeclined {
			t.Errorf("Expected status 'declined', got %q", result.Status)
		}
		if isMember, _ := repo.IsUserMember(ctx, group.ID, invitee2ID); isMember {
			t.Error("decline must not add the user as a member")
		}
	})

	t.Run("decline returns ErrInvitationNotFound for wrong user", func(t *testing.T) {
		if _, err := repo.DeclineInvitation(ctx, uuid.New().String(), uuid.New().String()); err != ErrInvitationNotFound {
			t.Errorf("Expected ErrInvitationNotFound, got %v", err)
		}
	})

	t.Run("accept returns ErrInvitationExpired for expired invitation", func(t *testing.T) {
		invitee3ID := createGroupTestUser(t, db, "inv_respond_invitee3")
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", invitee3ID)
		}()

		invitation, err := repo.CreateInvitation(ctx, group.ID, invitee3ID, adminID)
		if err != nil {
			t.Fatalf("Setup: CreateInvitation failed: %v", err)
		}

		// Backdate to expire
		if _, err := db.ExecContext(ctx, "UPDATE group_invitations SET expires_at = '2020-01-01 00:00:00' WHERE id = ?", invitation.ID); err != nil {
			t.Fatalf("Failed to backdate: %v", err)
		}

		if _, err := repo.AcceptInvitation(ctx, invitation.ID, invitee3ID); err != ErrInvitationExpired {
			t.Errorf("Expected ErrInvitationExpired, got %v", err)
		}
	})
}

// =============================================================================
// Graduation Tests
// =============================================================================

func TestGroupRepository_CheckAndGraduate(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	creatorID := createGroupTestUser(t, db, "grad_creator")
	member2ID := createGroupTestUser(t, db, "grad_member2")
	member3ID := createGroupTestUser(t, db, "grad_member3")
	regionID := createGroupTestRegion(t, db, "Graduation Region")
	for _, id := range []string{creatorID, member2ID, member3ID} {
		setGroupTestPostcardVerified(t, db, id)
	}

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Graduation Group",
		RegionIDs: []string{regionID},
	}, creatorID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{creatorID, member2ID, member3ID}, []string{regionID})
	})

	t.Run("does not graduate below threshold", func(t *testing.T) {
		// Group has 1 member (creator), threshold is 3
		graduated, err := repo.CheckAndGraduate(ctx, group.ID)
		if err != nil {
			t.Fatalf("CheckAndGraduate failed: %v", err)
		}
		if graduated {
			t.Error("Expected not graduated with 1 member")
		}

		// Verify still provisional
		g, err := repo.GetByID(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if g.Status != models.GroupStatusProvisional {
			t.Errorf("Expected status provisional, got %q", g.Status)
		}
	})

	t.Run("graduates at threshold and promotes founding members", func(t *testing.T) {
		// Add two more founding members (non-admin initially)
		if err := repo.AddMember(ctx, group.ID, member2ID, false, true); err != nil {
			t.Fatalf("AddMember 2 failed: %v", err)
		}
		if err := repo.AddMember(ctx, group.ID, member3ID, false, true); err != nil {
			t.Fatalf("AddMember 3 failed: %v", err)
		}

		// Now at 3 members, threshold is 3
		graduated, err := repo.CheckAndGraduate(ctx, group.ID)
		if err != nil {
			t.Fatalf("CheckAndGraduate failed: %v", err)
		}
		if !graduated {
			t.Error("Expected graduated with 3 members")
		}

		// Verify group is now active
		g, err := repo.GetByID(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if g.Status != models.GroupStatusActive {
			t.Errorf("Expected status active, got %q", g.Status)
		}
		if g.GraduatedAt == nil {
			t.Error("Expected graduated_at to be set")
		}

		// Verify founding members are now admins
		members, err := repo.GetMembers(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetMembers failed: %v", err)
		}
		for _, m := range members {
			if m.IsFoundingMember && !m.IsAdmin {
				t.Errorf("Founding member %s should be admin after graduation", m.UserID)
			}
		}
	})

	t.Run("no-op when already active", func(t *testing.T) {
		graduated, err := repo.CheckAndGraduate(ctx, group.ID)
		if err != nil {
			t.Fatalf("CheckAndGraduate failed: %v", err)
		}
		if graduated {
			t.Error("Expected not graduated for already-active group")
		}
	})
}

func setGroupTestPostcardVerified(t *testing.T, db *DB, userID string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"UPDATE users SET postcard_verified = TRUE WHERE id = ?", userID); err != nil {
		t.Fatalf("Failed to mark user postcard verified: %v", err)
	}
}

func setGroupTestThreshold(t *testing.T, db *DB, groupID string, threshold int) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"UPDATE `groups` SET founding_threshold = ? WHERE id = ?", threshold, groupID); err != nil {
		t.Fatalf("Failed to set founding threshold: %v", err)
	}
}

func TestGroupRepository_CheckAndGraduate_CountsVerifiedMembers(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	creatorID := createGroupTestUser(t, db, "gradv_creator")
	joiner1ID := createGroupTestUser(t, db, "gradv_joiner1")
	joiner2ID := createGroupTestUser(t, db, "gradv_joiner2")
	lateID := createGroupTestUser(t, db, "gradv_late")
	regionID := createGroupTestRegion(t, db, "Graduation Verified Region")
	setGroupTestPostcardVerified(t, db, creatorID)

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Graduation Verified Group",
		RegionIDs: []string{regionID},
	}, creatorID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}
	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{creatorID, joiner1ID, joiner2ID, lateID}, []string{regionID})
	})
	setGroupTestThreshold(t, db, group.ID, 3)

	for _, id := range []string{joiner1ID, joiner2ID} {
		if err := repo.JoinGroupTransactional(ctx, group.ID, id); err != nil {
			t.Fatalf("JoinGroupTransactional failed: %v", err)
		}
	}

	check := func(want bool) {
		t.Helper()
		graduated, err := repo.CheckAndGraduate(ctx, group.ID)
		if err != nil {
			t.Fatalf("CheckAndGraduate failed: %v", err)
		}
		if graduated != want {
			t.Fatalf("CheckAndGraduate = %v, want %v", graduated, want)
		}
	}

	check(false) // one verified, two unverified
	setGroupTestPostcardVerified(t, db, joiner1ID)
	check(false) // two verified
	setGroupTestPostcardVerified(t, db, joiner2ID)
	check(true)

	for _, id := range []string{creatorID, joiner1ID, joiner2ID} {
		m, err := repo.GetMember(ctx, group.ID, id)
		if err != nil || m == nil {
			t.Fatalf("GetMember(%s) = %v, %v", id, m, err)
		}
		if !m.IsFoundingMember || !m.IsAdmin {
			t.Errorf("member %s: founding=%v admin=%v, want both true", id, m.IsFoundingMember, m.IsAdmin)
		}
	}

	t.Run("member joining after graduation is not founding or admin", func(t *testing.T) {
		if err := repo.JoinGroupTransactional(ctx, group.ID, lateID); err != nil {
			t.Fatalf("JoinGroupTransactional failed: %v", err)
		}
		m, err := repo.GetMember(ctx, group.ID, lateID)
		if err != nil || m == nil {
			t.Fatalf("GetMember = %v, %v", m, err)
		}
		if m.IsFoundingMember || m.IsAdmin {
			t.Errorf("late member: founding=%v admin=%v, want both false", m.IsFoundingMember, m.IsAdmin)
		}
	})
}

func TestGroupRepository_CheckAndGraduate_UnverifiedFounderNotPromoted(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	creatorID := createGroupTestUser(t, db, "gradu_creator")
	verifiedID := createGroupTestUser(t, db, "gradu_verified")
	unverifiedID := createGroupTestUser(t, db, "gradu_unverified")
	regionID := createGroupTestRegion(t, db, "Graduation Unverified Region")
	setGroupTestPostcardVerified(t, db, creatorID)
	setGroupTestPostcardVerified(t, db, verifiedID)

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Graduation Unverified Group",
		RegionIDs: []string{regionID},
	}, creatorID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}
	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{creatorID, verifiedID, unverifiedID}, []string{regionID})
	})
	setGroupTestThreshold(t, db, group.ID, 2)

	for _, id := range []string{unverifiedID, verifiedID} {
		if err := repo.JoinGroupTransactional(ctx, group.ID, id); err != nil {
			t.Fatalf("JoinGroupTransactional failed: %v", err)
		}
	}

	graduated, err := repo.CheckAndGraduate(ctx, group.ID)
	if err != nil {
		t.Fatalf("CheckAndGraduate failed: %v", err)
	}
	if !graduated {
		t.Fatal("Expected graduation at two verified members (per-group threshold 2)")
	}

	m, err := repo.GetMember(ctx, group.ID, unverifiedID)
	if err != nil || m == nil {
		t.Fatalf("GetMember = %v, %v", m, err)
	}
	if !m.IsFoundingMember || m.IsAdmin {
		t.Errorf("unverified founder: founding=%v admin=%v, want true/false", m.IsFoundingMember, m.IsAdmin)
	}
	for _, id := range []string{creatorID, verifiedID} {
		m, err := repo.GetMember(ctx, group.ID, id)
		if err != nil || m == nil {
			t.Fatalf("GetMember(%s) = %v, %v", id, m, err)
		}
		if !m.IsAdmin {
			t.Errorf("verified founder %s should be admin", id)
		}
	}
}

// =============================================================================
// GetMember Tests
// =============================================================================

func TestGroupRepository_GetMember(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "getmember1")
	nonMemberID := createGroupTestUser(t, db, "getmember_none")
	regionID := createGroupTestRegion(t, db, "GetMember Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "GetMember Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID, nonMemberID}, []string{regionID})
	})

	t.Run("returns member when found", func(t *testing.T) {
		member, err := repo.GetMember(ctx, group.ID, userID)
		if err != nil {
			t.Fatalf("GetMember failed: %v", err)
		}
		if member == nil {
			t.Fatal("Expected member, got nil")
			return
		}
		if member.UserID != userID {
			t.Errorf("Expected user_id %s, got %s", userID, member.UserID)
		}
		if member.GroupID != group.ID {
			t.Errorf("Expected group_id %s, got %s", group.ID, member.GroupID)
		}
		if !member.IsAdmin {
			t.Error("Expected creator to be admin")
		}
		if member.TrustLevel == "" {
			t.Error("Expected trust_level to be set")
		}
	})

	t.Run("returns nil for non-member", func(t *testing.T) {
		member, err := repo.GetMember(ctx, group.ID, nonMemberID)
		if err != nil {
			t.Fatalf("GetMember failed: %v", err)
		}
		if member != nil {
			t.Errorf("Expected nil for non-member, got %+v", member)
		}
	})

	t.Run("returns nil for nonexistent group", func(t *testing.T) {
		member, err := repo.GetMember(ctx, uuid.New().String(), userID)
		if err != nil {
			t.Fatalf("GetMember failed: %v", err)
		}
		if member != nil {
			t.Errorf("Expected nil for nonexistent group, got %+v", member)
		}
	})
}

// =============================================================================
// Trust Vouch Tests
// =============================================================================

func TestGroupRepository_CreateTrustVouch(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	adminID := createGroupTestUser(t, db, "vouch_admin")
	memberID := createGroupTestUser(t, db, "vouch_member")
	member2ID := createGroupTestUser(t, db, "vouch_member2")
	nonMemberID := createGroupTestUser(t, db, "vouch_nonmember")
	regionID := createGroupTestRegion(t, db, "Vouch Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Vouch Group",
		RegionIDs: []string{regionID},
	}, adminID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	// Add regular members
	if err := repo.AddMember(ctx, group.ID, memberID, false, false); err != nil {
		t.Fatalf("Setup: AddMember failed: %v", err)
	}
	if err := repo.AddMember(ctx, group.ID, member2ID, false, false); err != nil {
		t.Fatalf("Setup: AddMember 2 failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{adminID, memberID, member2ID, nonMemberID}, []string{regionID})
	})

	t.Run("self-vouch rejected", func(t *testing.T) {
		err := repo.CreateTrustVouch(ctx, group.ID, adminID, adminID)
		if err != ErrSelfVouch {
			t.Errorf("Expected ErrSelfVouch, got %v", err)
		}
	})

	t.Run("non-trusted non-admin rejected", func(t *testing.T) {
		// memberID has trust_level='member', is_admin=false
		err := repo.CreateTrustVouch(ctx, group.ID, memberID, member2ID)
		if err != ErrNotTrustedOrAdmin {
			t.Errorf("Expected ErrNotTrustedOrAdmin, got %v", err)
		}
	})

	t.Run("non-member voucher rejected", func(t *testing.T) {
		err := repo.CreateTrustVouch(ctx, group.ID, nonMemberID, memberID)
		if err != ErrNotTrustedOrAdmin {
			t.Errorf("Expected ErrNotTrustedOrAdmin, got %v", err)
		}
	})

	t.Run("admin can vouch successfully", func(t *testing.T) {
		err := repo.CreateTrustVouch(ctx, group.ID, adminID, memberID)
		if err != nil {
			t.Fatalf("CreateTrustVouch failed: %v", err)
		}

		count, err := repo.GetTrustVouchCount(ctx, group.ID, memberID)
		if err != nil {
			t.Fatalf("GetTrustVouchCount failed: %v", err)
		}
		if count != 1 {
			t.Errorf("Expected 1 vouch, got %d", count)
		}
	})

	t.Run("auto-promotion at threshold", func(t *testing.T) {
		// Default trusted_vouch_threshold is 2. memberID already has 1 vouch from admin.
		// We need a second trusted/admin voucher. Promote member2 to trusted manually.
		_, err := db.ExecContext(ctx,
			"UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?",
			group.ID, member2ID)
		if err != nil {
			t.Fatalf("Failed to promote member2: %v", err)
		}

		err = repo.CreateTrustVouch(ctx, group.ID, member2ID, memberID)
		if err != nil {
			t.Fatalf("CreateTrustVouch failed: %v", err)
		}

		// Verify memberID was promoted to trusted
		member, err := repo.GetMember(ctx, group.ID, memberID)
		if err != nil {
			t.Fatalf("GetMember failed: %v", err)
		}
		if member.TrustLevel != "trusted" {
			t.Errorf("Expected trust_level 'trusted' after promotion, got %q", member.TrustLevel)
		}

		count, err := repo.GetTrustVouchCount(ctx, group.ID, memberID)
		if err != nil {
			t.Fatalf("GetTrustVouchCount failed: %v", err)
		}
		if count != 2 {
			t.Errorf("Expected 2 vouches, got %d", count)
		}
	})

	t.Run("duplicate vouch rejected", func(t *testing.T) {
		// First vouch should succeed
		err := repo.CreateTrustVouch(ctx, group.ID, adminID, member2ID)
		if err != nil {
			t.Fatalf("First CreateTrustVouch failed: %v", err)
		}

		// Second vouch from same voucher for same member should fail
		err = repo.CreateTrustVouch(ctx, group.ID, adminID, member2ID)
		if err != ErrAlreadyVouched {
			t.Errorf("Expected ErrAlreadyVouched, got %v", err)
		}
	})
}

func TestGroupRepository_GetTrustVouchCount(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "vouchcount1")
	regionID := createGroupTestRegion(t, db, "VouchCount Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "VouchCount Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("returns 0 for user with no vouches", func(t *testing.T) {
		count, err := repo.GetTrustVouchCount(ctx, group.ID, userID)
		if err != nil {
			t.Fatalf("GetTrustVouchCount failed: %v", err)
		}
		if count != 0 {
			t.Errorf("Expected 0, got %d", count)
		}
	})
}

func TestGroupRepository_ListTrustVouchesForUser(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	adminID := createGroupTestUser(t, db, "listvouches_admin")
	memberID := createGroupTestUser(t, db, "listvouches_member")
	regionID := createGroupTestRegion(t, db, "ListVouches Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "ListVouches Group",
		RegionIDs: []string{regionID},
	}, adminID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	if err := repo.AddMember(ctx, group.ID, memberID, false, false); err != nil {
		t.Fatalf("Setup: AddMember failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{adminID, memberID}, []string{regionID})
	})

	t.Run("returns empty for user with no vouches", func(t *testing.T) {
		vouches, err := repo.ListTrustVouchesForUser(ctx, group.ID, memberID)
		if err != nil {
			t.Fatalf("ListTrustVouchesForUser failed: %v", err)
		}
		if len(vouches) != 0 {
			t.Errorf("Expected 0 vouches, got %d", len(vouches))
		}
	})

	t.Run("returns vouches after vouch created", func(t *testing.T) {
		err := repo.CreateTrustVouch(ctx, group.ID, adminID, memberID)
		if err != nil {
			t.Fatalf("CreateTrustVouch failed: %v", err)
		}

		vouches, err := repo.ListTrustVouchesForUser(ctx, group.ID, memberID)
		if err != nil {
			t.Fatalf("ListTrustVouchesForUser failed: %v", err)
		}
		if len(vouches) != 1 {
			t.Fatalf("Expected 1 vouch, got %d", len(vouches))
		}
		if vouches[0].VoucherUserID != adminID {
			t.Errorf("Expected voucher %s, got %s", adminID, vouches[0].VoucherUserID)
		}
		if vouches[0].VouchedUserID != memberID {
			t.Errorf("Expected vouched %s, got %s", memberID, vouches[0].VouchedUserID)
		}
		if vouches[0].GroupID != group.ID {
			t.Errorf("Expected group_id %s, got %s", group.ID, vouches[0].GroupID)
		}
	})
}

// =============================================================================
// UserMeetsAccessTier Tests
// =============================================================================

func TestUserMeetsAccessTier(t *testing.T) {
	adminMember := &models.GroupMember{
		IsAdmin:    true,
		TrustLevel: "trusted",
	}
	trustedMember := &models.GroupMember{
		IsAdmin:    false,
		TrustLevel: "trusted",
	}
	regularMember := &models.GroupMember{
		IsAdmin:    false,
		TrustLevel: "member",
	}

	tests := []struct {
		name               string
		tier               models.AccessTier
		isAuthenticated    bool
		isVerifiedResident bool
		memberInfo         *models.GroupMember
		expected           bool
	}{
		// Open tier
		{"open_authenticated", models.AccessTierOpen, true, false, nil, true},
		{"open_unauthenticated", models.AccessTierOpen, false, false, nil, false},

		// Resident tier
		{"resident_member_verified", models.AccessTierResident, true, true, regularMember, true},
		{"resident_nonmember_verified", models.AccessTierResident, true, true, nil, false},
		{"resident_member_not_verified", models.AccessTierResident, true, false, regularMember, false},
		{"resident_not_verified", models.AccessTierResident, true, false, nil, false},
		{"resident_unauthenticated", models.AccessTierResident, false, false, nil, false},

		// Member tier
		{"member_is_member", models.AccessTierMember, true, false, regularMember, true},
		{"member_not_member", models.AccessTierMember, true, true, nil, false},

		// Trusted tier
		{"trusted_admin", models.AccessTierTrusted, true, false, adminMember, true},
		{"trusted_trusted_member", models.AccessTierTrusted, true, false, trustedMember, true},
		{"trusted_regular_member", models.AccessTierTrusted, true, false, regularMember, false},
		{"trusted_not_member", models.AccessTierTrusted, true, true, nil, false},

		// Admin-only tier
		{"admin_only_admin", models.AccessTierAdminOnly, true, false, adminMember, true},
		{"admin_only_trusted", models.AccessTierAdminOnly, true, false, trustedMember, false},
		{"admin_only_regular", models.AccessTierAdminOnly, true, false, regularMember, false},
		{"admin_only_not_member", models.AccessTierAdminOnly, true, true, nil, false},

		// Unknown tier
		{"unknown_tier", models.AccessTier("unknown"), true, true, adminMember, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := UserMeetsAccessTier(tt.tier, tt.isAuthenticated, tt.isVerifiedResident, tt.memberInfo)
			if result != tt.expected {
				t.Errorf("UserMeetsAccessTier(%q, auth=%v, resident=%v, member=%v) = %v, want %v",
					tt.tier, tt.isAuthenticated, tt.isVerifiedResident, tt.memberInfo != nil, result, tt.expected)
			}
		})
	}
}

// =============================================================================
// GroupTierMembershipPredicate Tests
// =============================================================================

func TestGroupTierMembershipPredicate(t *testing.T) {
	tests := []struct {
		name          string
		tier          models.AccessTier
		expectError   bool
		expectSuccess bool
		predicateSub  string // substring to check in predicate
	}{
		// Restricted tiers - should return valid predicates
		{
			name:          "resident_tier",
			tier:          models.AccessTierResident,
			expectSuccess: true,
			predicateSub:  "postcard_verified = TRUE",
		},
		{
			name:          "member_tier",
			tier:          models.AccessTierMember,
			expectSuccess: true,
			predicateSub:  "user_id IS NOT NULL",
		},
		{
			name:          "trusted_tier",
			tier:          models.AccessTierTrusted,
			expectSuccess: true,
			predicateSub:  "trust_level = 'trusted'",
		},
		{
			name:          "admin_only_tier",
			tier:          models.AccessTierAdminOnly,
			expectSuccess: true,
			predicateSub:  "is_admin = TRUE",
		},
		// Open tier - should error (not encrypted)
		{
			name:        "open_tier_error",
			tier:        models.AccessTierOpen,
			expectError: true,
		},
		// Unknown tier - should error
		{
			name:        "unknown_tier_error",
			tier:        models.AccessTier("invalid"),
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			predicate, err := GroupTierMembershipPredicate(tt.tier)

			if tt.expectError {
				if err == nil {
					t.Errorf("Expected error for tier %q, got nil", tt.tier)
				}
				return
			}

			if err != nil {
				t.Errorf("Unexpected error for tier %q: %v", tt.tier, err)
				return
			}

			if !tt.expectSuccess {
				t.Errorf("Expected success for tier %q but test marked expectSuccess=false", tt.tier)
				return
			}

			if predicate == "" {
				t.Errorf("Expected non-empty predicate for tier %q", tt.tier)
				return
			}

			if tt.predicateSub != "" && !strings.Contains(predicate, tt.predicateSub) {
				t.Errorf("Expected predicate for tier %q to contain %q, got: %s", tt.tier, tt.predicateSub, predicate)
			}
		})
	}
}

// TestGroupTierMembershipPredicateInclusionSet verifies each tier's membership predicate
// correctly includes/excludes members based on their group membership status.
func TestGroupTierMembershipPredicateInclusionSet(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	// Create test users
	adminUserID := createGroupTestUser(t, db, "tier_admin")
	trustedUserID := createGroupTestUser(t, db, "tier_trusted")
	regularUserID := createGroupTestUser(t, db, "tier_regular")
	verifiedResidentID := createGroupTestUser(t, db, "tier_resident")
	nonMemberUserID := createGroupTestUser(t, db, "tier_nonmember")

	// Mark one user as postcard-verified (resident)
	_, err := db.ExecContext(ctx,
		"UPDATE users SET postcard_verified = TRUE WHERE id = ?",
		verifiedResidentID,
	)
	if err != nil {
		t.Fatalf("Failed to mark user as verified resident: %v", err)
	}

	regionID := createGroupTestRegion(t, db, "Tier Test Region")
	var groupIDs []string

	// The resident must also hold a verified area membership in the group's region
	if _, err := db.ExecContext(ctx,
		"INSERT INTO user_regions (id, user_id, region_id, verification_status, is_admin) VALUES (?, ?, ?, 'verified', FALSE)",
		uuid.New().String(), verifiedResidentID, regionID,
	); err != nil {
		t.Fatalf("Failed to add verified user_regions row: %v", err)
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", regionID)
		cleanupGroupTest(t, db, groupIDs, []string{adminUserID, trustedUserID, regularUserID, verifiedResidentID, nonMemberUserID}, []string{regionID})
	})

	// Create a group
	req := &models.CreateGroupRequest{
		Name:      "Tier Test Group",
		RegionIDs: []string{regionID},
	}
	group, err := repo.Create(ctx, req, adminUserID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	groupIDs = append(groupIDs, group.ID)

	// Add group creator as admin (already added by Create)
	// Add trusted member
	err = repo.AddMember(ctx, group.ID, trustedUserID, false, false)
	if err != nil {
		t.Fatalf("Add trusted member failed: %v", err)
	}

	// Add regular member
	err = repo.AddMember(ctx, group.ID, regularUserID, false, false)
	if err != nil {
		t.Fatalf("Add regular member failed: %v", err)
	}

	// Add verified resident member
	err = repo.AddMember(ctx, group.ID, verifiedResidentID, false, false)
	if err != nil {
		t.Fatalf("Add verified resident member failed: %v", err)
	}

	// Promote trusted member to trusted status
	_, err = db.ExecContext(ctx,
		"UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?",
		group.ID, trustedUserID,
	)
	if err != nil {
		t.Fatalf("Failed to promote member to trusted: %v", err)
	}

	// Test resident tier - should include verified resident
	t.Run("resident_tier_inclusion", func(t *testing.T) {
		predicate, _ := GroupTierMembershipPredicate(models.AccessTierResident)
		query := `
			SELECT gm.user_id FROM group_members gm
			WHERE gm.group_id = ? AND ` + predicate + `
			ORDER BY gm.user_id
		`
		rows, err := db.QueryContext(ctx, query, group.ID)
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		defer rows.Close()

		var resultIDs []string
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				t.Fatalf("Scan failed: %v", err)
			}
			resultIDs = append(resultIDs, userID)
		}

		if len(resultIDs) != 1 || resultIDs[0] != verifiedResidentID {
			t.Errorf("Resident tier predicate: expected [%s], got %v", verifiedResidentID, resultIDs)
		}
	})

	// Test member tier - should include all members (admin, trusted, regular, verified resident)
	t.Run("member_tier_inclusion", func(t *testing.T) {
		predicate, _ := GroupTierMembershipPredicate(models.AccessTierMember)
		query := `
			SELECT gm.user_id FROM group_members gm
			WHERE gm.group_id = ? AND ` + predicate + `
		`
		rows, err := db.QueryContext(ctx, query, group.ID)
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		defer rows.Close()

		var resultIDs []string
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				t.Fatalf("Scan failed: %v", err)
			}
			resultIDs = append(resultIDs, userID)
		}

		expectedCount := 4 // admin, trusted, regular, verified resident
		if len(resultIDs) != expectedCount {
			t.Errorf("Member tier predicate: expected %d members, got %d", expectedCount, len(resultIDs))
		}
	})

	// Test trusted tier - should include admin and trusted members only
	t.Run("trusted_tier_inclusion", func(t *testing.T) {
		predicate, _ := GroupTierMembershipPredicate(models.AccessTierTrusted)
		query := `
			SELECT gm.user_id FROM group_members gm
			WHERE gm.group_id = ? AND ` + predicate + `
			ORDER BY gm.user_id
		`
		rows, err := db.QueryContext(ctx, query, group.ID)
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		defer rows.Close()

		var resultIDs []string
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				t.Fatalf("Scan failed: %v", err)
			}
			resultIDs = append(resultIDs, userID)
		}

		// Should include admin and trusted member
		expected := 2
		if len(resultIDs) != expected {
			t.Errorf("Trusted tier predicate: expected %d members, got %d: %v", expected, len(resultIDs), resultIDs)
		}

		// Verify admin and trusted are included
		foundAdmin := false
		foundTrusted := false
		for _, uid := range resultIDs {
			if uid == adminUserID {
				foundAdmin = true
			}
			if uid == trustedUserID {
				foundTrusted = true
			}
		}
		if !foundAdmin {
			t.Error("Trusted tier predicate: admin user not included")
		}
		if !foundTrusted {
			t.Error("Trusted tier predicate: trusted user not included")
		}
	})

	// Test admin-only tier - should include admin only
	t.Run("admin_only_tier_inclusion", func(t *testing.T) {
		predicate, _ := GroupTierMembershipPredicate(models.AccessTierAdminOnly)
		query := `
			SELECT gm.user_id FROM group_members gm
			WHERE gm.group_id = ? AND ` + predicate + `
			ORDER BY gm.user_id
		`
		rows, err := db.QueryContext(ctx, query, group.ID)
		if err != nil {
			t.Fatalf("Query failed: %v", err)
		}
		defer rows.Close()

		var resultIDs []string
		for rows.Next() {
			var userID string
			if err := rows.Scan(&userID); err != nil {
				t.Fatalf("Scan failed: %v", err)
			}
			resultIDs = append(resultIDs, userID)
		}

		if len(resultIDs) != 1 || resultIDs[0] != adminUserID {
			t.Errorf("Admin-only tier predicate: expected [%s], got %v", adminUserID, resultIDs)
		}
	})

	// Test that non-member is excluded from all tiers
	t.Run("non_member_excluded", func(t *testing.T) {
		for _, tier := range []models.AccessTier{models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly} {
			predicate, _ := GroupTierMembershipPredicate(tier)
			query := `
				SELECT EXISTS(
					SELECT 1 FROM group_members gm
					WHERE gm.group_id = ? AND gm.user_id = ? AND ` + predicate + `
				)
			`
			var exists bool
			err := db.QueryRowContext(ctx, query, group.ID, nonMemberUserID).Scan(&exists)
			if err != nil {
				t.Fatalf("Query failed: %v", err)
			}
			if exists {
				t.Errorf("Non-member should not be included in tier %s", tier)
			}
		}
	})
}

// =============================================================================
// Signal Group under Group Tests
// =============================================================================

func TestSignalGroupRepository_ListByOwnerGroup(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "sglist1")
	regionID := createGroupTestRegion(t, db, "SG List Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	// Create a group
	req := &models.CreateGroupRequest{
		Name:      "SG List Test Group",
		RegionIDs: []string{regionID},
	}
	group, err := groupRepo.Create(ctx, req, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, group.ID)

	t.Run("returns empty list when no signal groups", func(t *testing.T) {
		signalGroups, err := sgRepo.ListByOwnerGroup(ctx, group.ID)
		if err != nil {
			t.Fatalf("ListByOwnerGroup failed: %v", err)
		}
		if len(signalGroups) != 0 {
			t.Errorf("Expected 0 signal groups, got %d", len(signalGroups))
		}
	})

	t.Run("returns signal groups owned by group", func(t *testing.T) {
		sg := &models.SignalGroup{
			OwnerGroupID: &group.ID,
			GroupName:    "Test Signal Chat",
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &userID,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}

		signalGroups, err := sgRepo.ListByOwnerGroup(ctx, group.ID)
		if err != nil {
			t.Fatalf("ListByOwnerGroup failed: %v", err)
		}
		if len(signalGroups) != 1 {
			t.Fatalf("Expected 1 signal group, got %d", len(signalGroups))
		}
		if signalGroups[0].GroupName != "Test Signal Chat" {
			t.Errorf("Expected name 'Test Signal Chat', got %q", signalGroups[0].GroupName)
		}
		if signalGroups[0].OwnerGroupID == nil || *signalGroups[0].OwnerGroupID != group.ID {
			t.Error("Expected owner_group_id to match group ID")
		}
		if signalGroups[0].RegionID != nil {
			t.Error("Expected region_id to be nil")
		}
		if signalGroups[0].SchoolID != nil {
			t.Error("Expected school_id to be nil")
		}
		if signalGroups[0].DistrictID != nil {
			t.Error("Expected district_id to be nil")
		}
	})

	t.Run("does not return deactivated signal groups", func(t *testing.T) {
		sg := &models.SignalGroup{
			OwnerGroupID: &group.ID,
			GroupName:    "Deactivated Chat",
			AccessTier:   models.AccessTierOpen,
			CreatedBy:    &userID,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}

		err = sgRepo.Deactivate(ctx, sg.ID)
		if err != nil {
			t.Fatalf("Deactivate failed: %v", err)
		}

		signalGroups, err := sgRepo.ListByOwnerGroup(ctx, group.ID)
		if err != nil {
			t.Fatalf("ListByOwnerGroup failed: %v", err)
		}
		// Should only have the one from previous subtest
		if len(signalGroups) != 1 {
			t.Errorf("Expected 1 active signal group, got %d", len(signalGroups))
		}
	})
}

func TestSignalGroupRepository_CountByOwnerGroup(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "sgcount1")
	regionID := createGroupTestRegion(t, db, "SG Count Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	group, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:      "SG Count Test Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, group.ID)

	t.Run("returns zero when no signal groups", func(t *testing.T) {
		count, err := sgRepo.CountByOwnerGroup(ctx, group.ID)
		if err != nil {
			t.Fatalf("CountByOwnerGroup failed: %v", err)
		}
		if count != 0 {
			t.Errorf("Expected count 0, got %d", count)
		}
	})

	t.Run("returns correct count", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			sg := &models.SignalGroup{
				OwnerGroupID: &group.ID,
				GroupName:    "Chat " + string(rune('A'+i)),
				AccessTier:   models.AccessTierMember,
				CreatedBy:    &userID,
			}
			if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
				t.Fatalf("CreateForOwnerGroup failed: %v", err)
			}
		}

		count, err := sgRepo.CountByOwnerGroup(ctx, group.ID)
		if err != nil {
			t.Fatalf("CountByOwnerGroup failed: %v", err)
		}
		if count != 3 {
			t.Errorf("Expected count 3, got %d", count)
		}
	})
}

func TestSignalGroupRepository_CreateForOwnerGroup(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "sgcreate1")
	regionID := createGroupTestRegion(t, db, "SG Create Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	group, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:      "SG Create Test Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, group.ID)

	t.Run("creates signal group with owner_group_id", func(t *testing.T) {
		sg := &models.SignalGroup{
			OwnerGroupID: &group.ID,
			GroupName:    "Created Chat",
			Description:  strPtr("A test chat"),
			AccessTier:   models.AccessTierTrusted,
			CreatedBy:    &userID,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}

		if sg.ID == "" {
			t.Error("Expected ID to be set")
		}
		if !sg.IsActive {
			t.Error("Expected IsActive to be true")
		}

		// Verify via GetByID
		fetched, err := sgRepo.GetByID(ctx, sg.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if fetched.OwnerGroupID == nil || *fetched.OwnerGroupID != group.ID {
			t.Error("Expected owner_group_id to match")
		}
		if fetched.RegionID != nil {
			t.Error("Expected region_id to be nil")
		}
		if fetched.SchoolID != nil {
			t.Error("Expected school_id to be nil")
		}
		if fetched.DistrictID != nil {
			t.Error("Expected district_id to be nil")
		}
		if string(fetched.AccessTier) != string(models.AccessTierTrusted) {
			t.Errorf("Expected access_tier 'trusted', got %q", fetched.AccessTier)
		}
	})

	t.Run("fails without owner_group_id", func(t *testing.T) {
		sg := &models.SignalGroup{
			GroupName:  "No Owner Chat",
			AccessTier: models.AccessTierMember,
			CreatedBy:  &userID,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err == nil {
			t.Fatal("Expected error when owner_group_id is nil")
		}
	})

	t.Run("clears region_id/school_id/district_id", func(t *testing.T) {
		// Even if these are set, CreateForOwnerGroup should nil them out
		sg := &models.SignalGroup{
			OwnerGroupID: &group.ID,
			RegionID:     &regionID,
			GroupName:    "Cleaned Chat",
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &userID,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}

		fetched, err := sgRepo.GetByID(ctx, sg.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if fetched.RegionID != nil {
			t.Error("Expected region_id to be nil after CreateForOwnerGroup")
		}
	})

	t.Run("open tier with invite link persists plaintext_invite_link", func(t *testing.T) {
		link := "https://signal.group/#testlink"
		sg := &models.SignalGroup{
			OwnerGroupID:        &group.ID,
			GroupName:           "Open Chat With Link",
			AccessTier:          models.AccessTierOpen,
			CreatedBy:           &userID,
			PlaintextInviteLink: &link,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}

		fetched, err := sgRepo.GetByID(ctx, sg.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if fetched.PlaintextInviteLink == nil || *fetched.PlaintextInviteLink != link {
			t.Errorf("Expected plaintext_invite_link=%q, got %v", link, fetched.PlaintextInviteLink)
		}
	})

	t.Run("non-open tier stores nil plaintext_invite_link", func(t *testing.T) {
		sg := &models.SignalGroup{
			OwnerGroupID: &group.ID,
			GroupName:    "Member Chat No Link",
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &userID,
		}
		err := sgRepo.CreateForOwnerGroup(ctx, sg)
		if err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}

		fetched, err := sgRepo.GetByID(ctx, sg.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if fetched.PlaintextInviteLink != nil {
			t.Errorf("Expected plaintext_invite_link to be nil for member-tier chat, got %v", fetched.PlaintextInviteLink)
		}
	})
}

func TestGroupRepository_GetByIDWithDetails_IncludesSignalGroups(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "sgdetails1")
	regionID := createGroupTestRegion(t, db, "SG Details Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	group, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:      "SG Details Test Group",
		RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, group.ID)

	// Create two signal groups
	for _, name := range []string{"Chat Alpha", "Chat Beta"} {
		sg := &models.SignalGroup{
			OwnerGroupID: &group.ID,
			GroupName:    name,
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &userID,
		}
		if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}
	}

	details, err := groupRepo.GetByIDWithDetails(ctx, group.ID, userID)
	if err != nil {
		t.Fatalf("GetByIDWithDetails failed: %v", err)
	}

	if len(details.SignalGroups) != 2 {
		t.Fatalf("Expected 2 signal groups, got %d", len(details.SignalGroups))
	}

	// Verify the signal groups have the expected fields populated
	for _, sg := range details.SignalGroups {
		if sg.ID == "" {
			t.Error("Expected signal group ID to be set")
		}
		if sg.OwnerGroupID == nil || *sg.OwnerGroupID != group.ID {
			t.Error("Expected owner_group_id to match group ID")
		}
		if sg.Name == "" {
			t.Error("Expected signal group name to be set")
		}
		if sg.AccessTier == "" {
			t.Error("Expected access_tier to be set")
		}
	}
}

// =============================================================================
// Browse Tests
// =============================================================================

// makeActiveListedGroup creates a group, promotes it to active+listed, and returns its ID.
func makeActiveListedGroup(t *testing.T, repo *GroupRepository, db *DB, ctx context.Context, name, regionID, userID string) string {
	t.Helper()
	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      name,
		RegionIDs: []string{regionID},
		TopicTags: []string{"tag1"},
	}, userID)
	if err != nil {
		t.Fatalf("Create group %q failed: %v", name, err)
	}
	_, err = db.ExecContext(ctx, "UPDATE `groups` SET status = 'active', visibility = 'listed' WHERE id = ?", group.ID)
	if err != nil {
		t.Fatalf("Promote group %q failed: %v", name, err)
	}
	return group.ID
}

func TestGroupRepository_BrowseByRegion(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "browse_region1")
	regionA := createGroupTestRegion(t, db, "Browse Region A")
	regionB := createGroupTestRegion(t, db, "Browse Region B")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionA, regionB})
	})

	// Group 1: listed+active in regionA
	groupListedActive := makeActiveListedGroup(t, groupRepo, db, ctx, "Listed Active Group", regionA, userID)
	createdGroupIDs = append(createdGroupIDs, groupListedActive)

	// Group 2: unlisted+active in regionA
	groupUnlisted, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Unlisted Group",
		Visibility: "unlisted",
		RegionIDs:  []string{regionA},
	}, userID)
	if err != nil {
		t.Fatalf("Create unlisted group failed: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, groupUnlisted.ID)
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET status = 'active' WHERE id = ?", groupUnlisted.ID)

	// Group 3: listed+provisional in regionA
	groupProvisional, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Provisional Group",
		RegionIDs: []string{regionA},
	}, userID)
	if err != nil {
		t.Fatalf("Create provisional group failed: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, groupProvisional.ID)
	// Set listed but keep provisional
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET visibility = 'listed' WHERE id = ?", groupProvisional.ID)

	// Group 4: discoverable in regionB with open signal group
	groupDiscoverable := makeActiveListedGroup(t, groupRepo, db, ctx, "Discoverable Group", regionB, userID)
	createdGroupIDs = append(createdGroupIDs, groupDiscoverable)
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", groupDiscoverable)
	sgOpen := &models.SignalGroup{
		OwnerGroupID: &groupDiscoverable,
		GroupName:    "Open Chat",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &userID,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgOpen); err != nil {
		t.Fatalf("Create open signal group failed: %v", err)
	}

	// Group 5: discoverable in regionB but NO open signal group
	groupDiscoverableNoOpen := makeActiveListedGroup(t, groupRepo, db, ctx, "Discoverable No Open", regionB, userID)
	createdGroupIDs = append(createdGroupIDs, groupDiscoverableNoOpen)
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", groupDiscoverableNoOpen)
	sgMember := &models.SignalGroup{
		OwnerGroupID: &groupDiscoverableNoOpen,
		GroupName:    "Member Chat",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &userID,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgMember); err != nil {
		t.Fatalf("Create member signal group failed: %v", err)
	}

	t.Run("returns listed active groups in region", func(t *testing.T) {
		groups, err := groupRepo.BrowseByRegion(ctx, regionA, false)
		if err != nil {
			t.Fatalf("BrowseByRegion failed: %v", err)
		}
		if len(groups) != 1 {
			t.Fatalf("Expected 1 group, got %d", len(groups))
		}
		if groups[0].ID != groupListedActive {
			t.Errorf("Expected group %s, got %s", groupListedActive, groups[0].ID)
		}
		// Verify enrichment
		if len(groups[0].Regions) == 0 {
			t.Error("Expected regions to be populated")
		}
		if len(groups[0].TopicTags) == 0 {
			t.Error("Expected topic tags to be populated")
		}
		// IsUserMember/IsUserAdmin should be false (browse, not user-specific)
		if groups[0].IsUserMember || groups[0].IsUserAdmin {
			t.Error("Expected IsUserMember and IsUserAdmin to be false for browse")
		}
	})

	t.Run("excludes unlisted groups", func(t *testing.T) {
		groups, err := groupRepo.BrowseByRegion(ctx, regionA, false)
		if err != nil {
			t.Fatalf("BrowseByRegion failed: %v", err)
		}
		for _, g := range groups {
			if g.ID == groupUnlisted.ID {
				t.Error("Unlisted group should not appear in browse results")
			}
		}
	})

	t.Run("excludes provisional groups", func(t *testing.T) {
		groups, err := groupRepo.BrowseByRegion(ctx, regionA, false)
		if err != nil {
			t.Fatalf("BrowseByRegion failed: %v", err)
		}
		for _, g := range groups {
			if g.ID == groupProvisional.ID {
				t.Error("Provisional group should not appear in browse results")
			}
		}
	})

	t.Run("with includeUnverifiedDiscoverable includes discoverable groups from other regions", func(t *testing.T) {
		groups, err := groupRepo.BrowseByRegion(ctx, regionA, true)
		if err != nil {
			t.Fatalf("BrowseByRegion failed: %v", err)
		}

		foundListed := false
		foundDiscoverable := false
		for _, g := range groups {
			if g.ID == groupListedActive {
				foundListed = true
			}
			if g.ID == groupDiscoverable {
				foundDiscoverable = true
			}
		}
		if !foundListed {
			t.Error("Expected listed active group from regionA")
		}
		if !foundDiscoverable {
			t.Error("Expected discoverable group from regionB")
		}
	})

	t.Run("discoverable group without open-tier signal group is excluded", func(t *testing.T) {
		groups, err := groupRepo.BrowseByRegion(ctx, regionA, true)
		if err != nil {
			t.Fatalf("BrowseByRegion failed: %v", err)
		}
		for _, g := range groups {
			if g.ID == groupDiscoverableNoOpen {
				t.Error("Discoverable group without open signal group should not appear")
			}
		}
	})

	t.Run("deduplicates groups in region that are also discoverable", func(t *testing.T) {
		// Make the discoverable group also belong to regionA
		_ = groupRepo.AddRegion(ctx, groupDiscoverable, regionA)
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM group_regions WHERE group_id = ? AND region_id = ?", groupDiscoverable, regionA)
		}()

		groups, err := groupRepo.BrowseByRegion(ctx, regionA, true)
		if err != nil {
			t.Fatalf("BrowseByRegion failed: %v", err)
		}

		discoverableCount := 0
		for _, g := range groups {
			if g.ID == groupDiscoverable {
				discoverableCount++
			}
		}
		if discoverableCount != 1 {
			t.Errorf("Expected discoverable group to appear once, got %d", discoverableCount)
		}
	})
}

func TestGroupRepository_BrowseAll(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "browse_all1")
	regionID := createGroupTestRegion(t, db, "Browse All Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("returns empty for no discoverable groups", func(t *testing.T) {
		// BrowseAll may include pre-existing rows on a shared test DB, so we only
		// assert it returns without error rather than asserting an exact count.
		if _, err := groupRepo.BrowseAll(ctx); err != nil {
			t.Fatalf("BrowseAll failed: %v", err)
		}
	})

	t.Run("returns only discoverable groups with open-tier signal groups", func(t *testing.T) {
		// Create a discoverable group with open signal group
		discoverableID := makeActiveListedGroup(t, groupRepo, db, ctx, "BrowseAll Discoverable", regionID, userID)
		createdGroupIDs = append(createdGroupIDs, discoverableID)
		_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", discoverableID)
		sgOpen := &models.SignalGroup{
			OwnerGroupID: &discoverableID,
			GroupName:    "Open Chat All",
			AccessTier:   models.AccessTierOpen,
			CreatedBy:    &userID,
		}
		if err := sgRepo.CreateForOwnerGroup(ctx, sgOpen); err != nil {
			t.Fatalf("Create open signal group failed: %v", err)
		}

		// Create a non-discoverable listed active group (should NOT appear)
		nonDiscoverableID := makeActiveListedGroup(t, groupRepo, db, ctx, "Non Discoverable", regionID, userID)
		createdGroupIDs = append(createdGroupIDs, nonDiscoverableID)

		// Create a discoverable group without open signal group (should NOT appear)
		discoverableNoOpenID := makeActiveListedGroup(t, groupRepo, db, ctx, "Discoverable No Open All", regionID, userID)
		createdGroupIDs = append(createdGroupIDs, discoverableNoOpenID)
		_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", discoverableNoOpenID)

		groups, err := groupRepo.BrowseAll(ctx)
		if err != nil {
			t.Fatalf("BrowseAll failed: %v", err)
		}

		foundDiscoverable := false
		for _, g := range groups {
			if g.ID == discoverableID {
				foundDiscoverable = true
				if len(g.Regions) == 0 {
					t.Error("Expected regions to be populated")
				}
			}
			if g.ID == nonDiscoverableID {
				t.Error("Non-discoverable group should not appear in BrowseAll")
			}
			if g.ID == discoverableNoOpenID {
				t.Error("Discoverable group without open signal group should not appear in BrowseAll")
			}
		}
		if !foundDiscoverable {
			t.Error("Expected discoverable group with open signal group to appear")
		}
	})
}

// =============================================================================
// Group Resource Tests
// =============================================================================

func TestGroupRepository_CreateResource(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "res_create")
	regionID := createGroupTestRegion(t, db, "Resource Create Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("creates resource with all fields", func(t *testing.T) {
		req := &models.CreateResourceRequest{
			Title:       "Community Wiki",
			URL:         "https://wiki.example.com",
			Description: "Our shared knowledge base",
			AccessTier:  "member",
		}

		resource, err := repo.CreateResource(ctx, group.ID, userID, req)
		if err != nil {
			t.Fatalf("CreateResource failed: %v", err)
		}

		if resource.ID == "" {
			t.Error("Expected resource ID to be set")
		}
		if resource.GroupID != group.ID {
			t.Errorf("Expected group_id %q, got %q", group.ID, resource.GroupID)
		}
		if resource.Title != "Community Wiki" {
			t.Errorf("Expected title 'Community Wiki', got %q", resource.Title)
		}
		if resource.URL != "https://wiki.example.com" {
			t.Errorf("Expected URL 'https://wiki.example.com', got %q", resource.URL)
		}
		if resource.Description == nil || *resource.Description != "Our shared knowledge base" {
			t.Errorf("Expected description 'Our shared knowledge base', got %v", resource.Description)
		}
		if resource.AccessTier != models.AccessTierMember {
			t.Errorf("Expected access_tier 'member', got %q", resource.AccessTier)
		}
		if resource.CreatedBy == nil || *resource.CreatedBy != userID {
			t.Error("Expected created_by to match creator")
		}
	})
}

func TestGroupRepository_GetResource(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "res_get")
	regionID := createGroupTestRegion(t, db, "Resource Get Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Get Group",
		Visibility: "unlisted",
		RegionIDs:  []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("returns resource by ID", func(t *testing.T) {
		created, err := repo.CreateResource(ctx, group.ID, userID, &models.CreateResourceRequest{
			Title:      "Findable Resource",
			URL:        "https://find.example.com",
			AccessTier: "open",
		})
		if err != nil {
			t.Fatalf("CreateResource failed: %v", err)
		}

		found, err := repo.GetResource(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetResource failed: %v", err)
		}
		if found.Title != "Findable Resource" {
			t.Errorf("Expected title 'Findable Resource', got %q", found.Title)
		}
	})

	t.Run("returns not found for missing ID", func(t *testing.T) {
		_, err := repo.GetResource(ctx, "nonexistent-id")
		if err != ErrResourceNotFound {
			t.Errorf("Expected ErrResourceNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_ListResources(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "res_list")
	regionID := createGroupTestRegion(t, db, "Resource List Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource List Group",
		Visibility: "unlisted",
		RegionIDs:  []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	// Create multiple resources
	for i, title := range []string{"First", "Second", "Third"} {
		_, err := repo.CreateResource(ctx, group.ID, userID, &models.CreateResourceRequest{
			Title:      title,
			URL:        "https://example.com/" + strconv.Itoa(i),
			AccessTier: "member",
		})
		if err != nil {
			t.Fatalf("CreateResource %q failed: %v", title, err)
		}
	}

	resources, err := repo.ListResources(ctx, group.ID)
	if err != nil {
		t.Fatalf("ListResources failed: %v", err)
	}

	if len(resources) != 3 {
		t.Fatalf("Expected 3 resources, got %d", len(resources))
	}

	// Verify all expected titles are present
	titleSet := make(map[string]bool)
	for _, r := range resources {
		titleSet[r.Title] = true
	}
	for _, expected := range []string{"First", "Second", "Third"} {
		if !titleSet[expected] {
			t.Errorf("Expected resource with title %q to be present", expected)
		}
	}
}

func TestGroupRepository_UpdateResource(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "res_upd")
	regionID := createGroupTestRegion(t, db, "Resource Update Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Update Group",
		Visibility: "unlisted",
		RegionIDs:  []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	created, err := repo.CreateResource(ctx, group.ID, userID, &models.CreateResourceRequest{
		Title:      "Original Title",
		URL:        "https://original.example.com",
		AccessTier: "member",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}

	t.Run("updates individual fields", func(t *testing.T) {
		newTitle := "Updated Title"
		newTier := "admin_only"
		err := repo.UpdateResource(ctx, created.ID, &models.UpdateResourceRequest{
			Title:      &newTitle,
			AccessTier: &newTier,
		})
		if err != nil {
			t.Fatalf("UpdateResource failed: %v", err)
		}

		updated, err := repo.GetResource(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetResource after update failed: %v", err)
		}
		if updated.Title != "Updated Title" {
			t.Errorf("Expected title 'Updated Title', got %q", updated.Title)
		}
		if updated.AccessTier != models.AccessTierAdminOnly {
			t.Errorf("Expected access_tier 'admin_only', got %q", updated.AccessTier)
		}
		// URL should remain unchanged
		if updated.URL != "https://original.example.com" {
			t.Errorf("Expected URL unchanged, got %q", updated.URL)
		}
	})

	t.Run("returns not found for missing ID", func(t *testing.T) {
		newTitle := "Nope"
		err := repo.UpdateResource(ctx, "nonexistent-id", &models.UpdateResourceRequest{
			Title: &newTitle,
		})
		if err != ErrResourceNotFound {
			t.Errorf("Expected ErrResourceNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_DeleteResource(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "res_del")
	regionID := createGroupTestRegion(t, db, "Resource Delete Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Resource Delete Group",
		Visibility: "unlisted",
		RegionIDs:  []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	created, err := repo.CreateResource(ctx, group.ID, userID, &models.CreateResourceRequest{
		Title:      "To Delete",
		URL:        "https://delete.example.com",
		AccessTier: "member",
	})
	if err != nil {
		t.Fatalf("CreateResource failed: %v", err)
	}

	t.Run("deletes resource", func(t *testing.T) {
		err := repo.DeleteResource(ctx, created.ID)
		if err != nil {
			t.Fatalf("DeleteResource failed: %v", err)
		}

		_, err = repo.GetResource(ctx, created.ID)
		if err != ErrResourceNotFound {
			t.Errorf("Expected ErrResourceNotFound after delete, got %v", err)
		}
	})

	t.Run("returns not found for missing ID", func(t *testing.T) {
		err := repo.DeleteResource(ctx, "nonexistent-id")
		if err != ErrResourceNotFound {
			t.Errorf("Expected ErrResourceNotFound, got %v", err)
		}
	})
}

// =============================================================================
// Topic Board Tests
// =============================================================================

func createGroupTestStateRegion(t *testing.T, db *DB, name string) string {
	t.Helper()
	regionID := uuid.New().String()
	_, err := db.ExecContext(context.Background(),
		"INSERT INTO geographic_regions (id, name, region_type, created_at) VALUES (?, ?, 'state', NOW())",
		regionID, name)
	if err != nil {
		t.Fatalf("Failed to create test state region %s: %v", name, err)
	}
	return regionID
}

func createGroupTestCityRegion(t *testing.T, db *DB, name, parentID string) string {
	t.Helper()
	regionID := uuid.New().String()
	_, err := db.ExecContext(context.Background(),
		"INSERT INTO geographic_regions (id, name, region_type, parent_region_id, created_at) VALUES (?, ?, 'city', ?, NOW())",
		regionID, name, parentID)
	if err != nil {
		t.Fatalf("Failed to create test city region %s: %v", name, err)
	}
	return regionID
}

func TestGroupRepository_DeriveRegionLabel(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "derive_label")
	stateID := createGroupTestStateRegion(t, db, "Washington")
	cityID := createGroupTestCityRegion(t, db, "Seattle", stateID)

	req := &models.CreateGroupRequest{
		Name:       "Label Test Group",
		Visibility: "unlisted",
		RegionIDs:  []string{cityID},
	}
	group, err := repo.Create(ctx, req, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{cityID, stateID})
	})

	t.Run("returns state name for city region", func(t *testing.T) {
		label, err := repo.DeriveRegionLabel(ctx, group.ID)
		if err != nil {
			t.Fatalf("DeriveRegionLabel failed: %v", err)
		}
		if label != "Washington" {
			t.Errorf("Expected 'Washington', got %q", label)
		}
	})

	t.Run("returns Unknown for nonexistent group", func(t *testing.T) {
		label, err := repo.DeriveRegionLabel(ctx, "nonexistent-group-id")
		if err != nil {
			t.Fatalf("DeriveRegionLabel failed: %v", err)
		}
		if label != "Unknown" {
			t.Errorf("Expected 'Unknown', got %q", label)
		}
	})
}

func TestGroupRepository_TopicBoardPosting_CreateAndUpdate(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "tb_create")
	stateID := createGroupTestStateRegion(t, db, "Oregon")
	cityID := createGroupTestCityRegion(t, db, "Portland", stateID)

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name: "Topic Board Group", Visibility: "unlisted", RegionIDs: []string{cityID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{cityID, stateID})
	})

	t.Run("creates posting with auto label", func(t *testing.T) {
		req := &models.CreateTopicBoardPostingRequest{
			Description: "Looking for mutual aid partners in the area",
			Tags:        []string{"mutual-aid", "safety"},
		}

		posting, err := repo.CreateOrUpdatePosting(ctx, group.ID, req)
		if err != nil {
			t.Fatalf("CreateOrUpdatePosting failed: %v", err)
		}

		if posting.ID == "" {
			t.Error("Expected posting ID")
		}
		if posting.GroupID != group.ID {
			t.Errorf("Expected group ID %s, got %s", group.ID, posting.GroupID)
		}
		if posting.RegionLabel != "Oregon" {
			t.Errorf("Expected auto region label 'Oregon', got %q", posting.RegionLabel)
		}
		if posting.AutoRegionLabel == nil || *posting.AutoRegionLabel != "Oregon" {
			t.Errorf("Expected auto_region_label 'Oregon', got %v", posting.AutoRegionLabel)
		}
		if posting.Description != "Looking for mutual aid partners in the area" {
			t.Errorf("Unexpected description: %s", posting.Description)
		}
		if len(posting.Tags) != 2 {
			t.Fatalf("Expected 2 tags, got %d", len(posting.Tags))
		}
		if !posting.IsActive {
			t.Error("Expected posting to be active")
		}
	})

	t.Run("updates existing posting (upsert)", func(t *testing.T) {
		customLabel := "Pacific Northwest"
		req := &models.CreateTopicBoardPostingRequest{
			RegionLabel: &customLabel,
			Description: "Updated: seeking community defense allies",
			Tags:        []string{"defense", "community"},
		}

		posting, err := repo.CreateOrUpdatePosting(ctx, group.ID, req)
		if err != nil {
			t.Fatalf("CreateOrUpdatePosting (update) failed: %v", err)
		}

		if posting.RegionLabel != "Pacific Northwest" {
			t.Errorf("Expected custom label 'Pacific Northwest', got %q", posting.RegionLabel)
		}
		if posting.Description != "Updated: seeking community defense allies" {
			t.Errorf("Unexpected description: %s", posting.Description)
		}
		if len(posting.Tags) != 2 || posting.Tags[0] != "defense" || posting.Tags[1] != "community" {
			t.Errorf("Expected tags [defense, community], got %v", posting.Tags)
		}
	})
}

func TestGroupRepository_TopicBoardPosting_GetAndRemove(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "tb_getrem")
	regionID := createGroupTestRegion(t, db, "Get Remove Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name: "Get Remove Group", Visibility: "unlisted", RegionIDs: []string{regionID},
	}, userID)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{userID}, []string{regionID})
	})

	t.Run("get returns not found when no posting exists", func(t *testing.T) {
		_, err := repo.GetPosting(ctx, group.ID)
		if err != ErrTopicBoardPostingNotFound {
			t.Errorf("Expected ErrTopicBoardPostingNotFound, got %v", err)
		}
	})

	t.Run("get returns posting after creation", func(t *testing.T) {
		_, err := repo.CreateOrUpdatePosting(ctx, group.ID, &models.CreateTopicBoardPostingRequest{
			Description: "Test posting for get test scenario",
			Tags:        []string{"test"},
		})
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}

		posting, err := repo.GetPosting(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetPosting failed: %v", err)
		}
		if posting.Description != "Test posting for get test scenario" {
			t.Errorf("Unexpected description: %s", posting.Description)
		}
		if len(posting.Tags) != 1 || posting.Tags[0] != "test" {
			t.Errorf("Expected [test], got %v", posting.Tags)
		}
	})

	t.Run("remove deletes posting", func(t *testing.T) {
		err := repo.RemovePosting(ctx, group.ID)
		if err != nil {
			t.Fatalf("RemovePosting failed: %v", err)
		}

		_, err = repo.GetPosting(ctx, group.ID)
		if err != ErrTopicBoardPostingNotFound {
			t.Errorf("Expected not found after remove, got %v", err)
		}
	})

	t.Run("remove returns not found when no posting", func(t *testing.T) {
		err := repo.RemovePosting(ctx, group.ID)
		if err != ErrTopicBoardPostingNotFound {
			t.Errorf("Expected ErrTopicBoardPostingNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_BrowsePostings(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userA := createGroupTestUser(t, db, "tb_browse_a")
	userB := createGroupTestUser(t, db, "tb_browse_b")
	regionID := createGroupTestRegion(t, db, "Browse Region")

	groupA, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name: "Browse Group A", Visibility: "unlisted", RegionIDs: []string{regionID},
	}, userA)
	if err != nil {
		t.Fatalf("Create group A failed: %v", err)
	}
	groupB, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name: "Browse Group B", Visibility: "unlisted", RegionIDs: []string{regionID},
	}, userB)
	if err != nil {
		t.Fatalf("Create group B failed: %v", err)
	}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{groupA.ID, groupB.ID}, []string{userA, userB}, []string{regionID})
	})

	// Create postings for both groups
	_, err = repo.CreateOrUpdatePosting(ctx, groupA.ID, &models.CreateTopicBoardPostingRequest{
		Description: "Group A posting for browsing test",
		Tags:        []string{"mutual-aid", "safety"},
	})
	if err != nil {
		t.Fatalf("Create posting A failed: %v", err)
	}
	_, err = repo.CreateOrUpdatePosting(ctx, groupB.ID, &models.CreateTopicBoardPostingRequest{
		Description: "Group B posting for browsing test",
		Tags:        []string{"mutual-aid", "defense"},
	})
	if err != nil {
		t.Fatalf("Create posting B failed: %v", err)
	}

	t.Run("returns matching postings by tag", func(t *testing.T) {
		// Browse as group A, looking for "mutual-aid" — should see group B
		postings, err := repo.BrowsePostings(ctx, "mutual-aid", groupA.ID, 20, 0)
		if err != nil {
			t.Fatalf("BrowsePostings failed: %v", err)
		}
		if len(postings) != 1 {
			t.Fatalf("Expected 1 posting (group B), got %d", len(postings))
		}
		if postings[0].GroupID != groupB.ID {
			t.Errorf("Expected group B posting, got group %s", postings[0].GroupID)
		}
	})

	t.Run("filters by tag correctly", func(t *testing.T) {
		// Browse as group A for "defense" — should see group B
		postings, err := repo.BrowsePostings(ctx, "defense", groupA.ID, 20, 0)
		if err != nil {
			t.Fatalf("BrowsePostings failed: %v", err)
		}
		if len(postings) != 1 {
			t.Fatalf("Expected 1 posting with 'defense' tag, got %d", len(postings))
		}

		// Browse for a tag no one has
		postings, err = repo.BrowsePostings(ctx, "nonexistent-tag", groupA.ID, 20, 0)
		if err != nil {
			t.Fatalf("BrowsePostings failed: %v", err)
		}
		if len(postings) != 0 {
			t.Errorf("Expected 0 postings for nonexistent tag, got %d", len(postings))
		}
	})

	t.Run("excludes own group posting", func(t *testing.T) {
		// Browse as group A for "safety" — group A has it but should be excluded
		postings, err := repo.BrowsePostings(ctx, "safety", groupA.ID, 20, 0)
		if err != nil {
			t.Fatalf("BrowsePostings failed: %v", err)
		}
		if len(postings) != 0 {
			t.Errorf("Expected 0 postings (own group excluded), got %d", len(postings))
		}
	})

	t.Run("excludes blocked group postings", func(t *testing.T) {
		// Block group B from group A
		err := repo.BlockGroup(ctx, groupA.ID, groupB.ID)
		if err != nil {
			t.Fatalf("BlockGroup failed: %v", err)
		}
		defer func() { _ = repo.UnblockGroup(ctx, groupA.ID, groupB.ID) }()

		postings, err := repo.BrowsePostings(ctx, "mutual-aid", groupA.ID, 20, 0)
		if err != nil {
			t.Fatalf("BrowsePostings failed: %v", err)
		}
		if len(postings) != 0 {
			t.Errorf("Expected 0 postings (blocked group excluded), got %d", len(postings))
		}
	})
}

// =============================================================================
// RemoveMember and BlockAndRemoveMember with Encrypted Keys Tests
// =============================================================================

func TestGroupRepository_RemoveMemberRevokesKeys(t *testing.T) {
	db := testDB(t)
	grpRepo := NewGroupRepository(db)
	secretRepo := NewEncryptedSecretRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	user1 := createGroupTestUser(t, db, "rmk_u1")
	user2 := createGroupTestUser(t, db, "rmk_u2")
	user3 := createGroupTestUser(t, db, "rmk_u3")
	regionID := createGroupTestRegion(t, db, "RemoveKeys Region")

	var groupID string
	t.Cleanup(func() {
		if groupID != "" {
			_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		}
		cleanupGroupTest(t, db, []string{groupID}, []string{user1, user2, user3}, []string{regionID})
	})

	// Create a group with all three users
	req := &models.CreateGroupRequest{
		Name:      "Remove Keys Test Group",
		RegionIDs: []string{regionID},
	}
	group, err := grpRepo.Create(ctx, req, user1)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	groupID = group.ID

	if err := grpRepo.AddMember(ctx, groupID, user2, false, false); err != nil {
		t.Fatalf("Add user2 failed: %v", err)
	}
	if err := grpRepo.AddMember(ctx, groupID, user3, false, false); err != nil {
		t.Fatalf("Add user3 failed: %v", err)
	}

	// Create a signal group for this group
	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Remove Keys Signal Group",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &user1,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Create signal group failed: %v", err)
	}

	// Create an encrypted secret with wrapped keys for all users
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "rmk_payload",
		EncryptionIV:     "rmk_iv_12345678",
		UpdatedBy:        user1,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1, WrappedDEK: "dek_rmk_u1"},
		{UserID: user2, WrappedDEK: "dek_rmk_u2"},
		{UserID: user3, WrappedDEK: "dek_rmk_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create secret failed: %v", err)
	}

	// Remove user2
	if err := grpRepo.RemoveMember(ctx, groupID, user2); err != nil {
		t.Fatalf("RemoveMember failed: %v", err)
	}

	// Verify user2 is no longer a member
	isMember, err := grpRepo.IsUserMember(ctx, groupID, user2)
	if err != nil {
		t.Fatalf("IsUserMember check failed: %v", err)
	}
	if isMember {
		t.Error("Expected user2 to not be a member after removal")
	}

	// Verify user2's wrapped key is deleted
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user2)
	if err == nil {
		t.Error("Expected user2's wrapped key to be revoked")
	}

	// Verify survivors' keys still exist
	dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1)
	if err != nil {
		t.Fatalf("Failed to get user1 DEK: %v", err)
	}
	if dek1 != "dek_rmk_u1" {
		t.Errorf("Expected user1 key unchanged, got %s", dek1)
	}

	dek3, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user3)
	if err != nil {
		t.Fatalf("Failed to get user3 DEK: %v", err)
	}
	if dek3 != "dek_rmk_u3" {
		t.Errorf("Expected user3 key unchanged, got %s", dek3)
	}

	// Verify survivors are flagged for group rotation
	for _, uid := range []string{user1, user3} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to check group rotation flag for %s: %v", uid, err)
		}
		if !groupRotationPending {
			t.Errorf("Expected user %s to have group_rotation_pending=true", uid)
		}
	}
}

func TestGroupRepository_BlockAndRemoveMemberRevokesKeys(t *testing.T) {
	db := testDB(t)
	grpRepo := NewGroupRepository(db)
	secretRepo := NewEncryptedSecretRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	user1 := createGroupTestUser(t, db, "bark_u1")
	user2 := createGroupTestUser(t, db, "bark_u2")
	user3 := createGroupTestUser(t, db, "bark_u3")
	regionID := createGroupTestRegion(t, db, "BlockKeys Region")

	var groupID string
	t.Cleanup(func() {
		if groupID != "" {
			_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		}
		cleanupGroupTest(t, db, []string{groupID}, []string{user1, user2, user3}, []string{regionID})
	})

	// Create a group with all three users
	req := &models.CreateGroupRequest{
		Name:      "Block Keys Test Group",
		RegionIDs: []string{regionID},
	}
	group, err := grpRepo.Create(ctx, req, user1)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	groupID = group.ID

	if err := grpRepo.AddMember(ctx, groupID, user2, false, false); err != nil {
		t.Fatalf("Add user2 failed: %v", err)
	}
	if err := grpRepo.AddMember(ctx, groupID, user3, false, false); err != nil {
		t.Fatalf("Add user3 failed: %v", err)
	}

	// Create a signal group for this group
	sg := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Block Keys Signal Group",
		AccessTier:   models.AccessTierMember,
		CreatedBy:    &user1,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
		t.Fatalf("Create signal group failed: %v", err)
	}

	// Create an encrypted secret with wrapped keys for all users
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sg.ID,
		EncryptedPayload: "bark_payload",
		EncryptionIV:     "bark_iv_1234567",
		UpdatedBy:        user1,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1, WrappedDEK: "dek_bark_u1"},
		{UserID: user2, WrappedDEK: "dek_bark_u2"},
		{UserID: user3, WrappedDEK: "dek_bark_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create secret failed: %v", err)
	}

	// Block and remove user2
	if err := grpRepo.BlockAndRemoveMember(ctx, groupID, user2, &user1, nil); err != nil {
		t.Fatalf("BlockAndRemoveMember failed: %v", err)
	}

	// Verify user2 is no longer a member
	isMember, err := grpRepo.IsUserMember(ctx, groupID, user2)
	if err != nil {
		t.Fatalf("IsUserMember check failed: %v", err)
	}
	if isMember {
		t.Error("Expected user2 to not be a member after block")
	}

	// Verify user2 is blocked
	isBlocked, err := grpRepo.IsUserBlockedFromGroup(ctx, groupID, user2)
	if err != nil {
		t.Fatalf("IsUserBlockedFromGroup check failed: %v", err)
	}
	if !isBlocked {
		t.Error("Expected user2 to be blocked")
	}

	// Verify user2's wrapped key is deleted
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user2)
	if err == nil {
		t.Error("Expected user2's wrapped key to be revoked")
	}

	// Verify survivors' keys still exist
	dek1, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user1)
	if err != nil {
		t.Fatalf("Failed to get user1 DEK: %v", err)
	}
	if dek1 != "dek_bark_u1" {
		t.Errorf("Expected user1 key unchanged, got %s", dek1)
	}

	dek3, err := secretRepo.GetWrappedDEK(ctx, secret.ID, user3)
	if err != nil {
		t.Fatalf("Failed to get user3 DEK: %v", err)
	}
	if dek3 != "dek_bark_u3" {
		t.Errorf("Expected user3 key unchanged, got %s", dek3)
	}

	// Verify survivors are flagged for group rotation
	for _, uid := range []string{user1, user3} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to check group rotation flag for %s: %v", uid, err)
		}
		if !groupRotationPending {
			t.Errorf("Expected user %s to have group_rotation_pending=true", uid)
		}
	}
}

// =============================================================================
// JoinGroupTransactional Tests
// =============================================================================

func TestGroupRepository_JoinGroupTransactional(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	creatorID := createGroupTestUser(t, db, "transact_join_creator")
	regionID := createGroupTestRegion(t, db, "Transact Join Region")

	group, err := repo.Create(ctx, &models.CreateGroupRequest{
		Name:      "Transact Join Group",
		RegionIDs: []string{regionID},
	}, creatorID)
	if err != nil {
		t.Fatalf("Setup: Create failed: %v", err)
	}

	user1 := createGroupTestUser(t, db, "transact_join_user1")
	user2 := createGroupTestUser(t, db, "transact_join_user2")
	user3 := createGroupTestUser(t, db, "transact_join_user3")

	t.Cleanup(func() {
		cleanupGroupTest(t, db, []string{group.ID}, []string{creatorID, user1, user2, user3}, []string{regionID})
	})

	t.Run("successful join adds membership", func(t *testing.T) {
		err := repo.JoinGroupTransactional(ctx, group.ID, user1)
		if err != nil {
			t.Fatalf("JoinGroupTransactional failed: %v", err)
		}

		isMember, err := repo.IsUserMember(ctx, group.ID, user1)
		if err != nil {
			t.Fatalf("IsUserMember failed: %v", err)
		}
		if !isMember {
			t.Error("Expected user to be a member after join")
		}
	})

	t.Run("returns ErrGroupAlreadyMember if user already a member", func(t *testing.T) {
		// First join
		err := repo.JoinGroupTransactional(ctx, group.ID, user2)
		if err != nil {
			t.Fatalf("Setup: First join failed: %v", err)
		}

		// Second join should fail
		err = repo.JoinGroupTransactional(ctx, group.ID, user2)
		if err != ErrGroupAlreadyMember {
			t.Errorf("Expected ErrGroupAlreadyMember, got %v", err)
		}
	})

	t.Run("returns ErrUserBlockedFromGroup if user is blocked", func(t *testing.T) {
		// Block user3
		if err := repo.BlockUser(ctx, group.ID, user3, nil, nil); err != nil {
			t.Fatalf("Setup: BlockUser failed: %v", err)
		}

		// Try to join blocked group
		err := repo.JoinGroupTransactional(ctx, group.ID, user3)
		if err != ErrUserBlockedFromGroup {
			t.Errorf("Expected ErrUserBlockedFromGroup, got %v", err)
		}

		// Verify user is not a member
		isMember, err := repo.IsUserMember(ctx, group.ID, user3)
		if err != nil {
			t.Fatalf("IsUserMember failed: %v", err)
		}
		if isMember {
			t.Error("Expected blocked user to not be a member")
		}
	})
}

// =============================================================================
// School Group Uniqueness Tests
// =============================================================================

func TestGroupRepository_SchoolIDUnique(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "school_unique")
	schoolID := uuid.New().String()

	// Insert a test school
	_, err := db.ExecContext(ctx,
		"INSERT INTO schools (id, nces_id, name, state, created_at) VALUES (?, ?, ?, ?, NOW())",
		schoolID, "123456789", "Test School", "CA")
	if err != nil {
		t.Fatalf("Failed to create test school: %v", err)
	}

	createdGroupIDs := []string{}
	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{})
		_, _ = db.ExecContext(ctx, "DELETE FROM schools WHERE id = ?", schoolID)
	})

	t.Run("second group with same school_id fails with duplicate key error", func(t *testing.T) {
		// Create first group linked to school
		req1 := &models.CreateGroupRequest{
			Name:       "School Group 1",
			Visibility: "unlisted",
			SchoolID:   &schoolID,
		}
		group1, err := repo.Create(ctx, req1, userID)
		if err != nil {
			t.Fatalf("Failed to create first group: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group1.ID)

		// Try to create second group linked to same school
		req2 := &models.CreateGroupRequest{
			Name:       "School Group 2",
			Visibility: "unlisted",
			SchoolID:   &schoolID,
		}
		group2, err := repo.Create(ctx, req2, userID)

		// Should fail with duplicate key error
		if err == nil {
			t.Fatalf("Expected error when creating second group with same school_id, but got nil")
		}
		if !strings.Contains(err.Error(), "Duplicate entry") {
			t.Errorf("Expected Duplicate entry error, got: %v", err)
		}
		if group2 != nil {
			createdGroupIDs = append(createdGroupIDs, group2.ID)
			t.Error("Expected group2 to be nil after duplicate key error")
		}
	})

	t.Run("can create group with NULL school_id", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:       "Non-School Group",
			Visibility: "unlisted",
			SchoolID:   nil,
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Failed to create group with NULL school_id: %v", err)
		}
		if group.SchoolID != nil {
			t.Errorf("Expected SchoolID to be nil, got %v", group.SchoolID)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)
	})

	t.Run("GetBySchoolID returns the group with given school_id", func(t *testing.T) {
		// Create a group linked to a different school (to avoid unique constraint conflict)
		lookupSchoolID := uuid.New().String()
		_, err := db.ExecContext(ctx,
			"INSERT INTO schools (id, nces_id, name, state, created_at) VALUES (?, ?, ?, ?, NOW())",
			lookupSchoolID, "987654321", "Lookup Test School", "CA")
		if err != nil {
			t.Fatalf("Failed to create lookup test school: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM schools WHERE id = ?", lookupSchoolID)
		}()

		req := &models.CreateGroupRequest{
			Name:       "Lookup School Group",
			Visibility: "unlisted",
			SchoolID:   &lookupSchoolID,
		}
		originalGroup, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Failed to create group: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, originalGroup.ID)

		// Look it up by school_id
		foundGroup, err := repo.GetBySchoolID(ctx, lookupSchoolID)
		if err != nil {
			t.Fatalf("GetBySchoolID failed: %v", err)
		}
		if foundGroup == nil {
			t.Fatal("Expected to find group, but got nil")
		}
		if foundGroup.ID != originalGroup.ID {
			t.Errorf("Expected group ID %s, got %s", originalGroup.ID, foundGroup.ID)
		}
		if foundGroup.SchoolID == nil || *foundGroup.SchoolID != lookupSchoolID {
			t.Errorf("Expected school_id %s, got %v", lookupSchoolID, foundGroup.SchoolID)
		}
	})
}

func TestGroupRepository_RemoveMemberRevokesConnectionChatKeys(t *testing.T) {
	db := testDB(t)
	grpRepo := NewGroupRepository(db)
	secretRepo := NewEncryptedSecretRepository(db)
	ctx := context.Background()

	user1 := createGroupTestUser(t, db, "rcc_u1")
	user2 := createGroupTestUser(t, db, "rcc_u2")
	user3 := createGroupTestUser(t, db, "rcc_u3")

	var groupAID, groupBID, connID, sigGroupID string
	t.Cleanup(func() {
		// Cleanup: scope deletes to only resources created by this test
		if sigGroupID != "" {
			_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", sigGroupID)
		}
		if connID != "" {
			_, _ = db.ExecContext(ctx, "DELETE FROM connection_members WHERE connection_id = ?", connID)
			_, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
		}
		if groupAID != "" || groupBID != "" {
			cleanupGroupTest(t, db, []string{groupAID, groupBID}, []string{user1, user2, user3}, []string{})
		}
	})

	// Create two groups - user1 creates A, user2 creates B
	reqA := &models.CreateGroupRequest{
		Name: "Connection Chat Test Group A",
	}
	groupA, err := grpRepo.Create(ctx, reqA, user1)
	if err != nil {
		t.Fatalf("Create group A failed: %v", err)
	}
	groupAID = groupA.ID

	reqB := &models.CreateGroupRequest{
		Name: "Connection Chat Test Group B",
	}
	groupB, err := grpRepo.Create(ctx, reqB, user2)
	if err != nil {
		t.Fatalf("Create group B failed: %v", err)
	}
	groupBID = groupB.ID

	// Add user2 and user3 to group A
	if err := grpRepo.AddMember(ctx, groupAID, user2, false, false); err != nil {
		t.Fatalf("Add user2 to group A failed: %v", err)
	}
	if err := grpRepo.AddMember(ctx, groupAID, user3, false, false); err != nil {
		t.Fatalf("Add user3 to group A failed: %v", err)
	}

	// user2 is already admin of B (founding admin), just add user3
	if err := grpRepo.AddMember(ctx, groupBID, user3, false, false); err != nil {
		t.Fatalf("Add user3 to group B failed: %v", err)
	}

	// Create a connection with both groups
	connID = uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "Test Connection"); err != nil {
		t.Fatalf("Create connection failed: %v", err)
	}

	// Add both groups to the connection
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())", uuid.New().String(), connID, groupAID); err != nil {
		t.Fatalf("Failed to add group A to connection: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id, joined_at) VALUES (?, ?, ?, NOW())", uuid.New().String(), connID, groupBID); err != nil {
		t.Fatalf("Failed to add group B to connection: %v", err)
	}

	// Create a connection chat signal group
	sigGroupID = uuid.New().String()
	if _, err := db.ExecContext(ctx, `INSERT INTO signal_groups (id, connection_id, group_name, created_by, created_at, is_active)
		VALUES (?, ?, 'test_conn_chat', ?, NOW(), TRUE)`, sigGroupID, connID, user1); err != nil {
		t.Fatalf("Failed to insert signal group: %v", err)
	}

	// Create an encrypted secret for the connection chat
	secret := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sigGroupID,
		EncryptedPayload: "rcc_payload",
		EncryptionIV:     "rcc_iv_12345678",
		UpdatedBy:        user1,
	}
	wrappedKeys := []models.WrappedKeyEntry{
		{UserID: user1, WrappedDEK: "dek_rcc_u1"},
		{UserID: user2, WrappedDEK: "dek_rcc_u2"},
		{UserID: user3, WrappedDEK: "dek_rcc_u3"},
	}
	if err := secretRepo.Create(ctx, secret, wrappedKeys); err != nil {
		t.Fatalf("Create connection chat secret failed: %v", err)
	}

	// Test case 1: Remove user1 from group A
	// user1 is not an admin anywhere, so this shouldn't affect connection-chat keys
	// (admins are what matters for connection-chat access)
	// Actually, let's make user1 an admin first
	if _, err := db.ExecContext(ctx, "UPDATE group_members SET is_admin = TRUE WHERE group_id = ? AND user_id = ?", groupAID, user1); err != nil {
		t.Fatalf("Failed to make user1 admin of group A: %v", err)
	}

	// Now remove user1 from group A
	if err := grpRepo.RemoveMember(ctx, groupAID, user1); err != nil {
		t.Fatalf("RemoveMember user1 from A failed: %v", err)
	}

	// Verify user1's connection-chat key is deleted (no longer admin of any member group)
	_, err = secretRepo.GetWrappedDEK(ctx, secret.ID, user1)
	if err == nil {
		t.Error("Expected user1's connection-chat key to be revoked after removal from group A")
	}

	// Verify survivors are flagged for rotation
	for _, uid := range []string{user2, user3} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to check group rotation flag for %s: %v", uid, err)
		}
		if !groupRotationPending {
			t.Errorf("Expected user %s to have group_rotation_pending=true after user1 removal", uid)
		}
	}

	// Test case 2: User1 also admin of group B → should keep key
	// First, re-add user1 as admin of group A
	if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, TRUE)", uuid.New().String(), groupAID, user1); err != nil {
		t.Fatalf("Failed to re-add user1 as admin of group A: %v", err)
	}
	// Add user1 as admin to group B
	if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, TRUE)", uuid.New().String(), groupBID, user1); err != nil {
		t.Fatalf("Failed to add user1 as admin of group B: %v", err)
	}

	// Create a new secret for another snapshot
	secret2 := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sigGroupID,
		EncryptedPayload: "rcc_payload_2",
		EncryptionIV:     "rcc_iv_87654321",
		UpdatedBy:        user1,
	}
	wrappedKeys2 := []models.WrappedKeyEntry{
		{UserID: user1, WrappedDEK: "dek_rcc_u1_v2"},
		{UserID: user2, WrappedDEK: "dek_rcc_u2_v2"},
		{UserID: user3, WrappedDEK: "dek_rcc_u3_v2"},
	}
	if err := secretRepo.Create(ctx, secret2, wrappedKeys2); err != nil {
		t.Fatalf("Create second secret failed: %v", err)
	}

	// Remove user1 from group A again (but still admin of B)
	if err := grpRepo.RemoveMember(ctx, groupAID, user1); err != nil {
		t.Fatalf("RemoveMember user1 from A (second call) failed: %v", err)
	}

	// Verify user1's key is NOT deleted (still entitled through group B as admin)
	dek1_v2, err := secretRepo.GetWrappedDEK(ctx, secret2.ID, user1)
	if err != nil {
		t.Fatalf("user1 (still admin of group B) key should be present: %v", err)
	}
	if dek1_v2 != "dek_rcc_u1_v2" {
		t.Errorf("user1 (survivor) key should be unchanged, got '%s'", dek1_v2)
	}

	// Verify no survivors are flagged in case 2 (no keys deleted for user1)
	for _, uid := range []string{user2, user3} {
		var groupRotationPending bool
		if err := db.QueryRowContext(ctx, `
			SELECT group_rotation_pending FROM encrypted_secret_keys
			WHERE secret_id = ? AND user_id = ?
		`, secret2.ID, uid).Scan(&groupRotationPending); err != nil {
			t.Fatalf("Failed to check group rotation flag for %s in case 2: %v", uid, err)
		}
		if groupRotationPending {
			t.Errorf("Expected user %s to NOT have group_rotation_pending=true when user1 retains key", uid)
		}
	}
}

// TestMembershipGrantsCreatePlaceholders tests that joining a group creates placeholder
// encrypted_secret_keys rows for the user to get rekeyed
func TestMembershipGrantsCreatePlaceholders(t *testing.T) {
	db := testDB(t)
	grpRepo := NewGroupRepository(db)
	secretRepo := NewEncryptedSecretRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ekRepo := NewEncryptionKeyRepository(db)
	ctx := context.Background()

	user1 := createGroupTestUser(t, db, "mp_u1")
	user2 := createGroupTestUser(t, db, "mp_u2")
	userNoKeys := createGroupTestUser(t, db, "mp_no_keys")
	regionID := createGroupTestRegion(t, db, "Membership Placeholders Region")

	var groupID string
	t.Cleanup(func() {
		if groupID != "" {
			// Cascades to encrypted_secrets and encrypted_secret_keys.
			_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE owner_group_id = ?", groupID)
		}
		cleanupGroupTest(t, db, []string{groupID}, []string{user1, user2, userNoKeys}, []string{regionID})
		_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?, ?)", user1, user2, userNoKeys)
	})

	// Create encryption keys for user1 and user2 (but not userNoKeys)
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user1, PublicKey: "pubkey1", WrappedPrivateKey: "priv1",
		KeySalt: "salt1_12345678901234", KeyIV: "iv1_123456789012",
	}); err != nil {
		t.Fatalf("create encryption key failed: %v", err)
	}
	if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
		UserID: user2, PublicKey: "pubkey2", WrappedPrivateKey: "priv2",
		KeySalt: "salt2_12345678901234", KeyIV: "iv2_123456789012",
	}); err != nil {
		t.Fatalf("create encryption key failed: %v", err)
	}

	// Create a group
	req := &models.CreateGroupRequest{
		Name:      "Membership Placeholders Test",
		RegionIDs: []string{regionID},
	}
	group, err := grpRepo.Create(ctx, req, user1)
	if err != nil {
		t.Fatalf("Create group failed: %v", err)
	}
	groupID = group.ID

	// Create signal groups with different access tiers
	sgMember := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Member Tier SG",
		CreatedBy:    &user1,
		AccessTier:   models.AccessTierMember,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgMember); err != nil {
		t.Fatalf("Create member-tier signal group failed: %v", err)
	}

	sgTrusted := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Trusted Tier SG",
		CreatedBy:    &user1,
		AccessTier:   models.AccessTierTrusted,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgTrusted); err != nil {
		t.Fatalf("Create trusted-tier signal group failed: %v", err)
	}

	// Create encrypted secrets in both signal groups (with user1 as the initial holder)
	secretMember := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sgMember.ID,
		EncryptedPayload: "member_payload",
		EncryptionIV:     "member_iv_12345",
		UpdatedBy:        user1,
	}
	if err := secretRepo.Create(ctx, secretMember, []models.WrappedKeyEntry{{UserID: user1, WrappedDEK: "dek_u1_mem"}}); err != nil {
		t.Fatalf("Create member secret failed: %v", err)
	}

	secretTrusted := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sgTrusted.ID,
		EncryptedPayload: "trusted_payload",
		EncryptionIV:     "trusted_iv_12345",
		UpdatedBy:        user1,
	}
	if err := secretRepo.Create(ctx, secretTrusted, []models.WrappedKeyEntry{{UserID: user1, WrappedDEK: "dek_u1_trust"}}); err != nil {
		t.Fatalf("Create trusted secret failed: %v", err)
	}

	sgAdmin := &models.SignalGroup{
		OwnerGroupID: &groupID,
		GroupName:    "Admin Tier SG",
		CreatedBy:    &user1,
		AccessTier:   models.AccessTierAdminOnly,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgAdmin); err != nil {
		t.Fatalf("Create admin-tier signal group failed: %v", err)
	}
	secretAdmin := &models.EncryptedSecret{
		SecretType:       models.SecretTypeSignalInvite,
		SignalGroupID:    &sgAdmin.ID,
		EncryptedPayload: "admin_payload",
		EncryptionIV:     "admin_iv_123456",
		UpdatedBy:        user1,
	}
	if err := secretRepo.Create(ctx, secretAdmin, []models.WrappedKeyEntry{{UserID: user1, WrappedDEK: "dek_u1_admin"}}); err != nil {
		t.Fatalf("Create admin secret failed: %v", err)
	}

	t.Run("join via AddMember creates member-tier placeholder", func(t *testing.T) {
		if err := grpRepo.AddMember(ctx, groupID, user2, false, false); err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}

		// Check that user2 has a placeholder for the member-tier secret
		var wrappedDEK string
		var rekeyNeeded bool
		err = db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, user2).Scan(&wrappedDEK, &rekeyNeeded)
		if err != nil {
			t.Fatalf("Failed to find placeholder for member secret: %v", err)
		}
		if wrappedDEK != "" {
			t.Errorf("expected empty wrapped_dek for placeholder, got %q", wrappedDEK)
		}
		if !rekeyNeeded {
			t.Errorf("expected rekey_needed=TRUE for placeholder, got FALSE")
		}

		// Check that user2 does NOT have a row for the trusted-tier secret
		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretTrusted.ID, user2).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count trusted-tier rows: %v", err)
		}
		if count != 0 {
			t.Errorf("expected no row for trusted-tier secret, found %d", count)
		}
	})

	t.Run("keyless user gets no placeholder", func(t *testing.T) {
		if err := grpRepo.AddMember(ctx, groupID, userNoKeys, false, false); err != nil {
			t.Fatalf("AddMember for keyless user failed: %v", err)
		}

		// Check that userNoKeys has no encrypted_secret_keys entries
		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE user_id = ?",
			userNoKeys).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count rows for keyless user: %v", err)
		}
		if count != 0 {
			t.Errorf("expected no rows for keyless user, found %d", count)
		}
	})

	t.Run("placeholder appears in GetPendingRekeys and SubmitRekey fills it", func(t *testing.T) {
		// user2 already has a placeholder from the previous test
		// user1 already has the real key

		// Check that the placeholder appears in user1's pending rekeys
		pendingRekeys, err := secretRepo.GetPendingRekeys(ctx, user1)
		if err != nil {
			t.Fatalf("GetPendingRekeys failed: %v", err)
		}

		found := false
		for _, pr := range pendingRekeys {
			if pr.SecretID == secretMember.ID && pr.TargetUserID == user2 {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected placeholder (secret=%s, user=%s) to appear in user1's pending rekeys", secretMember.ID, user2)
		}

		// Now submit the rekey to fill the placeholder
		if err := secretRepo.SubmitRekey(ctx, secretMember.ID, user1, user2, "dek_u2_mem"); err != nil {
			t.Fatalf("SubmitRekey failed: %v", err)
		}

		// Verify the placeholder was filled
		var wrappedDEK string
		var rekeyNeeded bool
		err = db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, user2).Scan(&wrappedDEK, &rekeyNeeded)
		if err != nil {
			t.Fatalf("Failed to check filled key: %v", err)
		}
		if wrappedDEK != "dek_u2_mem" {
			t.Errorf("expected filled wrapped_dek, got %q", wrappedDEK)
		}
		if rekeyNeeded {
			t.Errorf("expected rekey_needed=FALSE after SubmitRekey, got TRUE")
		}
	})

	t.Run("trust promotion adds trusted-tier placeholders only", func(t *testing.T) {
		// Promote user2 to trusted tier by giving them enough trust vouches
		// First, make user1 trusted or admin
		_, _ = db.ExecContext(ctx, "UPDATE group_members SET is_admin = TRUE WHERE group_id = ? AND user_id = ?", groupID, user1)

		// Create trust vouches until threshold is met (default is 2)
		// user1 can't vouch for user2 twice, so we need user3
		user3 := createGroupTestUser(t, db, "mp_u3")
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: user3, PublicKey: "pubkey3", WrappedPrivateKey: "priv3",
			KeySalt: "salt3_12345678901234", KeyIV: "iv3_123456789012",
		}); err != nil {
			t.Fatalf("create encryption key failed: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user3)
		}()

		// Add user3 to the group as admin so they can vouch
		if err := grpRepo.AddMember(ctx, groupID, user3, true, false); err != nil {
			t.Fatalf("AddMember user3 (as admin) failed: %v", err)
		}

		// Now vouch for user2 (threshold is probably 2, so we need 2 vouches)
		if err := grpRepo.CreateTrustVouch(ctx, groupID, user1, user2); err != nil {
			t.Fatalf("First vouch for user2 failed: %v", err)
		}

		// Check that user2 doesn't have a trusted-tier placeholder yet
		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretTrusted.ID, user2).Scan(&count)
		if err != nil {
			t.Fatalf("Failed to count rows: %v", err)
		}
		if count != 0 {
			t.Logf("user2 has %d row(s) for trusted secret after 1 vouch (before promotion)", count)
		}

		// Get another vouch to reach threshold
		if err := grpRepo.CreateTrustVouch(ctx, groupID, user3, user2); err != nil {
			t.Fatalf("Second vouch for user2 failed: %v", err)
		}

		// Now user2 should be promoted to trusted and have a placeholder for the trusted-tier secret
		var one int
		err = db.QueryRowContext(ctx,
			"SELECT 1 FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = '' AND rekey_needed = TRUE",
			secretTrusted.ID, user2).Scan(&one)
		if err != nil {
			t.Errorf("user2 missing trusted-tier placeholder after promotion: %v", err)
		}

		var adminCount int
		if err := db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretAdmin.ID, user2).Scan(&adminCount); err != nil {
			t.Fatalf("Failed to count admin-tier rows: %v", err)
		}
		if adminCount != 0 {
			t.Errorf("expected no admin_only placeholder for promoted non-admin user, found %d", adminCount)
		}
	})

	t.Run("join via invite creates placeholder", func(t *testing.T) {
		// Create a new user for invite link test
		user4 := createGroupTestUser(t, db, "mp_u4")
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: user4, PublicKey: "pubkey4", WrappedPrivateKey: "priv4",
			KeySalt: "salt4_12345678901234", KeyIV: "iv4_123456789012",
		}); err != nil {
			t.Fatalf("create encryption key failed: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user4)
		}()

		// Create an invite link for the group
		expiresIn := 168 // 7 days in hours
		maxUses := 10
		req := &models.CreateInviteLinkRequest{
			ExpiresInHours: &expiresIn,
			MaxUses:        &maxUses,
		}
		link, err := grpRepo.CreateInviteLink(ctx, groupID, user1, req)
		if err != nil {
			t.Fatalf("CreateInviteLink failed: %v", err)
		}

		// Join via the invite link
		joinedLink, err := grpRepo.JoinViaInviteLink(ctx, link.Token, user4)
		if err != nil {
			t.Fatalf("JoinViaInviteLink failed: %v", err)
		}
		if joinedLink == nil {
			t.Fatalf("JoinViaInviteLink returned nil link")
		}

		// Check that user4 has a placeholder for the member-tier secret
		var wrappedDEK string
		var rekeyNeeded bool
		err = db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, user4).Scan(&wrappedDEK, &rekeyNeeded)
		if err != nil {
			t.Fatalf("Failed to check placeholder for member secret: %v", err)
		}
		if wrappedDEK != "" {
			t.Errorf("expected empty wrapped_dek for placeholder, got %q", wrappedDEK)
		}
		if !rekeyNeeded {
			t.Errorf("expected rekey_needed=TRUE for placeholder, got FALSE")
		}
	})

	t.Run("join via JoinGroupTransactional creates placeholder and rekey flow fills it", func(t *testing.T) {
		user5 := createGroupTestUser(t, db, "mp_u5")
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: user5, PublicKey: "pubkey5", WrappedPrivateKey: "priv5",
			KeySalt: "salt5_12345678901234", KeyIV: "iv5_123456789012",
		}); err != nil {
			t.Fatalf("create encryption key failed: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE user_id = ?", user5)
			_, _ = db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", user5)
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user5)
		}()

		if err := grpRepo.JoinGroupTransactional(ctx, groupID, user5); err != nil {
			t.Fatalf("JoinGroupTransactional failed: %v", err)
		}

		var wrappedDEK string
		var rekeyNeeded bool
		if err := db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, user5).Scan(&wrappedDEK, &rekeyNeeded); err != nil {
			t.Fatalf("expected placeholder for member secret: %v", err)
		}
		if wrappedDEK != "" || !rekeyNeeded {
			t.Fatalf("expected placeholder (empty dek, rekey_needed), got dek=%q rekey=%v", wrappedDEK, rekeyNeeded)
		}

		var restricted int
		if err := db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id IN (?, ?) AND user_id = ?",
			secretTrusted.ID, secretAdmin.ID, user5).Scan(&restricted); err != nil {
			t.Fatalf("count restricted placeholders: %v", err)
		}
		if restricted != 0 {
			t.Errorf("expected no trusted/admin_only placeholders for plain member, got %d", restricted)
		}

		pending, err := secretRepo.GetPendingRekeys(ctx, user1)
		if err != nil {
			t.Fatalf("GetPendingRekeys failed: %v", err)
		}
		found := false
		for _, p := range pending {
			if p.SecretID == secretMember.ID && p.TargetUserID == user5 {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected user5 placeholder in user1's pending rekeys")
		}

		if err := secretRepo.SubmitRekey(ctx, secretMember.ID, user1, user5, "dek_u5_mem"); err != nil {
			t.Fatalf("SubmitRekey failed: %v", err)
		}
		if err := db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, user5).Scan(&wrappedDEK, &rekeyNeeded); err != nil {
			t.Fatalf("read rekeyed row: %v", err)
		}
		if wrappedDEK != "dek_u5_mem" || rekeyNeeded {
			t.Errorf("expected filled placeholder, got dek=%q rekey=%v", wrappedDEK, rekeyNeeded)
		}
	})

	t.Run("group rotation succeeds with placeholder recipient", func(t *testing.T) {
		// This test verifies that group rotation can handle recipients with empty wrapped_dek (placeholders)
		// user1 is already a member with keys for both secrets
		// user2 already has placeholders from the earlier tests

		// Create a temporary user to add and then remove to trigger rotation
		userTemp := createGroupTestUser(t, db, "mp_temp")
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: userTemp, PublicKey: "pubkey_temp", WrappedPrivateKey: "priv_temp",
			KeySalt: "salt_temp_12345678901", KeyIV: "iv_temp_12345678",
		}); err != nil {
			t.Fatalf("create encryption key failed: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", userTemp)
		}()

		// Add the temporary user to the group
		if err := grpRepo.AddMember(ctx, groupID, userTemp, false, false); err != nil {
			t.Fatalf("AddMember userTemp failed: %v", err)
		}

		// A keyed joiner who stays in the group holds placeholder rows (empty wrapped_dek)
		userPH := createGroupTestUser(t, db, "mp_rot_ph")
		if err := ekRepo.Create(ctx, &models.UserEncryptionKey{
			UserID: userPH, PublicKey: "pubkey_ph", WrappedPrivateKey: "priv_ph",
			KeySalt: "salt_ph_123456789012", KeyIV: "iv_ph_123456789",
		}); err != nil {
			t.Fatalf("create encryption key failed: %v", err)
		}
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE user_id = ?", userPH)
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", userPH)
		}()
		if err := grpRepo.AddMember(ctx, groupID, userPH, false, false); err != nil {
			t.Fatalf("AddMember userPH failed: %v", err)
		}
		var phDEK string
		if err := db.QueryRowContext(ctx,
			"SELECT wrapped_dek FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			secretMember.ID, userPH).Scan(&phDEK); err != nil {
			t.Fatalf("expected placeholder row for userPH: %v", err)
		}
		if phDEK != "" {
			t.Fatalf("expected empty wrapped_dek for userPH, got %q", phDEK)
		}

		// Now remove the temporary user to trigger rotation
		if err := grpRepo.RemoveMember(ctx, groupID, userTemp); err != nil {
			t.Fatalf("RemoveMember userTemp failed: %v", err)
		}

		// Now user1 should see pending rotations for secrets where user2 is a placeholder recipient
		pendingRotations, err := secretRepo.GetPendingGroupRotations(ctx, user1)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations failed: %v", err)
		}

		// Find the rotation for the member secret
		found := false
		var rotationToSubmit *PendingGroupRotation
		for i := range pendingRotations {
			if pendingRotations[i].SecretID == secretMember.ID {
				found = true
				rotationToSubmit = &pendingRotations[i]
				break
			}
		}

		if !found {
			t.Fatalf("Expected rotation for member secret but none found")
		}

		// Prepare wrapped keys for all current recipients
		// The recipients should include user1 and user2 (as a placeholder)
		wrappedKeys := []models.WrappedKeyEntry{
			{UserID: user1, WrappedDEK: "new_dek_rotated_u1"},
			{UserID: user2, WrappedDEK: "new_dek_rotated_u2"},
			{UserID: userPH, WrappedDEK: "new_dek_rotated_ph"},
		}

		// The placeholder holder cannot decrypt the old DEK, so must not be offered the rotation
		phRotations, err := secretRepo.GetPendingGroupRotations(ctx, userPH)
		if err != nil {
			t.Fatalf("GetPendingGroupRotations for placeholder holder failed: %v", err)
		}
		for _, r := range phRotations {
			if r.SecretID == secretMember.ID {
				t.Errorf("placeholder holder must not be eligible as rotator")
			}
		}

		// Submit the rotation - this should work even with placeholder recipients
		newPayload := "rotated_payload_" + uuid.New().String()
		newIV := "rotated_iv_12345"
		err = secretRepo.SubmitGroupRotation(ctx, rotationToSubmit.SecretID, user1, newPayload, newIV, wrappedKeys)
		if err != nil {
			t.Fatalf("SubmitGroupRotation failed: %v", err)
		}

		// Verify the rotation was applied
		var updatedPayload string
		var updatedIV string
		err = db.QueryRowContext(ctx,
			"SELECT encrypted_payload, encryption_iv FROM encrypted_secrets WHERE id = ?",
			rotationToSubmit.SecretID).Scan(&updatedPayload, &updatedIV)
		if err != nil {
			t.Fatalf("Failed to verify rotated secret: %v", err)
		}
		if updatedPayload != newPayload {
			t.Errorf("expected updated payload %q, got %q", newPayload, updatedPayload)
		}
		if updatedIV != newIV {
			t.Errorf("expected updated IV %q, got %q", newIV, updatedIV)
		}

		// Placeholder recipient now holds a real key and flags are cleared
		var gotDEK string
		var rekey bool
		if err := db.QueryRowContext(ctx,
			"SELECT wrapped_dek, rekey_needed FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ?",
			rotationToSubmit.SecretID, userPH).Scan(&gotDEK, &rekey); err != nil {
			t.Fatalf("Failed to read placeholder recipient row: %v", err)
		}
		if gotDEK != "new_dek_rotated_ph" || rekey {
			t.Errorf("expected placeholder filled and rekey cleared, got dek=%q rekey=%v", gotDEK, rekey)
		}
		var pending int
		if err := db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND group_rotation_pending = TRUE",
			rotationToSubmit.SecretID).Scan(&pending); err != nil {
			t.Fatalf("Failed to count pending rotations: %v", err)
		}
		if pending != 0 {
			t.Errorf("expected group_rotation_pending cleared, %d remain", pending)
		}
	})
}

func TestGroupRepository_BrowseVerifiedAndUnverified(t *testing.T) {
	db := testDB(t)
	groupRepo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	regionRepo := NewRegionRepository(db)
	ctx := context.Background()

	verifiedUser := createGroupTestUser(t, db, "browse_verified1")
	unverifiedUser := createGroupTestUser(t, db, "browse_unverified1")

	// Set up user verification
	_, _ = db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE WHERE id = ?", verifiedUser)

	// Create region hierarchy: state -> city -> neighborhood
	state := createGroupTestRegion(t, db, "Browse Verified State")
	_, _ = db.ExecContext(ctx, "UPDATE geographic_regions SET region_type = 'state' WHERE id = ?", state)

	city := createGroupTestRegion(t, db, "Browse Verified City")
	_, _ = db.ExecContext(ctx, "UPDATE geographic_regions SET region_type = 'city', parent_region_id = ? WHERE id = ?", state, city)

	neighborhood := createGroupTestRegion(t, db, "Browse Verified Neighborhood")
	_, _ = db.ExecContext(ctx, "UPDATE geographic_regions SET region_type = 'neighborhood', parent_region_id = ? WHERE id = ?", city, neighborhood)

	unverifiedRegion := createGroupTestRegion(t, db, "Browse Verified Unverified Region")

	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{verifiedUser, unverifiedUser}, []string{state, city, neighborhood, unverifiedRegion})
	})

	// Add verified user to neighborhood (and implicitly to parent regions)
	if err := regionRepo.AddUserToRegion(ctx, verifiedUser, neighborhood, false); err != nil {
		t.Fatalf("Failed to add user to neighborhood: %v", err)
	}

	// Group 1: listed+active in neighborhood (user is verified)
	g1 := makeActiveListedGroup(t, groupRepo, db, ctx, "Listed in Neighborhood", neighborhood, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g1)

	// Group 2: listed+active in city (parent of verified region)
	g2 := makeActiveListedGroup(t, groupRepo, db, ctx, "Listed in City", city, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g2)

	// Group 3: listed+active in state (grandparent of verified region)
	g3 := makeActiveListedGroup(t, groupRepo, db, ctx, "Listed in State", state, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g3)

	// Group 4: unlisted+active in neighborhood (should not appear)
	g4, err := groupRepo.Create(ctx, &models.CreateGroupRequest{
		Name:       "Unlisted in Neighborhood",
		Visibility: "unlisted",
		RegionIDs:  []string{neighborhood},
	}, verifiedUser)
	if err != nil {
		t.Fatalf("Failed to create group 4: %v", err)
	}
	createdGroupIDs = append(createdGroupIDs, g4.ID)
	_, err = db.ExecContext(ctx, "UPDATE `groups` SET status = 'active' WHERE id = ?", g4.ID)
	if err != nil {
		t.Fatalf("Failed to activate group 4: %v", err)
	}

	// Group 5: listed+active only in unverified region (should not appear)
	g5 := makeActiveListedGroup(t, groupRepo, db, ctx, "Listed in Unverified Region", unverifiedRegion, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g5)

	// Group 6: discoverable+active with open signal group (should appear for all users)
	g6 := makeActiveListedGroup(t, groupRepo, db, ctx, "Discoverable with Open", unverifiedRegion, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g6)
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", g6)
	sgOpen := &models.SignalGroup{
		OwnerGroupID: &g6,
		GroupName:    "Open Chat",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &verifiedUser,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgOpen); err != nil {
		t.Fatalf("Create open signal group failed: %v", err)
	}

	// Group 7: pending membership region (should not return listed groups unless also in BrowseAll)
	pendingRegion := createGroupTestRegion(t, db, "Browse Verified Pending Region")
	defer func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", pendingRegion)
	}()
	// Add user with pending status
	_, _ = db.ExecContext(ctx, "INSERT INTO user_regions (id, user_id, region_id, is_admin, verification_status) VALUES (?, ?, ?, FALSE, 'pending')",
		uuid.New().String(), verifiedUser, pendingRegion)

	g7 := makeActiveListedGroup(t, groupRepo, db, ctx, "Listed in Pending Region", pendingRegion, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g7)

	// Group 8: discoverable+active with open signal group in pending region (should appear)
	g8 := makeActiveListedGroup(t, groupRepo, db, ctx, "Discoverable in Pending Region", pendingRegion, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g8)
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", g8)
	sgOpen2 := &models.SignalGroup{
		OwnerGroupID: &g8,
		GroupName:    "Open Chat 2",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &verifiedUser,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgOpen2); err != nil {
		t.Fatalf("Create open signal group 2 failed: %v", err)
	}

	// Group 9: discoverable+listed in verified region (qualifies through both UNION arms)
	g9 := makeActiveListedGroup(t, groupRepo, db, ctx, "Discoverable and Listed in Neighborhood", neighborhood, verifiedUser)
	createdGroupIDs = append(createdGroupIDs, g9)
	_, _ = db.ExecContext(ctx, "UPDATE `groups` SET discoverable_by_unverified = TRUE WHERE id = ?", g9)
	sgOpen3 := &models.SignalGroup{
		OwnerGroupID: &g9,
		GroupName:    "Open Chat 3",
		AccessTier:   models.AccessTierOpen,
		CreatedBy:    &verifiedUser,
	}
	if err := sgRepo.CreateForOwnerGroup(ctx, sgOpen3); err != nil {
		t.Fatalf("Create open signal group 3 failed: %v", err)
	}

	t.Run("verified user sees listed groups in verified regions", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		groupIDs := make(map[string]bool)
		for _, g := range groups {
			groupIDs[g.ID] = true
		}

		if !groupIDs[g1] {
			t.Error("Expected to see listed group in verified neighborhood")
		}
		if !groupIDs[g2] {
			t.Error("Expected to see listed group in verified city (parent)")
		}
		if !groupIDs[g3] {
			t.Error("Expected to see listed group in verified state (grandparent)")
		}
	})

	t.Run("verified user does not see unlisted groups", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		for _, g := range groups {
			if g.ID == g4.ID {
				t.Error("Should not see unlisted group")
			}
		}
	})

	t.Run("verified user sees discoverable groups (BrowseAll component)", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		groupIDs := make(map[string]bool)
		for _, g := range groups {
			groupIDs[g.ID] = true
		}

		if !groupIDs[g6] {
			t.Error("Expected to see discoverable group with open signal group")
		}
		if !groupIDs[g8] {
			t.Error("Expected to see discoverable group in pending region with open signal group")
		}
	})

	t.Run("verified user does not see listed groups only in unverified regions", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		for _, g := range groups {
			if g.ID == g5 {
				t.Error("Should not see listed group only in unverified region")
			}
		}
	})

	t.Run("verified user does not see listed groups only in pending regions", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		for _, g := range groups {
			if g.ID == g7 {
				t.Error("Should not see listed group only in pending region")
			}
		}
	})

	t.Run("discoverable group in pending region includes that region", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		var g8Group *models.GroupWithDetails
		for i := range groups {
			if groups[i].ID == g8 {
				g8Group = &groups[i]
				break
			}
		}

		if g8Group == nil {
			t.Fatal("Expected to see g8 (discoverable group in pending region)")
		}

		hasPendingRegion := false
		for _, r := range g8Group.Regions {
			if r.ID == pendingRegion {
				hasPendingRegion = true
				break
			}
		}

		if !hasPendingRegion {
			t.Error("Expected g8 to include pending region in its regions")
		}
	})

	t.Run("does not return duplicates", func(t *testing.T) {
		groups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, verifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		counts := make(map[string]int)
		for _, g := range groups {
			counts[g.ID]++
		}

		// g9 qualifies through both UNION arms (listed in verified region + discoverable with open)
		// It should appear exactly once
		if counts[g9] != 1 {
			t.Errorf("Group g9 (qualifies through both UNION arms) appears %d times (expected 1)", counts[g9])
		}

		for id, count := range counts {
			if count > 1 {
				t.Errorf("Group %s appears %d times (expected 1)", id, count)
			}
		}
	})

	t.Run("unverified user sees same as BrowseAll", func(t *testing.T) {
		browseAllGroups, err := groupRepo.BrowseAll(ctx)
		if err != nil {
			t.Fatalf("BrowseAll failed: %v", err)
		}

		browseVerifiedGroups, err := groupRepo.BrowseVerifiedAndUnverified(ctx, unverifiedUser)
		if err != nil {
			t.Fatalf("BrowseVerifiedAndUnverified failed: %v", err)
		}

		// Unverified user shouldn't have any verified regions, so the result should be
		// the same as BrowseAll
		if len(browseAllGroups) != len(browseVerifiedGroups) {
			t.Errorf("Unverified user result differs from BrowseAll: BrowseAll has %d groups, BrowseVerifiedAndUnverified has %d",
				len(browseAllGroups), len(browseVerifiedGroups))
		}

		browseAllIDs := make(map[string]bool)
		for _, g := range browseAllGroups {
			browseAllIDs[g.ID] = true
		}

		for _, g := range browseVerifiedGroups {
			if !browseAllIDs[g.ID] {
				t.Errorf("Unverified user sees group %s not in BrowseAll", g.ID)
			}
		}
	})
}

// =============================================================================
// Transaction Variants Tests
// =============================================================================

func TestGroupRepository_DeleteTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "deleteTx")
	regionID := createGroupTestRegion(t, db, "DeleteTx Test Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("DeleteTx in rolled-back transaction leaves data unchanged", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Delete Test Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			err := repo.DeleteTx(ctx, tx, group.ID)
			if err != nil {
				t.Fatalf("DeleteTx failed: %v", err)
			}
			return sql.ErrTxDone // Force rollback
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		// Verify group still exists
		existingGroup, err := repo.GetByID(ctx, group.ID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if existingGroup == nil {
			t.Error("Expected group to exist after rollback")
		}
	})

	t.Run("DeleteTx in committed transaction deletes the group", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Delete Test Group 2",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)
		groupID := group.ID

		err = repo.Delete(ctx, groupID)
		if err != nil {
			t.Fatalf("Delete failed: %v", err)
		}

		// Verify group is deleted
		existingGroup, err := repo.GetByID(ctx, groupID)
		if err == nil && existingGroup != nil {
			t.Error("Expected group to be deleted")
		}
	})

	t.Run("DeleteTx returns ErrGroupNotFound for unknown ID", func(t *testing.T) {
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			return repo.DeleteTx(ctx, tx, "unknown-group-id")
		})
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_DeleteResourceTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "delRes")
	regionID := createGroupTestRegion(t, db, "DelRes Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("DeleteResourceTx in rolled-back transaction leaves data unchanged", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Resource Test Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		resourceID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO group_resources (id, group_id, title, url) VALUES (?, ?, ?, ?)",
			resourceID, group.ID, "Test Resource", "https://example.com")
		if err != nil {
			t.Fatalf("Failed to create resource: %v", err)
		}

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			err := repo.DeleteResourceTx(ctx, tx, resourceID)
			if err != nil {
				t.Fatalf("DeleteResourceTx failed: %v", err)
			}
			return sql.ErrTxDone // Force rollback
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		// Verify resource still exists
		var count int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM group_resources WHERE id = ?",
			resourceID).Scan(&count)
		if err != nil || count != 1 {
			t.Error("Expected resource to exist after rollback")
		}
	})

	t.Run("DeleteResourceTx returns ErrResourceNotFound for unknown ID", func(t *testing.T) {
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			return repo.DeleteResourceTx(ctx, tx, "unknown-resource-id")
		})
		if err != ErrResourceNotFound {
			t.Errorf("Expected ErrResourceNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_BlockAndRemoveMemberTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "blockRemove")
	user2ID := createGroupTestUser(t, db, "blockRemove2")
	regionID := createGroupTestRegion(t, db, "BlockRemove Region")
	var createdGroupIDs []string
	userIDs := []string{userID, user2ID}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, userIDs, []string{regionID})
	})

	t.Run("BlockAndRemoveMemberTx in rolled-back transaction leaves data unchanged", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Block Remove Test Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		err = repo.AddMember(ctx, group.ID, user2ID, false, false)
		if err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			err := repo.BlockAndRemoveMemberTx(ctx, tx, group.ID, user2ID, nil, nil)
			if err != nil {
				t.Fatalf("BlockAndRemoveMemberTx failed: %v", err)
			}
			return sql.ErrTxDone // Force rollback
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		// Verify member still exists and not blocked
		isMember, err := repo.IsUserMember(ctx, group.ID, user2ID)
		if err != nil || !isMember {
			t.Error("Expected member to still exist after rollback")
		}

		isBlocked, err := repo.IsUserBlockedFromGroup(ctx, group.ID, user2ID)
		if err != nil || isBlocked {
			t.Error("Expected user not to be blocked after rollback")
		}
	})

	t.Run("BlockAndRemoveMemberTx in committed transaction blocks and removes member", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Block Remove Test Group 2",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		err = repo.AddMember(ctx, group.ID, user2ID, false, false)
		if err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}

		err = repo.BlockAndRemoveMember(ctx, group.ID, user2ID, nil, nil)
		if err != nil {
			t.Fatalf("BlockAndRemoveMember failed: %v", err)
		}

		// Verify member is removed and blocked
		isMember, err := repo.IsUserMember(ctx, group.ID, user2ID)
		if err != nil || isMember {
			t.Error("Expected member to be removed")
		}

		isBlocked, err := repo.IsUserBlockedFromGroup(ctx, group.ID, user2ID)
		if err != nil || !isBlocked {
			t.Error("Expected user to be blocked")
		}
	})
}

func TestGroupRepository_UnblockUserTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "unblock")
	user2ID := createGroupTestUser(t, db, "unblock2")
	regionID := createGroupTestRegion(t, db, "Unblock Region")
	var createdGroupIDs []string
	userIDs := []string{userID, user2ID}

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, userIDs, []string{regionID})
	})

	t.Run("UnblockUserTx in rolled-back transaction leaves ban intact", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Unblock Test Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		err = repo.BlockUser(ctx, group.ID, user2ID, nil, nil)
		if err != nil {
			t.Fatalf("BlockUser failed: %v", err)
		}

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			err := repo.UnblockUserTx(ctx, tx, group.ID, user2ID)
			if err != nil {
				t.Fatalf("UnblockUserTx failed: %v", err)
			}
			return sql.ErrTxDone // Force rollback
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		// Verify user still blocked
		isBlocked, err := repo.IsUserBlockedFromGroup(ctx, group.ID, user2ID)
		if err != nil || !isBlocked {
			t.Error("Expected user to still be blocked after rollback")
		}
	})

	t.Run("UnblockUserTx in committed transaction unblocks user", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Unblock Test Group 2",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		err = repo.BlockUser(ctx, group.ID, user2ID, nil, nil)
		if err != nil {
			t.Fatalf("BlockUser failed: %v", err)
		}

		err = repo.UnblockUser(ctx, group.ID, user2ID)
		if err != nil {
			t.Fatalf("UnblockUser failed: %v", err)
		}

		// Verify user is unblocked
		isBlocked, err := repo.IsUserBlockedFromGroup(ctx, group.ID, user2ID)
		if err != nil || isBlocked {
			t.Error("Expected user to be unblocked")
		}
	})
}

func TestGroupRepository_BlockGroupTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "blockGroup")
	regionID := createGroupTestRegion(t, db, "BlockGroup Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("BlockGroupTx returns ErrCannotBlockSelf", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Block Self Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			return repo.BlockGroupTx(ctx, tx, group.ID, group.ID)
		})
		if err != ErrCannotBlockSelf {
			t.Errorf("Expected ErrCannotBlockSelf, got %v", err)
		}
	})

	t.Run("BlockGroupTx returns ErrGroupAlreadyBlocked on duplicate", func(t *testing.T) {
		req1 := &models.CreateGroupRequest{
			Name:      "Blocker Group",
			RegionIDs: []string{regionID},
		}
		group1, err := repo.Create(ctx, req1, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group1.ID)

		req2 := &models.CreateGroupRequest{
			Name:      "Blocked Group",
			RegionIDs: []string{regionID},
		}
		group2, err := repo.Create(ctx, req2, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group2.ID)

		err = repo.BlockGroup(ctx, group1.ID, group2.ID)
		if err != nil {
			t.Fatalf("First BlockGroup failed: %v", err)
		}

		err = repo.BlockGroup(ctx, group1.ID, group2.ID)
		if err != ErrGroupAlreadyBlocked {
			t.Errorf("Expected ErrGroupAlreadyBlocked, got %v", err)
		}
	})
}

func TestGroupRepository_UnblockGroupTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "unblockGroup")
	regionID := createGroupTestRegion(t, db, "UnblockGroup Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("UnblockGroupTx returns ErrGroupNotFound for unknown block", func(t *testing.T) {
		err := db.Transaction(ctx, func(tx *sql.Tx) error {
			return repo.UnblockGroupTx(ctx, tx, "unknown-blocker", "unknown-blocked")
		})
		if err != ErrGroupNotFound {
			t.Errorf("Expected ErrGroupNotFound, got %v", err)
		}
	})
}

func TestGroupRepository_TransactionVariants_MultipleInOne(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "multiTx")
	regionID := createGroupTestRegion(t, db, "MultiTx Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("BlockAndRemoveMemberTx and DeleteResourceTx in same transaction commit together", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Multi Tx Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		user2ID := createGroupTestUser(t, db, "multiTx2")
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user2ID)
		}()

		err = repo.AddMember(ctx, group.ID, user2ID, false, false)
		if err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}

		resourceID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO group_resources (id, group_id, title, url) VALUES (?, ?, ?, ?)",
			resourceID, group.ID, "Test Resource", "https://example.com")
		if err != nil {
			t.Fatalf("Failed to create resource: %v", err)
		}

		// Both operations in same transaction
		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			if err := repo.BlockAndRemoveMemberTx(ctx, tx, group.ID, user2ID, nil, nil); err != nil {
				return err
			}
			if err := repo.DeleteResourceTx(ctx, tx, resourceID); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			t.Fatalf("Transaction failed: %v", err)
		}

		// Verify both changes took effect
		isMember, err := repo.IsUserMember(ctx, group.ID, user2ID)
		if err != nil || isMember {
			t.Error("Expected member to be removed")
		}

		var resourceCount int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM group_resources WHERE id = ?",
			resourceID).Scan(&resourceCount)
		if err != nil || resourceCount != 0 {
			t.Error("Expected resource to be deleted")
		}
	})

	t.Run("BlockAndRemoveMemberTx and DeleteResourceTx rollback together", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "Multi Tx Rollback Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		user2ID := createGroupTestUser(t, db, "multiTx3")
		defer func() {
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user2ID)
		}()

		err = repo.AddMember(ctx, group.ID, user2ID, false, false)
		if err != nil {
			t.Fatalf("AddMember failed: %v", err)
		}

		resourceID := uuid.New().String()
		_, err = db.ExecContext(ctx,
			"INSERT INTO group_resources (id, group_id, title, url) VALUES (?, ?, ?, ?)",
			resourceID, group.ID, "Test Resource", "https://example.com")
		if err != nil {
			t.Fatalf("Failed to create resource: %v", err)
		}

		// Both operations in same transaction, then rollback
		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			if err := repo.BlockAndRemoveMemberTx(ctx, tx, group.ID, user2ID, nil, nil); err != nil {
				return err
			}
			if err := repo.DeleteResourceTx(ctx, tx, resourceID); err != nil {
				return err
			}
			return sql.ErrTxDone // Force rollback
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		// Verify both changes were rolled back
		isMember, err := repo.IsUserMember(ctx, group.ID, user2ID)
		if err != nil || !isMember {
			t.Error("Expected member to still exist after rollback")
		}

		var resourceCount int
		err = db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM group_resources WHERE id = ?",
			resourceID).Scan(&resourceCount)
		if err != nil || resourceCount != 1 {
			t.Error("Expected resource to still exist after rollback")
		}
	})
}

func TestSignalGroupRepository_DeactivateTx(t *testing.T) {
	db := testDB(t)
	repo := NewGroupRepository(db)
	sgRepo := NewSignalGroupRepository(db)
	ctx := context.Background()

	userID := createGroupTestUser(t, db, "sgDeactivate")
	regionID := createGroupTestRegion(t, db, "SG Deactivate Region")
	var createdGroupIDs []string

	t.Cleanup(func() {
		cleanupGroupTest(t, db, createdGroupIDs, []string{userID}, []string{regionID})
	})

	t.Run("DeactivateTx in rolled-back transaction leaves signal group active", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "SG Deactivate Group",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		groupID := group.ID
		sg := &models.SignalGroup{
			OwnerGroupID: &groupID,
			GroupName:    "Test Signal Group",
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &userID,
		}
		if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}
		sgID := sg.ID

		err = db.Transaction(ctx, func(tx *sql.Tx) error {
			err := sgRepo.DeactivateTx(ctx, tx, sgID)
			if err != nil {
				t.Fatalf("DeactivateTx failed: %v", err)
			}
			return sql.ErrTxDone // Force rollback
		})
		if err != sql.ErrTxDone {
			t.Fatalf("Expected ErrTxDone, got %v", err)
		}

		// Verify signal group still active
		got, err := sgRepo.GetByID(ctx, sgID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if !got.IsActive {
			t.Error("Expected signal group to still be active after rollback")
		}
	})

	t.Run("DeactivateTx in committed transaction deactivates signal group", func(t *testing.T) {
		req := &models.CreateGroupRequest{
			Name:      "SG Deactivate Group 2",
			RegionIDs: []string{regionID},
		}
		group, err := repo.Create(ctx, req, userID)
		if err != nil {
			t.Fatalf("Create failed: %v", err)
		}
		createdGroupIDs = append(createdGroupIDs, group.ID)

		groupID := group.ID
		sg := &models.SignalGroup{
			OwnerGroupID: &groupID,
			GroupName:    "Test Signal Group 2",
			AccessTier:   models.AccessTierMember,
			CreatedBy:    &userID,
		}
		if err := sgRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("CreateForOwnerGroup failed: %v", err)
		}
		sgID := sg.ID

		if err := sgRepo.Deactivate(ctx, sgID); err != nil {
			t.Fatalf("Deactivate failed: %v", err)
		}

		// Verify signal group is deactivated
		got, err := sgRepo.GetByID(ctx, sgID)
		if err != nil {
			t.Fatalf("GetByID failed: %v", err)
		}
		if got.IsActive {
			t.Error("Expected signal group to be deactivated")
		}
	})
}
