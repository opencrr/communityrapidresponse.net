package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

var (
	ErrGroupNotFound             = errors.New("group not found")
	ErrInviteLinkNotFound        = errors.New("invite link not found")
	ErrInviteLinkExpired         = errors.New("invite link expired")
	ErrInviteLinkExhausted       = errors.New("invite link max uses reached")
	ErrInvitationNotFound        = errors.New("invitation not found")
	ErrInvitationAlreadyPending  = errors.New("invitation already pending")
	ErrInvitationExpired         = errors.New("invitation expired")
	ErrGroupAlreadyMember        = errors.New("user is already a member")
	ErrUserBlockedFromGroup      = errors.New("user is blocked from this group")
	ErrInviterLeft               = errors.New("inviter is no longer a member of the group")
	ErrNotTrustedOrAdmin         = errors.New("user is not trusted or admin in this group")
	ErrSelfVouch                 = errors.New("cannot vouch for yourself")
	ErrResourceNotFound          = errors.New("resource not found")
	ErrCannotBlockSelf           = errors.New("cannot block own group")
	ErrGroupAlreadyBlocked       = errors.New("group already blocked")
	ErrTopicBoardPostingNotFound = errors.New("topic board posting not found")
	ErrBanNotFound               = errors.New("ban not found")
)

// GroupRepository handles group database operations
type GroupRepository struct {
	db *DB
}

// NewGroupRepository creates a new group repository
func NewGroupRepository(db *DB) *GroupRepository {
	return &GroupRepository{db: db}
}

// Create creates a new group with its creator as founding admin, regions, and topic tags.
// Status is always provisional and visibility is always unlisted on creation.
func (r *GroupRepository) Create(ctx context.Context, req *models.CreateGroupRequest, creatorID string) (*models.Group, error) {
	groupID := uuid.New().String()
	now := time.Now().UTC()

	var description *string
	if req.Description != "" {
		description = &req.Description
	}

	group := &models.Group{
		ID:          groupID,
		Name:        req.Name,
		Description: description,
		Status:      models.GroupStatusProvisional,
		Visibility:  models.GroupVisibilityUnlisted,
		SchoolID:    req.SchoolID,
		CreatedBy:   &creatorID,
		CreatedAt:   now,
	}

	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		// Insert the group (created_at and updated_at have DEFAULT CURRENT_TIMESTAMP)
		groupQuery := `
			INSERT INTO ` + "`groups`" + ` (id, name, description, status, visibility, school_id, created_by)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`
		_, err := tx.ExecContext(ctx, groupQuery,
			group.ID, group.Name, group.Description,
			group.Status, group.Visibility, group.SchoolID,
			group.CreatedBy,
		)
		if err != nil {
			return fmt.Errorf("insert group: %w", err)
		}

		// Add creator as founding admin
		memberQuery := `
			INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
			VALUES (?, ?, ?, TRUE, TRUE, ?)
		`
		_, err = tx.ExecContext(ctx, memberQuery,
			uuid.New().String(), groupID, creatorID, now,
		)
		if err != nil {
			return fmt.Errorf("insert founding member: %w", err)
		}

		// Insert placeholder encrypted_secret_keys for all applicable access tiers
		secretRepo := NewEncryptedSecretRepository(r.db)
		if err := secretRepo.InsertMembershipPlaceholders(ctx, tx, creatorID, groupID); err != nil {
			return fmt.Errorf("insert membership placeholders: %w", err)
		}

		// Add regions
		for _, regionID := range req.RegionIDs {
			regionQuery := `
				INSERT INTO group_regions (id, group_id, region_id)
				VALUES (?, ?, ?)
			`
			_, err = tx.ExecContext(ctx, regionQuery,
				uuid.New().String(), groupID, regionID,
			)
			if err != nil {
				return fmt.Errorf("insert group region: %w", err)
			}
		}

		// Add topic tags
		for _, tag := range req.TopicTags {
			tagQuery := `
				INSERT INTO group_topic_tags (id, group_id, tag)
				VALUES (?, ?, ?)
			`
			_, err = tx.ExecContext(ctx, tagQuery,
				uuid.New().String(), groupID, tag,
			)
			if err != nil {
				return fmt.Errorf("insert topic tag: %w", err)
			}
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	return group, nil
}

// GetByID retrieves a group by ID
func (r *GroupRepository) GetByID(ctx context.Context, id string) (*models.Group, error) {
	query := `
		SELECT id, name, description, status, visibility, founding_threshold,
			trusted_vouch_threshold, discoverable_by_unverified, show_address_verification,
			school_id, created_by, created_at, updated_at, graduated_at
		FROM ` + "`groups`" + `
		WHERE id = ?
	`

	group := &models.Group{}
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&group.ID, &group.Name, &group.Description,
		&group.Status, &group.Visibility, &group.FoundingThreshold,
		&group.TrustedVouchThreshold, &group.DiscoverableByUnverified,
		&group.ShowAddressVerification, &group.SchoolID,
		&group.CreatedBy, &group.CreatedAt, &group.UpdatedAt, &group.GraduatedAt,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrGroupNotFound
	}
	if err != nil {
		return nil, err
	}

	return group, nil
}

// GetBySchoolID retrieves the group linked to a school, or nil if none exists.
func (r *GroupRepository) GetBySchoolID(ctx context.Context, schoolID string) (*models.Group, error) {
	query := `
		SELECT id, name, description, status, visibility, founding_threshold,
			trusted_vouch_threshold, discoverable_by_unverified, show_address_verification,
			school_id, created_by, created_at, updated_at, graduated_at
		FROM ` + "`groups`" + `
		WHERE school_id = ?
	`

	group := &models.Group{}
	err := r.db.QueryRowContext(ctx, query, schoolID).Scan(
		&group.ID, &group.Name, &group.Description,
		&group.Status, &group.Visibility, &group.FoundingThreshold,
		&group.TrustedVouchThreshold, &group.DiscoverableByUnverified,
		&group.ShowAddressVerification, &group.SchoolID,
		&group.CreatedBy, &group.CreatedAt, &group.UpdatedAt, &group.GraduatedAt,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return group, nil
}

// GetByIDWithDetails retrieves a group with membership counts, regions, tags, and user membership status.
func (r *GroupRepository) GetByIDWithDetails(ctx context.Context, id, userID string) (*models.GroupWithDetails, error) {
	group, err := r.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	result := &models.GroupWithDetails{
		Group: *group,
	}

	// Get member and admin counts
	countQuery := `
		SELECT
			COUNT(*) as member_count,
			SUM(CASE WHEN is_admin = TRUE THEN 1 ELSE 0 END) as admin_count
		FROM group_members
		WHERE group_id = ?
	`
	err = r.db.QueryRowContext(ctx, countQuery, id).Scan(
		&result.MemberCount, &result.AdminCount,
	)
	if err != nil {
		return nil, fmt.Errorf("count members: %w", err)
	}

	// Check user membership
	if userID != "" {
		memberQuery := `
			SELECT is_admin FROM group_members
			WHERE group_id = ? AND user_id = ?
		`
		var isAdmin bool
		err = r.db.QueryRowContext(ctx, memberQuery, id, userID).Scan(&isAdmin)
		if err == nil {
			result.IsUserMember = true
			result.IsUserAdmin = isAdmin
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("check membership: %w", err)
		}
	}

	// Get regions
	result.Regions, err = r.GetRegions(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get regions: %w", err)
	}

	// Get topic tags
	result.TopicTags, err = r.GetTopicTags(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get topic tags: %w", err)
	}

	// Get signal groups owned by this group
	signalGroups, err := r.GetSignalGroups(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get signal groups: %w", err)
	}
	result.SignalGroups = signalGroups

	return result, nil
}

// ListByUser returns all groups where the given user is a member, with details.
func (r *GroupRepository) ListByUser(ctx context.Context, userID string) ([]models.GroupWithDetails, error) {
	query := `
		SELECT g.id, g.name, g.description, g.status, g.visibility, g.founding_threshold,
			g.trusted_vouch_threshold, g.discoverable_by_unverified, g.show_address_verification,
			g.school_id, g.created_by, g.created_at, g.updated_at, g.graduated_at,
			(SELECT COUNT(*) FROM group_members WHERE group_id = g.id) as member_count,
			(SELECT SUM(CASE WHEN is_admin = TRUE THEN 1 ELSE 0 END) FROM group_members WHERE group_id = g.id) as admin_count,
			gm.is_admin
		FROM ` + "`groups`" + ` g
		JOIN group_members gm ON g.id = gm.group_id
		WHERE gm.user_id = ?
		ORDER BY g.name
	`

	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var groups []models.GroupWithDetails
	for rows.Next() {
		var gwd models.GroupWithDetails
		err := rows.Scan(
			&gwd.ID, &gwd.Name, &gwd.Description,
			&gwd.Status, &gwd.Visibility, &gwd.FoundingThreshold,
			&gwd.TrustedVouchThreshold, &gwd.DiscoverableByUnverified,
			&gwd.ShowAddressVerification, &gwd.SchoolID,
			&gwd.CreatedBy, &gwd.CreatedAt, &gwd.UpdatedAt, &gwd.GraduatedAt,
			&gwd.MemberCount, &gwd.AdminCount,
			&gwd.IsUserAdmin,
		)
		if err != nil {
			return nil, err
		}
		gwd.IsUserMember = true

		gwd.Regions, err = r.GetRegions(ctx, gwd.ID)
		if err != nil {
			return nil, fmt.Errorf("get regions for group %s: %w", gwd.ID, err)
		}

		gwd.TopicTags, err = r.GetTopicTags(ctx, gwd.ID)
		if err != nil {
			return nil, fmt.Errorf("get tags for group %s: %w", gwd.ID, err)
		}

		groups = append(groups, gwd)
	}

	return groups, rows.Err()
}

// ListByRegion returns listed, active groups associated with the given region.
func (r *GroupRepository) ListByRegion(ctx context.Context, regionID string) ([]models.GroupWithDetails, error) {
	query := `
		SELECT g.id, g.name, g.description, g.status, g.visibility, g.founding_threshold,
			g.trusted_vouch_threshold, g.discoverable_by_unverified, g.show_address_verification,
			g.school_id, g.created_by, g.created_at, g.updated_at, g.graduated_at,
			(SELECT COUNT(*) FROM group_members WHERE group_id = g.id) as member_count,
			(SELECT SUM(CASE WHEN is_admin = TRUE THEN 1 ELSE 0 END) FROM group_members WHERE group_id = g.id) as admin_count
		FROM ` + "`groups`" + ` g
		JOIN group_regions gr ON g.id = gr.group_id
		WHERE gr.region_id = ?
			AND g.visibility = 'listed'
			AND g.status = 'active'
		ORDER BY g.name
	`

	rows, err := r.db.QueryContext(ctx, query, regionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var groups []models.GroupWithDetails
	for rows.Next() {
		var gwd models.GroupWithDetails
		err := rows.Scan(
			&gwd.ID, &gwd.Name, &gwd.Description,
			&gwd.Status, &gwd.Visibility, &gwd.FoundingThreshold,
			&gwd.TrustedVouchThreshold, &gwd.DiscoverableByUnverified,
			&gwd.ShowAddressVerification, &gwd.SchoolID,
			&gwd.CreatedBy, &gwd.CreatedAt, &gwd.UpdatedAt, &gwd.GraduatedAt,
			&gwd.MemberCount, &gwd.AdminCount,
		)
		if err != nil {
			return nil, err
		}

		gwd.Regions, err = r.GetRegions(ctx, gwd.ID)
		if err != nil {
			return nil, fmt.Errorf("get regions for group %s: %w", gwd.ID, err)
		}

		gwd.TopicTags, err = r.GetTopicTags(ctx, gwd.ID)
		if err != nil {
			return nil, fmt.Errorf("get tags for group %s: %w", gwd.ID, err)
		}

		groups = append(groups, gwd)
	}

	return groups, rows.Err()
}

// groupBrowseColumns is the shared SELECT column list for browse queries.
const groupBrowseColumns = `
	g.id, g.name, g.description, g.status, g.visibility, g.founding_threshold,
	g.trusted_vouch_threshold, g.discoverable_by_unverified, g.show_address_verification,
	g.school_id, g.created_by, g.created_at, g.updated_at, g.graduated_at,
	(SELECT COUNT(*) FROM group_members WHERE group_id = g.id) as member_count,
	(SELECT SUM(CASE WHEN is_admin = TRUE THEN 1 ELSE 0 END) FROM group_members WHERE group_id = g.id) as admin_count
`

// scanBrowseGroup scans a row from a browse query into a GroupWithDetails.
func scanBrowseGroup(rows *sql.Rows) (models.GroupWithDetails, error) {
	var gwd models.GroupWithDetails
	err := rows.Scan(
		&gwd.ID, &gwd.Name, &gwd.Description,
		&gwd.Status, &gwd.Visibility, &gwd.FoundingThreshold,
		&gwd.TrustedVouchThreshold, &gwd.DiscoverableByUnverified,
		&gwd.ShowAddressVerification, &gwd.SchoolID,
		&gwd.CreatedBy, &gwd.CreatedAt, &gwd.UpdatedAt, &gwd.GraduatedAt,
		&gwd.MemberCount, &gwd.AdminCount,
	)
	return gwd, err
}

// enrichBrowseGroup populates regions and topic tags on a scanned GroupWithDetails.
func (r *GroupRepository) enrichBrowseGroup(ctx context.Context, gwd *models.GroupWithDetails) error {
	var err error
	gwd.Regions, err = r.GetRegions(ctx, gwd.ID)
	if err != nil {
		return fmt.Errorf("get regions for group %s: %w", gwd.ID, err)
	}

	gwd.TopicTags, err = r.GetTopicTags(ctx, gwd.ID)
	if err != nil {
		return fmt.Errorf("get tags for group %s: %w", gwd.ID, err)
	}

	return nil
}

// BrowseByRegion returns listed active groups visible for a given region.
// When includeUnverifiedDiscoverable is true, it also includes discoverable_by_unverified
// groups from any region that have at least one open-tier signal group.
func (r *GroupRepository) BrowseByRegion(ctx context.Context, regionID string, includeUnverifiedDiscoverable bool) ([]models.GroupWithDetails, error) {
	var query string

	if includeUnverifiedDiscoverable {
		query = `
			SELECT ` + groupBrowseColumns + `
			FROM ` + "`groups`" + ` g
			JOIN group_regions gr ON g.id = gr.group_id
			WHERE gr.region_id = ?
				AND g.visibility = 'listed'
				AND g.status = 'active'

			UNION

			SELECT ` + groupBrowseColumns + `
			FROM ` + "`groups`" + ` g
			WHERE g.visibility = 'listed'
				AND g.status = 'active'
				AND g.discoverable_by_unverified = TRUE
				AND EXISTS (
					SELECT 1 FROM signal_groups sg
					WHERE sg.owner_group_id = g.id
						AND sg.access_tier = 'open'
						AND sg.is_active = TRUE
				)

			ORDER BY MD5(CONCAT(id, CURDATE()))
		`
	} else {
		query = `
			SELECT ` + groupBrowseColumns + `
			FROM ` + "`groups`" + ` g
			JOIN group_regions gr ON g.id = gr.group_id
			WHERE gr.region_id = ?
				AND g.visibility = 'listed'
				AND g.status = 'active'
			ORDER BY MD5(CONCAT(g.id, CURDATE()))
		`
	}

	rows, err := r.db.QueryContext(ctx, query, regionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var groups []models.GroupWithDetails
	for rows.Next() {
		gwd, err := scanBrowseGroup(rows)
		if err != nil {
			return nil, err
		}

		if err := r.enrichBrowseGroup(ctx, &gwd); err != nil {
			return nil, err
		}

		groups = append(groups, gwd)
	}

	return groups, rows.Err()
}

// BrowseAll returns all listed active discoverable groups that have at least one
// open-tier signal group. Intended for unverified users or users without a region.
func (r *GroupRepository) BrowseAll(ctx context.Context) ([]models.GroupWithDetails, error) {
	query := `
		SELECT ` + groupBrowseColumns + `
		FROM ` + "`groups`" + ` g
		WHERE g.visibility = 'listed'
			AND g.status = 'active'
			AND g.discoverable_by_unverified = TRUE
			AND EXISTS (
				SELECT 1 FROM signal_groups sg
				WHERE sg.owner_group_id = g.id
					AND sg.access_tier = 'open'
					AND sg.is_active = TRUE
			)
		ORDER BY MD5(CONCAT(g.id, CURDATE()))
	`

	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var groups []models.GroupWithDetails
	for rows.Next() {
		gwd, err := scanBrowseGroup(rows)
		if err != nil {
			return nil, err
		}

		if err := r.enrichBrowseGroup(ctx, &gwd); err != nil {
			return nil, err
		}

		groups = append(groups, gwd)
	}

	return groups, rows.Err()
}

// BrowseVerifiedAndUnverified returns groups visible to a verified caller without region_id:
// - Groups linked to regions the caller is verified in (via group_regions)
// - Plus discoverable_by_unverified groups (what BrowseAll returns)
// Without duplicates, ordered by id.
func (r *GroupRepository) BrowseVerifiedAndUnverified(ctx context.Context, userID string) ([]models.GroupWithDetails, error) {
	query := `
		WITH RECURSIVE user_verified_regions AS (
			-- Base case: regions the user is a verified member of
			SELECT gr.id, gr.parent_region_id
			FROM geographic_regions gr
			INNER JOIN user_regions ur ON gr.id = ur.region_id
			WHERE ur.user_id = ? AND ur.verification_status = 'verified'

			UNION

			-- Recursive case: parent regions
			SELECT gr.id, gr.parent_region_id
			FROM geographic_regions gr
			INNER JOIN user_verified_regions uvr ON gr.id = uvr.parent_region_id
		)
		SELECT ` + groupBrowseColumns + `
		FROM ` + "`groups`" + ` g
		JOIN group_regions gr ON g.id = gr.group_id
		WHERE gr.region_id IN (SELECT id FROM user_verified_regions)
			AND g.visibility = 'listed'
			AND g.status = 'active'

		UNION

		SELECT ` + groupBrowseColumns + `
		FROM ` + "`groups`" + ` g
		WHERE g.visibility = 'listed'
			AND g.status = 'active'
			AND g.discoverable_by_unverified = TRUE
			AND EXISTS (
				SELECT 1 FROM signal_groups sg
				WHERE sg.owner_group_id = g.id
					AND sg.access_tier = 'open'
					AND sg.is_active = TRUE
			)

		ORDER BY MD5(CONCAT(id, CURDATE()))
	`

	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var groups []models.GroupWithDetails
	for rows.Next() {
		gwd, err := scanBrowseGroup(rows)
		if err != nil {
			return nil, err
		}

		if err := r.enrichBrowseGroup(ctx, &gwd); err != nil {
			return nil, err
		}

		groups = append(groups, gwd)
	}

	return groups, rows.Err()
}

// Update applies partial updates to a group. Only non-nil fields are updated.
func (r *GroupRepository) Update(ctx context.Context, id string, req *models.UpdateGroupRequest) error {
	_, err := r.UpdateReturningOldThreshold(ctx, id, req)
	return err
}

// UpdateReturningOldThreshold applies the update in one transaction whose first
// statement locks the group row and reads trusted_vouch_threshold. It returns
// that locked value (the threshold before this update). Lowering the threshold
// promotes every member whose trust-vouch count now meets it.
func (r *GroupRepository) UpdateReturningOldThreshold(ctx context.Context, id string, req *models.UpdateGroupRequest) (int, error) {
	var setClauses []string
	var args []interface{}

	if req.Name != nil {
		setClauses = append(setClauses, "name = ?")
		args = append(args, *req.Name)
	}
	if req.Description != nil {
		setClauses = append(setClauses, "description = ?")
		args = append(args, *req.Description)
	}
	if req.Visibility != nil {
		setClauses = append(setClauses, "visibility = ?")
		args = append(args, *req.Visibility)
	}
	if req.DiscoverableByUnverified != nil {
		setClauses = append(setClauses, "discoverable_by_unverified = ?")
		args = append(args, *req.DiscoverableByUnverified)
	}
	if req.ShowAddressVerification != nil {
		setClauses = append(setClauses, "show_address_verification = ?")
		args = append(args, *req.ShowAddressVerification)
	}
	if req.TrustedVouchThreshold != nil {
		setClauses = append(setClauses, "trusted_vouch_threshold = ?")
		args = append(args, *req.TrustedVouchThreshold)
	}

	var oldThreshold int
	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx,
			"SELECT trusted_vouch_threshold FROM `groups` WHERE id = ? FOR UPDATE",
			id,
		).Scan(&oldThreshold)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGroupNotFound
		}
		if err != nil {
			return fmt.Errorf("lock group: %w", err)
		}

		if len(setClauses) > 0 {
			query := strings.Join([]string{"UPDATE `groups` SET", strings.Join(setClauses, ", "), "WHERE id = ?"}, " ")
			if _, err := tx.ExecContext(ctx, query, append(args, id)...); err != nil {
				return err
			}
		}

		if req.TrustedVouchThreshold != nil && *req.TrustedVouchThreshold < oldThreshold {
			rows, err := tx.QueryContext(ctx, `
				SELECT gm.user_id
				FROM group_members gm
				WHERE gm.group_id = ? AND gm.trust_level <> 'trusted'
				  AND (SELECT COUNT(*) FROM group_trust_vouches v
				       WHERE v.group_id = gm.group_id AND v.vouched_user_id = gm.user_id) >= ?`,
				id, *req.TrustedVouchThreshold)
			if err != nil {
				return fmt.Errorf("find members to promote: %w", err)
			}
			var userIDs []string
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan member: %w", err)
				}
				userIDs = append(userIDs, uid)
			}
			closeErr := rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if closeErr != nil {
				return closeErr
			}
			for _, uid := range userIDs {
				if err := r.promoteToTrusted(ctx, tx, id, uid); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}

	if req.TopicTags != nil {
		if err := r.SetTopicTags(ctx, id, *req.TopicTags); err != nil {
			return 0, err
		}
	}

	return oldThreshold, nil
}

// promoteToTrusted marks a member trusted and inserts their membership
// placeholders for all applicable access tiers.
func (r *GroupRepository) promoteToTrusted(ctx context.Context, tx *sql.Tx, groupID, userID string) error {
	if _, err := tx.ExecContext(ctx,
		"UPDATE group_members SET trust_level = 'trusted' WHERE group_id = ? AND user_id = ?",
		groupID, userID,
	); err != nil {
		return fmt.Errorf("promote to trusted: %w", err)
	}
	secretRepo := NewEncryptedSecretRepository(r.db)
	if err := secretRepo.InsertMembershipPlaceholders(ctx, tx, userID, groupID); err != nil {
		return fmt.Errorf("insert membership placeholders: %w", err)
	}
	return nil
}

// Delete removes a group. CASCADE handles child rows.
func (r *GroupRepository) Delete(ctx context.Context, id string) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		return r.DeleteTx(ctx, tx, id)
	})
}

// DeleteTx removes a group on tx. CASCADE handles child rows. It returns
// ErrGroupNotFound when no row matched.
// The caller holds the locks docs/LOCKING.md requires and runs no non-locking read in the transaction before calling it.
func (r *GroupRepository) DeleteTx(ctx context.Context, tx *sql.Tx, id string) error {
	query := "DELETE FROM `groups` WHERE id = ?"
	result, err := tx.ExecContext(ctx, query, id)
	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return ErrGroupNotFound
	}

	return nil
}

// AddMember adds a user to a group.
func (r *GroupRepository) AddMember(ctx context.Context, groupID, userID string, isAdmin, isFoundingMember bool) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		// Insert membership
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			uuid.New().String(), groupID, userID, isAdmin, isFoundingMember, time.Now().UTC(),
		); err != nil {
			return err
		}

		// Insert placeholder encrypted_secret_keys for all applicable access tiers
		secretRepo := NewEncryptedSecretRepository(r.db)
		if err := secretRepo.InsertMembershipPlaceholders(ctx, tx, userID, groupID); err != nil {
			return fmt.Errorf("insert membership placeholders: %w", err)
		}

		return nil
	})
}

// NoticeRecipientIDs returns the IDs of the group's members whose account is neither
// blocked nor deleted, sorted ascending. A group that no longer exists has none.
func (r *GroupRepository) NoticeRecipientIDs(ctx context.Context, groupID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT gm.user_id
		FROM group_members gm
		JOIN users u ON u.id = gm.user_id
		WHERE gm.group_id = ? AND u.is_blocked = FALSE AND u.deleted_at IS NULL
		ORDER BY gm.user_id ASC`, groupID)
	if err != nil {
		return nil, fmt.Errorf("listing notice recipients: %w", err)
	}
	defer func() { _ = rows.Close() }()

	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RemoveMember removes a user from a group and revokes their encrypted secret keys.
// It also cancels the user's pending invitations from this group and revokes their invite links.
func (r *GroupRepository) RemoveMember(ctx context.Context, groupID, userID string) error {
	return r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := lockGroupAndUsers(ctx, tx, groupID, userID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM group_members WHERE group_id = ? AND user_id = ?",
			groupID, userID,
		); err != nil {
			return fmt.Errorf("remove member: %w", err)
		}
		if _, err := r.CancelPendingInvitationsFromSenderTx(ctx, tx, groupID, userID); err != nil {
			return err
		}
		if _, err := r.RevokeInviteLinksByCreatorTx(ctx, tx, groupID, userID); err != nil {
			return err
		}

		secretRepo := NewEncryptedSecretRepository(r.db)
		if err := secretRepo.RevokeGroupSecretKeysForUser(ctx, tx, groupID, userID); err != nil {
			return fmt.Errorf("revoke group keys: %w", err)
		}
		return nil
	})
}

// IsUserMember checks if a user is a member of a group.
func (r *GroupRepository) IsUserMember(ctx context.Context, groupID, userID string) (bool, error) {
	// #nosec G202 -- notBannedPredicate is a constant SQL fragment; all values are bound with ?
	query := "SELECT EXISTS(SELECT 1 FROM group_members gm WHERE gm.group_id = ? AND gm.user_id = ? AND " + notBannedPredicate + ")"
	var exists bool
	err := r.db.QueryRowContext(ctx, query, groupID, userID).Scan(&exists)
	return exists, err
}

// IsUserAdmin checks if a user is an admin of a group.
func (r *GroupRepository) IsUserAdmin(ctx context.Context, groupID, userID string) (bool, error) {
	// #nosec G202 -- notBannedPredicate is a constant SQL fragment; all values are bound with ?
	query := "SELECT EXISTS(SELECT 1 FROM group_members gm WHERE gm.group_id = ? AND gm.user_id = ? AND gm.is_admin = TRUE AND " + notBannedPredicate + ")"
	var exists bool
	err := r.db.QueryRowContext(ctx, query, groupID, userID).Scan(&exists)
	return exists, err
}

// GetMembers returns all members of a group with their user details.
func (r *GroupRepository) GetMembers(ctx context.Context, groupID string) ([]models.GroupMemberWithUser, error) {
	query := `
		SELECT gm.id, gm.group_id, gm.user_id, gm.is_admin, gm.is_founding_member,
			gm.trust_level, gm.joined_at,
			u.username, u.verification_tier, u.postcard_verified as address_verified
		FROM group_members gm
		JOIN users u ON gm.user_id = u.id
		WHERE gm.group_id = ?
		ORDER BY gm.is_admin DESC, gm.joined_at
	`

	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var members []models.GroupMemberWithUser
	for rows.Next() {
		var member models.GroupMemberWithUser
		err := rows.Scan(
			&member.ID, &member.GroupID, &member.UserID,
			&member.IsAdmin, &member.IsFoundingMember,
			&member.TrustLevel, &member.JoinedAt,
			&member.Username, &member.VerificationTier,
			&member.AddressVerified,
		)
		if err != nil {
			return nil, err
		}
		members = append(members, member)
	}

	return members, rows.Err()
}

// GetMemberCount returns the number of members in a group.
func (r *GroupRepository) GetMemberCount(ctx context.Context, groupID string) (int, error) {
	query := "SELECT COUNT(*) FROM group_members WHERE group_id = ?"
	var count int
	err := r.db.QueryRowContext(ctx, query, groupID).Scan(&count)
	return count, err
}

// SetTopicTags replaces all topic tags for a group.
func (r *GroupRepository) SetTopicTags(ctx context.Context, groupID string, tags []string) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM group_topic_tags WHERE group_id = ?", groupID)
		if err != nil {
			return fmt.Errorf("delete existing tags: %w", err)
		}

		for _, tag := range tags {
			_, err = tx.ExecContext(ctx,
				"INSERT INTO group_topic_tags (id, group_id, tag) VALUES (?, ?, ?)",
				uuid.New().String(), groupID, tag,
			)
			if err != nil {
				return fmt.Errorf("insert tag: %w", err)
			}
		}

		return nil
	})
}

// GetTopicTags returns all topic tags for a group.
func (r *GroupRepository) GetTopicTags(ctx context.Context, groupID string) ([]string, error) {
	query := "SELECT tag FROM group_topic_tags WHERE group_id = ? ORDER BY tag"
	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var tags []string
	for rows.Next() {
		var tag string
		if err := rows.Scan(&tag); err != nil {
			return nil, err
		}
		tags = append(tags, tag)
	}

	return tags, rows.Err()
}

// AddRegion associates a region with a group.
func (r *GroupRepository) AddRegion(ctx context.Context, groupID, regionID string) error {
	query := "INSERT INTO group_regions (id, group_id, region_id) VALUES (?, ?, ?)"
	_, err := r.db.ExecContext(ctx, query, uuid.New().String(), groupID, regionID)
	return err
}

// GetRegions returns the regions associated with a group.
func (r *GroupRepository) GetRegions(ctx context.Context, groupID string) ([]models.RegionSummary, error) {
	query := `
		SELECT gr2.id, gr2.name, gr2.region_type
		FROM group_regions gr
		JOIN geographic_regions gr2 ON gr.region_id = gr2.id
		WHERE gr.group_id = ?
		ORDER BY gr2.name
	`

	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var regions []models.RegionSummary
	for rows.Next() {
		var region models.RegionSummary
		if err := rows.Scan(&region.ID, &region.Name, &region.RegionType); err != nil {
			return nil, err
		}
		regions = append(regions, region)
	}

	return regions, rows.Err()
}

// GetPlatformConfig retrieves a config value by key from platform_config.
func (r *GroupRepository) GetPlatformConfig(ctx context.Context, key string) (string, error) {
	query := "SELECT config_value FROM platform_config WHERE config_key = ?"
	var value string
	err := r.db.QueryRowContext(ctx, query, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("platform config key not found: %s", key)
	}
	return value, err
}

// GetFoundingThreshold returns the founding threshold for a group.
// If the group has a custom threshold, it is returned. Otherwise the platform default is used.
func (r *GroupRepository) GetFoundingThreshold(ctx context.Context, groupID string) (int, error) {
	group, err := r.GetByID(ctx, groupID)
	if err != nil {
		return 0, err
	}

	if group.FoundingThreshold != nil {
		return *group.FoundingThreshold, nil
	}

	defaultVal, err := r.GetPlatformConfig(ctx, "group_founding_threshold")
	if err != nil {
		return 0, fmt.Errorf("get default founding threshold: %w", err)
	}

	threshold, err := strconv.Atoi(defaultVal)
	if err != nil {
		return 0, fmt.Errorf("invalid founding threshold value: %w", err)
	}

	return threshold, nil
}

// generateInviteToken creates a cryptographically random 64-character hex token.
func generateInviteToken() (string, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return "", fmt.Errorf("generate invite token: %w", err)
	}
	return hex.EncodeToString(tokenBytes), nil
}

// =============================================================================
// Signal Groups
// =============================================================================

// GetSignalGroups returns public signal group data for groups owned by this group.
func (r *GroupRepository) GetSignalGroups(ctx context.Context, groupID string) ([]models.SignalGroupPublic, error) {
	query := `
		SELECT id, owner_group_id, group_name, description, access_tier, created_at, plaintext_invite_link,
			EXISTS (SELECT 1 FROM deletion_proposals WHERE asset_type = 'signal_group' AND asset_id = sg.id AND status = 'pending') AS has_pending_deletion
		FROM signal_groups sg
		WHERE sg.owner_group_id = ? AND sg.is_active = TRUE
		ORDER BY sg.created_at
	`

	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var signalGroups []models.SignalGroupPublic
	for rows.Next() {
		var sg models.SignalGroupPublic
		if err := rows.Scan(
			&sg.ID, &sg.OwnerGroupID, &sg.Name, &sg.Description,
			&sg.AccessTier, &sg.CreatedAt, &sg.PlaintextInviteLink, &sg.HasPendingDeletion,
		); err != nil {
			return nil, err
		}
		signalGroups = append(signalGroups, sg)
	}

	return signalGroups, rows.Err()
}

// =============================================================================
// Invite Links
// =============================================================================

// lockGroupAndUsers locks the group, then the users, mapping a missing row to
// ErrGroupNotFound or ErrUserNotFound.
func lockGroupAndUsers(ctx context.Context, tx *sql.Tx, groupID string, userIDs ...string) error {
	if err := LockGroupsTx(ctx, tx, groupID); err != nil {
		if errors.Is(err, ErrLockTargetMissing) {
			return ErrGroupNotFound
		}
		return err
	}
	if err := LockUsersTx(ctx, tx, userIDs...); err != nil {
		if errors.Is(err, ErrLockTargetMissing) {
			return ErrUserNotFound
		}
		return err
	}
	return nil
}

// checkSenderTx returns ErrInviterLeft unless the sender may still invite or
// create links: no ban in the group, and a member (an admin when needAdmin) or a
// superuser. The caller holds the group and user locks.
func checkSenderTx(ctx context.Context, tx *sql.Tx, groupID, senderID string, needAdmin bool) error {
	var banID string
	err := tx.QueryRowContext(ctx,
		"SELECT id FROM group_blocked_users WHERE group_id = ? AND user_id = ? LOCK IN SHARE MODE",
		groupID, senderID).Scan(&banID)
	if err == nil {
		return ErrInviterLeft
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check sender ban: %w", err)
	}

	var isAdmin bool
	err = tx.QueryRowContext(ctx,
		"SELECT is_admin FROM group_members WHERE group_id = ? AND user_id = ? LOCK IN SHARE MODE",
		groupID, senderID).Scan(&isAdmin)
	if err == nil && (isAdmin || !needAdmin) {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("check sender membership: %w", err)
	}

	var isSuperuser bool
	if err := tx.QueryRowContext(ctx,
		"SELECT is_superuser FROM users WHERE id = ? LOCK IN SHARE MODE", senderID).Scan(&isSuperuser); err != nil {
		return fmt.Errorf("check sender superuser: %w", err)
	}
	if !isSuperuser {
		return ErrInviterLeft
	}
	return nil
}

// CancelPendingInvitationsFromSenderTx cancels every pending invitation in the group sent by senderID.
// The caller holds the group and user locks.
func (r *GroupRepository) CancelPendingInvitationsFromSenderTx(ctx context.Context, tx *sql.Tx, groupID, senderID string) (int64, error) {
	return cancelPendingInvitationsTx(ctx, tx,
		"UPDATE group_invitations SET status = ?, responded_at = ? WHERE group_id = ? AND invited_by = ? AND status = 'pending'",
		groupID, senderID)
}

// CancelPendingInvitationsToUserTx cancels every pending invitation in the group sent to userID.
// The caller holds the group and user locks.
func (r *GroupRepository) CancelPendingInvitationsToUserTx(ctx context.Context, tx *sql.Tx, groupID, userID string) (int64, error) {
	return cancelPendingInvitationsTx(ctx, tx,
		"UPDATE group_invitations SET status = ?, responded_at = ? WHERE group_id = ? AND user_id = ? AND status = 'pending'",
		groupID, userID)
}

func cancelPendingInvitationsTx(ctx context.Context, tx *sql.Tx, query, groupID, userID string) (int64, error) {
	res, err := tx.ExecContext(ctx, query,
		string(models.InvitationStatusCancelled), time.Now().UTC(), groupID, userID)
	if err != nil {
		return 0, fmt.Errorf("cancel pending invitations: %w", err)
	}
	return res.RowsAffected()
}

// RevokeInviteLinksByCreatorTx deletes the group's invite links created by creatorID.
// The caller holds the group and user locks.
func (r *GroupRepository) RevokeInviteLinksByCreatorTx(ctx context.Context, tx *sql.Tx, groupID, creatorID string) (int64, error) {
	res, err := tx.ExecContext(ctx,
		"DELETE FROM group_invite_links WHERE group_id = ? AND created_by = ?", groupID, creatorID)
	if err != nil {
		return 0, fmt.Errorf("revoke invite links: %w", err)
	}
	return res.RowsAffected()
}

// CreateInviteLink creates a shareable invite link for a group. It returns
// ErrInviterLeft unless createdBy is still an admin of the group (or a superuser) and not banned.
func (r *GroupRepository) CreateInviteLink(ctx context.Context, groupID, createdBy string, req *models.CreateInviteLinkRequest) (*models.GroupInviteLink, error) {
	token, err := generateInviteToken()
	if err != nil {
		return nil, err
	}

	linkID := uuid.New().String()
	now := time.Now().UTC()

	link := &models.GroupInviteLink{
		ID:        linkID,
		GroupID:   groupID,
		Token:     token,
		CreatedBy: &createdBy,
		MaxUses:   req.MaxUses,
		UseCount:  0,
		CreatedAt: now,
	}

	if req.ExpiresInHours != nil {
		expiresAt := now.Add(time.Duration(*req.ExpiresInHours) * time.Hour)
		link.ExpiresAt = &expiresAt
	}

	query := `
		INSERT INTO group_invite_links (id, group_id, token, created_by, expires_at, max_uses, use_count, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?)
	`
	err = r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := lockGroupAndUsers(ctx, tx, groupID, createdBy); err != nil {
			return err
		}
		if err := checkSenderTx(ctx, tx, groupID, createdBy, true); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, query,
			link.ID, link.GroupID, link.Token, link.CreatedBy,
			link.ExpiresAt, link.MaxUses, link.CreatedAt,
		); err != nil {
			return fmt.Errorf("insert invite link: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return link, nil
}

// GetInviteLinkByToken retrieves an invite link by its token.
func (r *GroupRepository) GetInviteLinkByToken(ctx context.Context, token string) (*models.GroupInviteLink, error) {
	query := `
		SELECT id, group_id, token, created_by, expires_at, max_uses, use_count, created_at
		FROM group_invite_links
		WHERE token = ?
	`

	link := &models.GroupInviteLink{}
	err := r.db.QueryRowContext(ctx, query, token).Scan(
		&link.ID, &link.GroupID, &link.Token, &link.CreatedBy,
		&link.ExpiresAt, &link.MaxUses, &link.UseCount, &link.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteLinkNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get invite link by token: %w", err)
	}

	return link, nil
}

// checkNotBannedTx reports ErrUserBlockedFromGroup when the user has a ban row for the group.
// The read takes a shared lock, so it waits for a ban transaction that holds the group lock.
func checkNotBannedTx(ctx context.Context, tx *sql.Tx, groupID, userID string) error {
	var banID string
	err := tx.QueryRowContext(ctx,
		"SELECT id FROM group_blocked_users WHERE group_id = ? AND user_id = ? LIMIT 1 LOCK IN SHARE MODE",
		groupID, userID,
	).Scan(&banID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check blocked: %w", err)
	}
	return ErrUserBlockedFromGroup
}

// insertMemberTx inserts the joining membership and its placeholder keys.
func (r *GroupRepository) insertMemberTx(ctx context.Context, tx *sql.Tx, groupID, userID string, joinedAt time.Time) error {
	founding, err := foundingFlagTx(ctx, tx, groupID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO group_members (id, group_id, user_id, is_admin, is_founding_member, joined_at)
		 VALUES (?, ?, ?, FALSE, ?, ?)`,
		uuid.New().String(), groupID, userID, founding, joinedAt,
	); err != nil {
		if strings.Contains(err.Error(), "Duplicate entry") {
			return ErrGroupAlreadyMember
		}
		return fmt.Errorf("insert membership: %w", err)
	}
	secretRepo := NewEncryptedSecretRepository(r.db)
	if err := secretRepo.InsertMembershipPlaceholders(ctx, tx, userID, groupID); err != nil {
		return fmt.Errorf("insert membership placeholders: %w", err)
	}
	return nil
}

// JoinViaInviteLink performs the entire invite-link join in one transaction. It locks the
// group, then the user, checks the ban under the group lock, then locks the link, validates
// expiry/exhaustion, rejects an existing member, inserts the membership, and only then
// increments use_count. If any step fails the transaction rolls back, so a failed join never
// burns a link use or leaves a partial membership. Lock order follows docs/LOCKING.md.
// Returns the link (with group_id).
func (r *GroupRepository) JoinViaInviteLink(ctx context.Context, token, userID string) (*models.GroupInviteLink, error) {
	var linkID, groupID string
	err := r.db.QueryRowContext(ctx,
		"SELECT id, group_id FROM group_invite_links WHERE token = ?", token,
	).Scan(&linkID, &groupID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteLinkNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select invite link: %w", err)
	}

	var link models.GroupInviteLink
	err = r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		link = models.GroupInviteLink{}
		if err := LockGroupsTx(ctx, tx, groupID); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrGroupNotFound
			}
			return err
		}
		// LockUsersTx skips empty IDs, so an empty user ID is an unknown user here.
		if userID == "" {
			return ErrInviteLinkNotFound
		}
		if err := LockUsersTx(ctx, tx, userID); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrInviteLinkNotFound
			}
			return err
		}
		if err := checkNotBannedTx(ctx, tx, groupID, userID); err != nil {
			return err
		}

		err := tx.QueryRowContext(ctx, `
			SELECT id, group_id, token, created_by, expires_at, max_uses, use_count, created_at
			FROM group_invite_links WHERE id = ? FOR UPDATE
		`, linkID).Scan(
			&link.ID, &link.GroupID, &link.Token, &link.CreatedBy,
			&link.ExpiresAt, &link.MaxUses, &link.UseCount, &link.CreatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInviteLinkNotFound
		}
		if err != nil {
			return fmt.Errorf("select invite link for update: %w", err)
		}
		if link.GroupID != groupID {
			return ErrInviteLinkNotFound
		}
		if link.ExpiresAt != nil && link.ExpiresAt.Before(time.Now().UTC()) {
			return ErrInviteLinkExpired
		}
		if link.MaxUses != nil && link.UseCount >= *link.MaxUses {
			return ErrInviteLinkExhausted
		}

		var memberID string
		err = tx.QueryRowContext(ctx,
			"SELECT id FROM group_members WHERE group_id = ? AND user_id = ? LOCK IN SHARE MODE",
			groupID, userID,
		).Scan(&memberID)
		if err == nil {
			return ErrGroupAlreadyMember
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check membership: %w", err)
		}

		// Insert membership BEFORE incrementing use_count, so a duplicate-member
		// race (unique key) or FK error rolls back the increment.
		if err := r.insertMemberTx(ctx, tx, groupID, userID, time.Now().UTC()); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx,
			"UPDATE group_invite_links SET use_count = use_count + 1 WHERE id = ?", link.ID,
		); err != nil {
			return fmt.Errorf("increment use count: %w", err)
		}
		link.UseCount++
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &link, nil
}

// ListInviteLinks returns all invite links for a group, ordered by creation time descending.
func (r *GroupRepository) ListInviteLinks(ctx context.Context, groupID string) ([]models.GroupInviteLink, error) {
	query := `
		SELECT id, group_id, token, created_by, expires_at, max_uses, use_count, created_at
		FROM group_invite_links
		WHERE group_id = ?
		ORDER BY created_at DESC
	`

	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, fmt.Errorf("list invite links: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var links []models.GroupInviteLink
	for rows.Next() {
		var link models.GroupInviteLink
		if err := rows.Scan(
			&link.ID, &link.GroupID, &link.Token, &link.CreatedBy,
			&link.ExpiresAt, &link.MaxUses, &link.UseCount, &link.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan invite link: %w", err)
		}
		links = append(links, link)
	}

	return links, rows.Err()
}

// =============================================================================
// Invitations
// =============================================================================

// CreateInvitation creates a direct invitation from a member to a specific user.
// It returns ErrInviterLeft unless invitedBy is still a member of the group (or a
// superuser) and not banned from it.
func (r *GroupRepository) CreateInvitation(ctx context.Context, groupID, userID, invitedBy string) (*models.GroupInvitation, error) {
	invitationID := uuid.New().String()
	now := time.Now().UTC()
	expiresAt := now.Add(7 * 24 * time.Hour)

	invitation := &models.GroupInvitation{
		ID:        invitationID,
		GroupID:   groupID,
		UserID:    userID,
		InvitedBy: &invitedBy,
		Status:    models.InvitationStatusPending,
		CreatedAt: now,
		ExpiresAt: &expiresAt,
	}

	query := `
		INSERT INTO group_invitations (id, group_id, user_id, invited_by, status, created_at, expires_at)
		VALUES (?, ?, ?, ?, 'pending', ?, ?)
	`
	err := r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := lockGroupAndUsers(ctx, tx, groupID, invitedBy, userID); err != nil {
			return err
		}
		if err := checkSenderTx(ctx, tx, groupID, invitedBy, false); err != nil {
			return err
		}

		var pendingID string
		err := tx.QueryRowContext(ctx, `
			SELECT id FROM group_invitations
			WHERE group_id = ? AND user_id = ? AND status = 'pending'
			AND (expires_at IS NULL OR expires_at > NOW())
			LIMIT 1 LOCK IN SHARE MODE
		`, groupID, userID).Scan(&pendingID)
		if err == nil {
			return ErrInvitationAlreadyPending
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check existing invitation: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE group_invitations SET status = 'expired'
			WHERE group_id = ? AND user_id = ? AND status = 'pending'
			AND expires_at IS NOT NULL AND expires_at <= NOW()
		`, groupID, userID); err != nil {
			return fmt.Errorf("expire old invitation: %w", err)
		}

		if _, err := tx.ExecContext(ctx, query,
			invitation.ID, invitation.GroupID, invitation.UserID,
			invitation.InvitedBy, invitation.CreatedAt, invitation.ExpiresAt,
		); err != nil {
			var myErr *mysql.MySQLError
			if errors.As(err, &myErr) && myErr.Number == 1062 {
				return ErrInvitationAlreadyPending
			}
			return fmt.Errorf("insert invitation: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return invitation, nil
}

// ListPendingInvitationsForUser returns pending, non-expired invitations for a user with group and inviter details.
func (r *GroupRepository) ListPendingInvitationsForUser(ctx context.Context, userID string) ([]models.GroupInvitationWithDetails, error) {
	query := `
		SELECT gi.id, gi.group_id, gi.user_id, gi.invited_by, gi.status,
			gi.created_at, gi.expires_at, gi.responded_at,
			g.name AS group_name,
			u.username AS inviter_name
		FROM group_invitations gi
		JOIN ` + "`groups`" + ` g ON gi.group_id = g.id
		LEFT JOIN users u ON gi.invited_by = u.id
		WHERE gi.user_id = ? AND gi.status = 'pending'
			AND (gi.expires_at IS NULL OR gi.expires_at > NOW())
		ORDER BY gi.created_at DESC
	`

	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list pending invitations: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var invitations []models.GroupInvitationWithDetails
	for rows.Next() {
		var inv models.GroupInvitationWithDetails
		if err := rows.Scan(
			&inv.ID, &inv.GroupID, &inv.UserID, &inv.InvitedBy, &inv.Status,
			&inv.CreatedAt, &inv.ExpiresAt, &inv.RespondedAt,
			&inv.GroupName, &inv.InviterName,
		); err != nil {
			return nil, fmt.Errorf("scan invitation: %w", err)
		}
		invitations = append(invitations, inv)
	}

	return invitations, rows.Err()
}

// ListPendingInvitationsForGroup returns pending invitations for a group.
func (r *GroupRepository) ListPendingInvitationsForGroup(ctx context.Context, groupID string) ([]models.GroupInvitation, error) {
	query := `
		SELECT id, group_id, user_id, invited_by, status, created_at, expires_at, responded_at
		FROM group_invitations
		WHERE group_id = ? AND status = 'pending'
			AND (expires_at IS NULL OR expires_at > NOW())
		ORDER BY created_at DESC
	`

	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, fmt.Errorf("list pending invitations for group: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var invitations []models.GroupInvitation
	for rows.Next() {
		var inv models.GroupInvitation
		if err := rows.Scan(
			&inv.ID, &inv.GroupID, &inv.UserID, &inv.InvitedBy, &inv.Status,
			&inv.CreatedAt, &inv.ExpiresAt, &inv.RespondedAt,
		); err != nil {
			return nil, fmt.Errorf("scan invitation: %w", err)
		}
		invitations = append(invitations, inv)
	}

	return invitations, rows.Err()
}

// GetInvitation reads an invitation by ID without mutating it. Used to run
// accept-time checks (blocked invitee, inviter still a member) before the
// invitation is marked accepted, so a rejected accept leaves it pending.
func (r *GroupRepository) GetInvitation(ctx context.Context, invitationID string) (*models.GroupInvitation, error) {
	var invitation models.GroupInvitation
	err := r.db.QueryRowContext(ctx, `
		SELECT id, group_id, user_id, invited_by, status, created_at, expires_at, responded_at
		FROM group_invitations
		WHERE id = ?
	`, invitationID).Scan(
		&invitation.ID, &invitation.GroupID, &invitation.UserID, &invitation.InvitedBy,
		&invitation.Status, &invitation.CreatedAt, &invitation.ExpiresAt, &invitation.RespondedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvitationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get invitation: %w", err)
	}
	return &invitation, nil
}

// DeclineInvitation marks a pending invitation as declined. It never adds the
// user to a group. Accepting an invitation must go through AcceptInvitation,
// which validates and inserts membership in a single transaction — there is
// intentionally no repository path that marks an invitation accepted without
// also adding the member, so the "accepted-but-not-a-member" bug cannot recur.
func (r *GroupRepository) DeclineInvitation(ctx context.Context, invitationID, userID string) (*models.GroupInvitation, error) {
	var invitation models.GroupInvitation
	err := r.db.QueryRowContext(ctx, `
		SELECT id, group_id, user_id, invited_by, status, created_at, expires_at, responded_at
		FROM group_invitations
		WHERE id = ?
	`, invitationID).Scan(
		&invitation.ID, &invitation.GroupID, &invitation.UserID, &invitation.InvitedBy,
		&invitation.Status, &invitation.CreatedAt, &invitation.ExpiresAt, &invitation.RespondedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvitationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get invitation: %w", err)
	}

	// Ownership + pending status (treat both as not-found).
	if invitation.UserID != userID || invitation.Status != models.InvitationStatusPending {
		return nil, ErrInvitationNotFound
	}
	if invitation.ExpiresAt != nil && invitation.ExpiresAt.Before(time.Now().UTC()) {
		return nil, ErrInvitationExpired
	}

	now := time.Now().UTC()
	res, err := r.db.ExecContext(ctx,
		"UPDATE group_invitations SET status = ?, responded_at = ? WHERE id = ? AND status = 'pending'",
		string(models.InvitationStatusDeclined), now, invitationID,
	)
	if err != nil {
		return nil, fmt.Errorf("decline invitation: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, fmt.Errorf("decline invitation: %w", err)
	} else if n == 0 {
		return nil, ErrInvitationNotFound
	}

	invitation.Status = models.InvitationStatusDeclined
	invitation.RespondedAt = &now
	return &invitation, nil
}

// AcceptInvitation performs the entire invitation accept in one transaction. It locks the
// group, then the invitee and inviter, reads the ban under the group lock, locks the
// invitation, validates ownership/pending (a cancelled invitation is not found, even for a
// banned person), then the ban and expiry, rejects a stale inviter, marks the
// invitation accepted, and inserts the membership. If the membership insert fails (e.g.
// duplicate-member race) the transaction rolls back, so a failed accept never consumes the
// invitation. Lock order follows docs/LOCKING.md. Returns the accepted invitation.
func (r *GroupRepository) AcceptInvitation(ctx context.Context, invitationID, userID string) (*models.GroupInvitation, error) {
	var groupID string
	var invitedBy *string
	var inviteeID string
	err := r.db.QueryRowContext(ctx,
		"SELECT group_id, user_id, invited_by FROM group_invitations WHERE id = ?", invitationID,
	).Scan(&groupID, &inviteeID, &invitedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvitationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("select invitation: %w", err)
	}
	if inviteeID != userID {
		return nil, ErrInvitationNotFound
	}

	var invitation models.GroupInvitation
	err = r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		invitation = models.GroupInvitation{}
		if err := LockGroupsTx(ctx, tx, groupID); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrInvitationNotFound
			}
			return err
		}
		userIDs := []string{userID}
		if invitedBy != nil {
			userIDs = append(userIDs, *invitedBy)
		}
		if err := LockUsersTx(ctx, tx, userIDs...); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrInvitationNotFound
			}
			return err
		}
		// The ban is read under the group lock but reported after the invitation checks: a ban
		// cancels the person's pending invitations, and a cancelled invitation is not found; an
		// expired invitation is expired even if an older ban left it pending.
		banErr := checkNotBannedTx(ctx, tx, groupID, userID)
		if banErr != nil && !errors.Is(banErr, ErrUserBlockedFromGroup) {
			return banErr
		}

		err := tx.QueryRowContext(ctx, `
			SELECT id, group_id, user_id, invited_by, status, created_at, expires_at, responded_at
			FROM group_invitations WHERE id = ? FOR UPDATE
		`, invitationID).Scan(
			&invitation.ID, &invitation.GroupID, &invitation.UserID, &invitation.InvitedBy,
			&invitation.Status, &invitation.CreatedAt, &invitation.ExpiresAt, &invitation.RespondedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrInvitationNotFound
		}
		if err != nil {
			return fmt.Errorf("select invitation for update: %w", err)
		}

		// Ownership, pending status and the looked-up IDs (treat all as not-found, matching RespondToInvitation).
		if invitation.UserID != userID || invitation.GroupID != groupID || invitation.Status != models.InvitationStatusPending {
			return ErrInvitationNotFound
		}
		if (invitation.InvitedBy == nil) != (invitedBy == nil) ||
			(invitedBy != nil && *invitation.InvitedBy != *invitedBy) {
			return ErrInvitationNotFound
		}
		if invitation.ExpiresAt != nil && invitation.ExpiresAt.Before(time.Now().UTC()) {
			return ErrInvitationExpired
		}
		if banErr != nil {
			return banErr
		}

		// Inviter must still be a member (or a superuser) at accept time.
		if invitation.InvitedBy != nil {
			var inviterRow string
			err := tx.QueryRowContext(ctx,
				"SELECT id FROM group_members WHERE group_id = ? AND user_id = ? LOCK IN SHARE MODE",
				groupID, *invitation.InvitedBy,
			).Scan(&inviterRow)
			if errors.Is(err, sql.ErrNoRows) {
				var isSuper bool
				err = tx.QueryRowContext(ctx,
					"SELECT is_superuser FROM users WHERE id = ? LOCK IN SHARE MODE", *invitation.InvitedBy,
				).Scan(&isSuper)
				if errors.Is(err, sql.ErrNoRows) || (err == nil && !isSuper) {
					return ErrInviterLeft
				}
			}
			if err != nil {
				return fmt.Errorf("check inviter membership: %w", err)
			}
		}

		now := time.Now().UTC()
		if _, err := tx.ExecContext(ctx,
			"UPDATE group_invitations SET status = ?, responded_at = ? WHERE id = ?",
			string(models.InvitationStatusAccepted), now, invitationID,
		); err != nil {
			return fmt.Errorf("mark invitation accepted: %w", err)
		}

		if err := r.insertMemberTx(ctx, tx, groupID, userID, now); err != nil {
			return err
		}

		invitation.Status = models.InvitationStatusAccepted
		invitation.RespondedAt = &now
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &invitation, nil
}

// =============================================================================
// Graduation
// =============================================================================

// foundingFlagTx locks the group row and reports whether members joining now
// are founding members (the group is still provisional). The lock serializes
// joins with graduation.
func foundingFlagTx(ctx context.Context, tx *sql.Tx, groupID string) (bool, error) {
	var status string
	err := tx.QueryRowContext(ctx, "SELECT status FROM `groups` WHERE id = ? FOR UPDATE", groupID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrGroupNotFound
	}
	if err != nil {
		return false, fmt.Errorf("select group status for update: %w", err)
	}
	return status == string(models.GroupStatusProvisional), nil
}

// CheckAndGraduate checks if a provisional group has enough postcard-verified
// members to meet its founding threshold and graduates it to active status,
// promoting its verified founding members to admin.
// Returns true if the group was graduated, false if no action was taken.
func (r *GroupRepository) CheckAndGraduate(ctx context.Context, groupID string) (bool, error) {
	graduated := false
	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		var status string
		var groupThreshold sql.NullInt64
		err := tx.QueryRowContext(ctx,
			"SELECT status, founding_threshold FROM `groups` WHERE id = ? FOR UPDATE", groupID,
		).Scan(&status, &groupThreshold)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGroupNotFound
		}
		if err != nil {
			return fmt.Errorf("select group for update: %w", err)
		}
		if status != string(models.GroupStatusProvisional) {
			return nil
		}

		var threshold int
		if groupThreshold.Valid {
			threshold = int(groupThreshold.Int64)
		} else {
			var value string
			err := tx.QueryRowContext(ctx,
				"SELECT config_value FROM platform_config WHERE config_key = ?", "group_founding_threshold",
			).Scan(&value)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("get default founding threshold: %w",
					fmt.Errorf("platform config key not found: %s", "group_founding_threshold"))
			}
			if err != nil {
				return fmt.Errorf("get default founding threshold: %w", err)
			}
			threshold, err = strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("get founding threshold: invalid founding threshold value: %w", err)
			}
		}

		rows, err := tx.QueryContext(ctx, `
			SELECT gm.user_id, gm.is_founding_member
			FROM group_members gm
			JOIN users u ON u.id = gm.user_id
			WHERE gm.group_id = ? AND u.postcard_verified = TRUE
		`, groupID)
		if err != nil {
			return fmt.Errorf("get verified members: %w", err)
		}
		defer func() { _ = rows.Close() }()

		verifiedCount := 0
		var foundingUserIDs []string
		for rows.Next() {
			var uid string
			var founding bool
			if err := rows.Scan(&uid, &founding); err != nil {
				return fmt.Errorf("scan verified member: %w", err)
			}
			verifiedCount++
			if founding {
				foundingUserIDs = append(foundingUserIDs, uid)
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate verified members: %w", err)
		}
		_ = rows.Close()

		if verifiedCount < threshold {
			return nil
		}

		if _, err := tx.ExecContext(ctx,
			"UPDATE `groups` SET status = 'active', graduated_at = NOW() WHERE id = ?", groupID,
		); err != nil {
			return fmt.Errorf("graduate group: %w", err)
		}

		secretRepo := NewEncryptedSecretRepository(r.db)
		for _, userID := range foundingUserIDs {
			if _, err := tx.ExecContext(ctx,
				"UPDATE group_members SET is_admin = TRUE WHERE group_id = ? AND user_id = ?",
				groupID, userID,
			); err != nil {
				return fmt.Errorf("promote founding member %s: %w", userID, err)
			}
			if err := secretRepo.InsertMembershipPlaceholders(ctx, tx, userID, groupID); err != nil {
				return fmt.Errorf("insert membership placeholders for user %s: %w", userID, err)
			}
		}

		graduated = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return graduated, nil
}

// =============================================================================
// GetMember
// =============================================================================

// GetMember retrieves a single group member record.
// Returns nil, nil if the user is not a member (not an error).
func (r *GroupRepository) GetMember(ctx context.Context, groupID, userID string) (*models.GroupMember, error) {
	// #nosec G202 -- notBannedPredicate is a constant SQL fragment; all values are bound with ?
	query := `
		SELECT gm.id, gm.group_id, gm.user_id, gm.is_admin, gm.is_founding_member, gm.trust_level, gm.joined_at
		FROM group_members gm
		WHERE gm.group_id = ? AND gm.user_id = ? AND ` + notBannedPredicate + `
	`

	member := &models.GroupMember{}
	err := r.db.QueryRowContext(ctx, query, groupID, userID).Scan(
		&member.ID, &member.GroupID, &member.UserID,
		&member.IsAdmin, &member.IsFoundingMember,
		&member.TrustLevel, &member.JoinedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return member, nil
}

// GetUserGroups returns all groups the user is a member of
func (r *GroupRepository) GetUserGroups(ctx context.Context, userID string) ([]*models.Group, error) {
	query := `
		SELECT g.id, g.name, g.description, g.status, g.visibility, g.founding_threshold, g.created_by, g.created_at, g.updated_at, g.graduated_at
		FROM ` + "`groups`" + ` g
		INNER JOIN group_members gm ON g.id = gm.group_id
		WHERE gm.user_id = ?
	`

	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var groups []*models.Group
	for rows.Next() {
		group := &models.Group{}
		err := rows.Scan(
			&group.ID, &group.Name, &group.Description,
			&group.Status, &group.Visibility, &group.FoundingThreshold,
			&group.CreatedBy, &group.CreatedAt, &group.UpdatedAt, &group.GraduatedAt,
		)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}

	return groups, rows.Err()
}

// =============================================================================
// Trust Vouches
// =============================================================================

// CreateTrustVouch records a trust vouch from one member to another.
// If the vouched user reaches the group's trusted_vouch_threshold, they are
// automatically promoted to trust_level='trusted'.
func (r *GroupRepository) CreateTrustVouch(ctx context.Context, groupID, voucherUserID, vouchedUserID string) error {
	if voucherUserID == vouchedUserID {
		return ErrSelfVouch
	}

	err := r.db.Transaction(ctx, func(tx *sql.Tx) error {
		// Lock the group row and read the threshold first, so a concurrent
		// threshold change is serialized with this vouch.
		var threshold int
		err := tx.QueryRowContext(ctx,
			"SELECT trusted_vouch_threshold FROM `groups` WHERE id = ? FOR UPDATE",
			groupID,
		).Scan(&threshold)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotTrustedOrAdmin
		}
		if err != nil {
			return fmt.Errorf("get threshold: %w", err)
		}

		// Verify both users are members and voucher is trusted or admin
		var voucherTrustLevel string
		var voucherIsAdmin bool
		err = tx.QueryRowContext(ctx,
			"SELECT trust_level, is_admin FROM group_members WHERE group_id = ? AND user_id = ?",
			groupID, voucherUserID,
		).Scan(&voucherTrustLevel, &voucherIsAdmin)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotTrustedOrAdmin
		}
		if err != nil {
			return fmt.Errorf("check voucher membership: %w", err)
		}

		if voucherTrustLevel != "trusted" && !voucherIsAdmin {
			return ErrNotTrustedOrAdmin
		}

		// Verify vouched user is a member
		var vouchedExists bool
		err = tx.QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM group_members WHERE group_id = ? AND user_id = ?)",
			groupID, vouchedUserID,
		).Scan(&vouchedExists)
		if err != nil {
			return fmt.Errorf("check vouched membership: %w", err)
		}
		if !vouchedExists {
			return ErrGroupNotFound
		}

		// Insert the vouch
		vouchID := uuid.New().String()
		_, err = tx.ExecContext(ctx,
			"INSERT INTO group_trust_vouches (id, group_id, voucher_user_id, vouched_user_id, created_at) VALUES (?, ?, ?, ?, ?)",
			vouchID, groupID, voucherUserID, vouchedUserID, time.Now().UTC(),
		)
		if err != nil {
			if strings.Contains(err.Error(), "Duplicate entry") {
				return ErrAlreadyVouched
			}
			return fmt.Errorf("insert trust vouch: %w", err)
		}

		// Count vouches for the vouched user
		var vouchCount int
		err = tx.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM group_trust_vouches WHERE group_id = ? AND vouched_user_id = ?",
			groupID, vouchedUserID,
		).Scan(&vouchCount)
		if err != nil {
			return fmt.Errorf("count vouches: %w", err)
		}

		// Promote if threshold met
		if vouchCount >= threshold {
			return r.promoteToTrusted(ctx, tx, groupID, vouchedUserID)
		}

		return nil
	})

	return err
}

// notBannedPredicate holds for a group_members row (alias gm) whose user has no ban in the
// row's group. A ban and a membership should not coexist; access checks enforce it anyway.
const notBannedPredicate = `NOT EXISTS (SELECT 1 FROM group_blocked_users gbu WHERE gbu.group_id = gm.group_id AND gbu.user_id = gm.user_id)`

// residentTierPredicate selects group members who are postcard-verified and hold a verified
// area membership in one of the group's regions or below it. The region hierarchy has at most
// six levels (city_block up to state), so the ancestors are joined explicitly rather than recursively.
const residentTierPredicate = `(` + notBannedPredicate + `
	AND EXISTS (SELECT 1 FROM users WHERE users.id = gm.user_id AND users.postcard_verified = TRUE)
	AND EXISTS (
		SELECT 1 FROM user_regions ur
		INNER JOIN geographic_regions r0 ON r0.id = ur.region_id
		LEFT JOIN geographic_regions r1 ON r1.id = r0.parent_region_id
		LEFT JOIN geographic_regions r2 ON r2.id = r1.parent_region_id
		LEFT JOIN geographic_regions r3 ON r3.id = r2.parent_region_id
		LEFT JOIN geographic_regions r4 ON r4.id = r3.parent_region_id
		LEFT JOIN geographic_regions r5 ON r5.id = r4.parent_region_id
		INNER JOIN group_regions gr ON gr.region_id IN (r0.id, r1.id, r2.id, r3.id, r4.id, r5.id)
		WHERE ur.user_id = gm.user_id AND ur.verification_status = 'verified'
			AND gr.group_id = gm.group_id))`

// ResidentRecipientEligibleSQL is a constant SQL condition that holds when the user in
// esk_user_col may hold a key for a Resident chat 'sg' owned by a group: a non-superuser member of
// the owning group who meets the Resident predicate. Non-Resident or ownerless chats always pass.
// Callers must be joined to signal_groups as sg and supply the key-row user column.
func ResidentRecipientEligibleSQL(userCol string) string {
	return "(sg.id IS NULL OR sg.access_tier <> 'resident' OR sg.owner_group_id IS NULL OR EXISTS (" +
		"SELECT 1 FROM group_members gm WHERE gm.group_id = sg.owner_group_id AND gm.user_id = " + userCol +
		" AND NOT EXISTS (SELECT 1 FROM users su WHERE su.id = gm.user_id AND su.is_superuser = TRUE) AND " +
		residentTierPredicate + "))"
}

// GroupTierMembershipPredicate returns a SQL WHERE clause fragment for filtering group members
// who meet the access tier requirement. Returns error for open tier (not encrypted).
// Uses 'gm' as the group_members table alias and assumes users table is available in the query.
func GroupTierMembershipPredicate(tier models.AccessTier) (string, error) {
	switch tier {
	case models.AccessTierResident:
		return residentTierPredicate, nil
	case models.AccessTierMember:
		return "(gm.user_id IS NOT NULL AND " + notBannedPredicate + ")", nil
	case models.AccessTierTrusted:
		return "((gm.trust_level = 'trusted' OR gm.is_admin = TRUE) AND " + notBannedPredicate + ")", nil
	case models.AccessTierAdminOnly:
		return "(gm.is_admin = TRUE AND " + notBannedPredicate + ")", nil
	case models.AccessTierOpen:
		return "", fmt.Errorf("open tier does not require membership predicate (not encrypted)")
	default:
		return "", fmt.Errorf("unknown access tier: %s", tier)
	}
}

// IsVerifiedResidentMember reports whether the user is a group member who meets the Resident
// tier predicate (postcard-verified with a verified area membership in the group's area).
// Returns false for a non-member.
func (r *GroupRepository) IsVerifiedResidentMember(ctx context.Context, groupID, userID string) (bool, error) {
	// #nosec G202 -- residentTierPredicate is a constant SQL fragment; all values are bound with ?
	query := "SELECT EXISTS (SELECT 1 FROM group_members gm WHERE gm.group_id = ? AND gm.user_id = ? AND " + residentTierPredicate + ")"
	var ok bool
	if err := r.db.QueryRowContext(ctx, query, groupID, userID).Scan(&ok); err != nil {
		return false, err
	}
	return ok, nil
}

// IsResidentChatRecipientEligibleTx reports whether the user may hold a key for a Resident chat
// owned by the group: a non-superuser member of the group who meets the Resident predicate.
func (r *GroupRepository) IsResidentChatRecipientEligibleTx(ctx context.Context, tx *sql.Tx, groupID, userID string) (bool, error) {
	// #nosec G202 -- residentTierPredicate is a constant SQL fragment; all values are bound with ?
	query := "SELECT EXISTS (SELECT 1 FROM group_members gm WHERE gm.group_id = ? AND gm.user_id = ?" +
		" AND NOT EXISTS (SELECT 1 FROM users su WHERE su.id = gm.user_id AND su.is_superuser = TRUE) AND " +
		residentTierPredicate + ")"
	var ok bool
	if err := tx.QueryRowContext(ctx, query, groupID, userID).Scan(&ok); err != nil {
		return false, err
	}
	return ok, nil
}

// GetTrustVouchCount returns the number of trust vouches a user has received in a group.
func (r *GroupRepository) GetTrustVouchCount(ctx context.Context, groupID, userID string) (int, error) {
	query := "SELECT COUNT(*) FROM group_trust_vouches WHERE group_id = ? AND vouched_user_id = ?"
	var count int
	err := r.db.QueryRowContext(ctx, query, groupID, userID).Scan(&count)
	return count, err
}

// ListTrustVouchesForUser returns all trust vouches received by a user in a group.
func (r *GroupRepository) ListTrustVouchesForUser(ctx context.Context, groupID, userID string) ([]models.GroupTrustVouch, error) {
	query := `
		SELECT id, group_id, voucher_user_id, vouched_user_id, created_at
		FROM group_trust_vouches
		WHERE group_id = ? AND vouched_user_id = ?
		ORDER BY created_at
	`

	rows, err := r.db.QueryContext(ctx, query, groupID, userID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var vouches []models.GroupTrustVouch
	for rows.Next() {
		var vouch models.GroupTrustVouch
		if err := rows.Scan(
			&vouch.ID, &vouch.GroupID, &vouch.VoucherUserID,
			&vouch.VouchedUserID, &vouch.CreatedAt,
		); err != nil {
			return nil, err
		}
		vouches = append(vouches, vouch)
	}

	return vouches, rows.Err()
}

// =============================================================================
// Access Tier Enforcement
// =============================================================================

// UserMeetsAccessTier checks if a user meets the access tier requirement for a signal group.
// memberInfo should be nil if user is not a member.
func UserMeetsAccessTier(
	tier models.AccessTier,
	isAuthenticated bool,
	isVerifiedResident bool,
	memberInfo *models.GroupMember,
) bool {
	switch tier {
	case models.AccessTierOpen:
		return isAuthenticated
	case models.AccessTierResident:
		return memberInfo != nil && isVerifiedResident
	case models.AccessTierMember:
		return memberInfo != nil
	case models.AccessTierTrusted:
		return memberInfo != nil && (memberInfo.TrustLevel == "trusted" || memberInfo.IsAdmin)
	case models.AccessTierAdminOnly:
		return memberInfo != nil && memberInfo.IsAdmin
	default:
		return false
	}
}

// =============================================================================
// Group Resources
// =============================================================================

// CreateResource creates a new resource link for a group.
func (r *GroupRepository) CreateResource(ctx context.Context, groupID, createdBy string, req *models.CreateResourceRequest) (*models.GroupResource, error) {
	resourceID := uuid.New().String()

	var description *string
	if req.Description != "" {
		description = &req.Description
	}

	query := `
		INSERT INTO group_resources (id, group_id, title, url, description, access_tier, created_by)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`
	_, err := r.db.ExecContext(ctx, query,
		resourceID, groupID, req.Title, req.URL, description, req.AccessTier, createdBy,
	)
	if err != nil {
		return nil, fmt.Errorf("insert group resource: %w", err)
	}

	return r.GetResource(ctx, resourceID)
}

// GetResource retrieves a single resource by ID.
func (r *GroupRepository) GetResource(ctx context.Context, id string) (*models.GroupResource, error) {
	query := `
		SELECT id, group_id, title, url, description, access_tier, created_by, created_at, updated_at
		FROM group_resources
		WHERE id = ?
	`
	var resource models.GroupResource
	err := r.db.QueryRowContext(ctx, query, id).Scan(
		&resource.ID, &resource.GroupID, &resource.Title, &resource.URL,
		&resource.Description, &resource.AccessTier, &resource.CreatedBy,
		&resource.CreatedAt, &resource.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrResourceNotFound
		}
		return nil, fmt.Errorf("get group resource: %w", err)
	}
	return &resource, nil
}

// ListResources returns all resources for a group, ordered by created_at.
func (r *GroupRepository) ListResources(ctx context.Context, groupID string) ([]models.GroupResource, error) {
	query := `
		SELECT id, group_id, title, url, description, access_tier, created_by, created_at, updated_at
		FROM group_resources
		WHERE group_id = ?
		ORDER BY created_at, id
	`
	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, fmt.Errorf("list group resources: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var resources []models.GroupResource
	for rows.Next() {
		var resource models.GroupResource
		if err := rows.Scan(
			&resource.ID, &resource.GroupID, &resource.Title, &resource.URL,
			&resource.Description, &resource.AccessTier, &resource.CreatedBy,
			&resource.CreatedAt, &resource.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan group resource: %w", err)
		}
		resources = append(resources, resource)
	}
	return resources, rows.Err()
}

// UpdateResource updates a resource's fields. Only non-nil fields are updated.
func (r *GroupRepository) UpdateResource(ctx context.Context, id string, req *models.UpdateResourceRequest) error {
	var setClauses []string
	var args []interface{}

	if req.Title != nil {
		setClauses = append(setClauses, "title = ?")
		args = append(args, *req.Title)
	}
	if req.URL != nil {
		setClauses = append(setClauses, "url = ?")
		args = append(args, *req.URL)
	}
	if req.Description != nil {
		setClauses = append(setClauses, "description = ?")
		args = append(args, *req.Description)
	}
	if req.AccessTier != nil {
		setClauses = append(setClauses, "access_tier = ?")
		args = append(args, *req.AccessTier)
	}

	if len(setClauses) == 0 {
		return nil
	}

	args = append(args, id)
	query := "UPDATE group_resources SET " + strings.Join(setClauses, ", ") + " WHERE id = ?"
	result, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update group resource: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("update group resource rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return ErrResourceNotFound
	}
	return nil
}

// DeleteResource deletes a resource by ID.
func (r *GroupRepository) DeleteResource(ctx context.Context, id string) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		return r.DeleteResourceTx(ctx, tx, id)
	})
}

// DeleteResourceTx deletes a resource by ID on tx. It returns ErrResourceNotFound
// when no row matched.
// The caller holds the locks docs/LOCKING.md requires and runs no non-locking read in the transaction before calling it.
func (r *GroupRepository) DeleteResourceTx(ctx context.Context, tx *sql.Tx, id string) error {
	result, err := tx.ExecContext(ctx, "DELETE FROM group_resources WHERE id = ?", id)
	if err != nil {
		return fmt.Errorf("delete group resource: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete group resource rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return ErrResourceNotFound
	}
	return nil
}

// BlockGroup creates a block from blockerGroupID to blockedGroupID.
func (r *GroupRepository) BlockGroup(ctx context.Context, blockerGroupID, blockedGroupID string) error {
	if blockerGroupID == blockedGroupID {
		return ErrCannotBlockSelf
	}

	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		return r.BlockGroupTx(ctx, tx, blockerGroupID, blockedGroupID)
	})
}

// BlockGroupTx creates a block from blockerGroupID to blockedGroupID on tx, evicts
// the blocked group from every connection the two share, and declines pending
// formation proposals that include both.
// The caller holds the locks docs/LOCKING.md requires and runs no non-locking read in the transaction before calling it.
// The caller locks both groups, then every connection they share in ID order,
// before any later lock.
func (r *GroupRepository) BlockGroupTx(ctx context.Context, tx *sql.Tx, blockerGroupID, blockedGroupID string) error {
	if blockerGroupID == blockedGroupID {
		return ErrCannotBlockSelf
	}

	id := uuid.New().String()
	_, err := tx.ExecContext(ctx,
		`INSERT INTO group_blocks (id, blocker_group_id, blocked_group_id) VALUES (?, ?, ?)`,
		id, blockerGroupID, blockedGroupID,
	)
	if err != nil {
		if strings.Contains(err.Error(), "Duplicate entry") {
			return ErrGroupAlreadyBlocked
		}
		return fmt.Errorf("block group: %w", err)
	}

	// Sever the connection edge directly: remove the blocked group from every
	// connection the blocker also belongs to (a single block is enough — we do
	// not wait for a unanimous block). Dissolve connections that fall below two
	// members.
	if err := evictBlockedFromSharedConnectionsTx(ctx, tx, blockerGroupID, blockedGroupID, r.db); err != nil {
		return err
	}

	// Decline pending formation proposals that include both groups
	return declineFormationProposalsWithBothGroupsTx(ctx, tx, blockerGroupID, blockedGroupID)
}

// declineFormationProposalsWithBothGroupsTx declines pending formation proposals
// that include both the blocker and blocked groups.
func declineFormationProposalsWithBothGroupsTx(ctx context.Context, tx *sql.Tx, blockerGroupID, blockedGroupID string) error {
	// Find formation proposals (connection_id IS NULL) that have both groups pending
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT cp.id
		FROM connection_proposals cp
		WHERE cp.connection_id IS NULL AND cp.proposal_type = 'formation' AND cp.status = 'pending'
		AND EXISTS (
			SELECT 1 FROM connection_proposal_groups cpg1
			WHERE cpg1.proposal_id = cp.id AND cpg1.group_id = ?
		)
		AND EXISTS (
			SELECT 1 FROM connection_proposal_groups cpg2
			WHERE cpg2.proposal_id = cp.id AND cpg2.group_id = ?
		)
	`, blockerGroupID, blockedGroupID)
	if err != nil {
		return fmt.Errorf("find formation proposals with both groups: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var proposalIDs []string
	for rows.Next() {
		var pID string
		if scanErr := rows.Scan(&pID); scanErr != nil {
			return fmt.Errorf("scan proposal id: %w", scanErr)
		}
		proposalIDs = append(proposalIDs, pID)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return rowsErr
	}

	// Decline all found proposals
	for _, proposalID := range proposalIDs {
		_, err := tx.ExecContext(ctx,
			"UPDATE connection_proposals SET status = 'declined' WHERE id = ? AND status = 'pending'",
			proposalID,
		)
		if err != nil {
			return fmt.Errorf("decline formation proposal: %w", err)
		}
	}

	return nil
}

// evictBlockedFromSharedConnectionsTx removes blockedGroupID from every connection
// that blockerGroupID also belongs to, dissolving any that drop below two members.
func evictBlockedFromSharedConnectionsTx(ctx context.Context, tx *sql.Tx, blockerGroupID, blockedGroupID string, db *DB) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT cm_blocker.connection_id
		FROM connection_members cm_blocker
		JOIN connection_members cm_blocked
			ON cm_blocker.connection_id = cm_blocked.connection_id
		WHERE cm_blocker.group_id = ? AND cm_blocked.group_id = ?
		ORDER BY cm_blocker.connection_id
	`, blockerGroupID, blockedGroupID)
	if err != nil {
		return fmt.Errorf("find shared connections: %w", err)
	}
	var connectionIDs []string
	for rows.Next() {
		var cid string
		if scanErr := rows.Scan(&cid); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan shared connection: %w", scanErr)
		}
		connectionIDs = append(connectionIDs, cid)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		_ = rows.Close()
		return rowsErr
	}
	_ = rows.Close()

	for _, connectionID := range connectionIDs {
		if err := removeGroupFromConnectionTx(ctx, tx, db, connectionID, blockedGroupID); err != nil {
			return fmt.Errorf("remove blocked group from connection: %w", err)
		}
	}
	return nil
}

// UnblockGroup removes a block from blockerGroupID to blockedGroupID.
func (r *GroupRepository) UnblockGroup(ctx context.Context, blockerGroupID, blockedGroupID string) error {
	return r.db.Transaction(ctx, func(tx *sql.Tx) error {
		return r.UnblockGroupTx(ctx, tx, blockerGroupID, blockedGroupID)
	})
}

// UnblockGroupTx removes a block from blockerGroupID to blockedGroupID on tx. It
// returns ErrGroupNotFound when no block matched.
// The caller holds the locks docs/LOCKING.md requires and runs no non-locking read in the transaction before calling it.
func (r *GroupRepository) UnblockGroupTx(ctx context.Context, tx *sql.Tx, blockerGroupID, blockedGroupID string) error {
	result, err := tx.ExecContext(ctx,
		"DELETE FROM group_blocks WHERE blocker_group_id = ? AND blocked_group_id = ?",
		blockerGroupID, blockedGroupID,
	)
	if err != nil {
		return fmt.Errorf("unblock group: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("unblock group rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return ErrGroupNotFound
	}
	return nil
}

// IsGroupBlocked checks if blockerGroupID has blocked blockedGroupID.
func (r *GroupRepository) IsGroupBlocked(ctx context.Context, blockerGroupID, blockedGroupID string) (bool, error) {
	query := "SELECT EXISTS(SELECT 1 FROM group_blocks WHERE blocker_group_id = ? AND blocked_group_id = ?)"
	var exists bool
	err := r.db.QueryRowContext(ctx, query, blockerGroupID, blockedGroupID).Scan(&exists)
	return exists, err
}

// ListBlockedGroups returns all groups blocked by the given group.
func (r *GroupRepository) ListBlockedGroups(ctx context.Context, groupID string) ([]models.Group, error) {
	query := `
		SELECT g.id, g.name, g.description, g.status, g.visibility, g.founding_threshold,
			g.trusted_vouch_threshold, g.discoverable_by_unverified, g.show_address_verification,
			g.school_id, g.created_by, g.created_at, g.updated_at, g.graduated_at
		FROM group_blocks gb
		JOIN ` + "`groups`" + ` g ON g.id = gb.blocked_group_id
		WHERE gb.blocker_group_id = ?
		ORDER BY gb.created_at DESC
	`

	rows, err := r.db.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, fmt.Errorf("list blocked groups: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var groups []models.Group
	for rows.Next() {
		var g models.Group
		err := rows.Scan(
			&g.ID, &g.Name, &g.Description, &g.Status, &g.Visibility, &g.FoundingThreshold,
			&g.TrustedVouchThreshold, &g.DiscoverableByUnverified,
			&g.ShowAddressVerification, &g.SchoolID,
			&g.CreatedBy, &g.CreatedAt, &g.UpdatedAt, &g.GraduatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scan blocked group: %w", err)
		}
		groups = append(groups, g)
	}
	return groups, rows.Err()
}

// =============================================================================
// Per-Group User Bans
// =============================================================================

// BlockUser bans a user from a group. blockedBy/reason are optional.
func (r *GroupRepository) BlockUser(ctx context.Context, groupID, userID string, blockedBy *string, reason *string) error {
	id := uuid.New().String()
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO group_blocked_users (id, group_id, user_id, blocked_by, reason) VALUES (?, ?, ?, ?, ?)`,
		id, groupID, userID, blockedBy, reason,
	)
	if err != nil {
		if strings.Contains(err.Error(), "Duplicate entry") {
			return nil // already blocked — idempotent
		}
		return fmt.Errorf("block user: %w", err)
	}
	return nil
}

// BlockAndRemoveMember bans a user and removes any current membership in one
// transaction, so a ban can never leave the user blocked-but-still-a-member if the
// removal fails. The block insert is idempotent (duplicate ban → no-op).
// Also revokes the user's encrypted secret keys and flags survivors for rotation.
func (r *GroupRepository) BlockAndRemoveMember(ctx context.Context, groupID, userID string, blockedBy *string, reason *string) error {
	return r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		userIDs := []string{userID}
		if blockedBy != nil {
			userIDs = append(userIDs, *blockedBy)
		}
		if err := lockGroupAndUsers(ctx, tx, groupID, userIDs...); err != nil {
			return err
		}
		return r.BlockAndRemoveMemberTx(ctx, tx, groupID, userID, blockedBy, reason)
	})
}

// BlockAndRemoveMemberTx bans a user, removes any current membership and revokes
// the user's group secret keys on tx. The block insert is idempotent.
// The caller holds the locks docs/LOCKING.md requires and runs no non-locking read in the transaction before calling it.
func (r *GroupRepository) BlockAndRemoveMemberTx(ctx context.Context, tx *sql.Tx, groupID, userID string, blockedBy *string, reason *string) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO group_blocked_users (id, group_id, user_id, blocked_by, reason) VALUES (?, ?, ?, ?, ?)`,
		uuid.New().String(), groupID, userID, blockedBy, reason,
	)
	if err != nil && !strings.Contains(err.Error(), "Duplicate entry") {
		return fmt.Errorf("block user: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM group_members WHERE group_id = ? AND user_id = ?",
		groupID, userID,
	); err != nil {
		return fmt.Errorf("remove member: %w", err)
	}
	if _, err := r.CancelPendingInvitationsFromSenderTx(ctx, tx, groupID, userID); err != nil {
		return err
	}
	if _, err := r.CancelPendingInvitationsToUserTx(ctx, tx, groupID, userID); err != nil {
		return err
	}
	if _, err := r.RevokeInviteLinksByCreatorTx(ctx, tx, groupID, userID); err != nil {
		return err
	}

	secretRepo := NewEncryptedSecretRepository(r.db)
	if err := secretRepo.RevokeGroupSecretKeysForUser(ctx, tx, groupID, userID); err != nil {
		return fmt.Errorf("revoke group keys: %w", err)
	}
	return nil
}

// UnblockUser lifts a user ban from a group.
func (r *GroupRepository) UnblockUser(ctx context.Context, groupID, userID string) error {
	return r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(ctx, tx, groupID); err != nil {
			if errors.Is(err, ErrLockTargetMissing) {
				return ErrGroupNotFound
			}
			return err
		}
		return r.UnblockUserTx(ctx, tx, groupID, userID)
	})
}

// UnblockUserTx lifts a user ban from a group on tx. It is a no-op when the user
// is not banned.
// The caller holds the locks docs/LOCKING.md requires and runs no non-locking read in the transaction before calling it.
func (r *GroupRepository) UnblockUserTx(ctx context.Context, tx *sql.Tx, groupID, userID string) error {
	_, err := tx.ExecContext(ctx,
		"DELETE FROM group_blocked_users WHERE group_id = ? AND user_id = ?",
		groupID, userID,
	)
	if err != nil {
		return fmt.Errorf("unblock user: %w", err)
	}
	return nil
}

// UnbanByIDTx lifts the ban with the given ID from the group on tx. It returns
// ErrBanNotFound when no row matches both IDs. Bans are kept for deleted accounts
// (user_id NULL), so this also lifts an orphaned ban.
// The caller holds the locks docs/LOCKING.md requires.
func (r *GroupRepository) UnbanByIDTx(ctx context.Context, tx *sql.Tx, groupID, banID string) error {
	return unbanByIDTx(ctx, tx, groupID, banID)
}

func unbanByIDTx(ctx context.Context, tx *sql.Tx, groupID, banID string) error {
	result, err := tx.ExecContext(ctx,
		"DELETE FROM group_blocked_users WHERE id = ? AND group_id = ?", banID, groupID)
	if err != nil {
		return fmt.Errorf("unban by id: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("unban by id: %w", err)
	}
	if n == 0 {
		return ErrBanNotFound
	}
	return nil
}

// IsUserBlockedFromGroup reports whether a user is banned from a group.
func (r *GroupRepository) IsUserBlockedFromGroup(ctx context.Context, groupID, userID string) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM group_blocked_users WHERE group_id = ? AND user_id = ?)",
		groupID, userID,
	).Scan(&exists)
	return exists, err
}

// =============================================================================
// Topic Board Methods
// =============================================================================

// DeriveRegionLabel walks the region hierarchy for a group's regions up to the
// state level and returns a comma-joined label of distinct state names.
func (r *GroupRepository) DeriveRegionLabel(ctx context.Context, groupID string) (string, error) {
	// Get the group's direct regions
	regionQuery := `
		SELECT gr2.id, gr2.name, gr2.region_type, gr2.parent_region_id
		FROM group_regions gr
		JOIN geographic_regions gr2 ON gr.region_id = gr2.id
		WHERE gr.group_id = ?
	`
	rows, err := r.db.QueryContext(ctx, regionQuery, groupID)
	if err != nil {
		return "", fmt.Errorf("query group regions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	type regionInfo struct {
		id             string
		name           string
		regionType     string
		parentRegionID *string
	}

	var regions []regionInfo
	for rows.Next() {
		var ri regionInfo
		if err := rows.Scan(&ri.id, &ri.name, &ri.regionType, &ri.parentRegionID); err != nil {
			return "", fmt.Errorf("scan group region: %w", err)
		}
		regions = append(regions, ri)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("iterate group regions: %w", err)
	}

	if len(regions) == 0 {
		return "Unknown", nil
	}

	// For each region, walk up the parent chain to find the state
	stateNames := make(map[string]bool)
	for _, region := range regions {
		current := region
		for {
			if current.regionType == "state" {
				stateNames[current.name] = true
				break
			}
			if current.parentRegionID == nil {
				// Reached root without finding a state
				break
			}
			// Fetch parent
			var parent regionInfo
			err := r.db.QueryRowContext(ctx,
				"SELECT id, name, region_type, parent_region_id FROM geographic_regions WHERE id = ?",
				*current.parentRegionID,
			).Scan(&parent.id, &parent.name, &parent.regionType, &parent.parentRegionID)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					break
				}
				return "", fmt.Errorf("query parent region: %w", err)
			}
			current = parent
		}
	}

	if len(stateNames) == 0 {
		return "Unknown", nil
	}

	// Sort for deterministic output
	var names []string
	for name := range stateNames {
		names = append(names, name)
	}
	// Simple sort — small cardinality
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	return strings.Join(names, ", "), nil
}

// CreateOrUpdatePosting creates or updates a topic board posting for a group.
// There is at most one posting per group (UPSERT via ON DUPLICATE KEY UPDATE).
func (r *GroupRepository) CreateOrUpdatePosting(ctx context.Context, groupID string, req *models.CreateTopicBoardPostingRequest) (*models.TopicBoardPostingWithTags, error) {
	autoLabel, err := r.DeriveRegionLabel(ctx, groupID)
	if err != nil {
		return nil, fmt.Errorf("derive region label: %w", err)
	}

	regionLabel := autoLabel
	if req.RegionLabel != nil && *req.RegionLabel != "" {
		regionLabel = *req.RegionLabel
	}

	postingID := uuid.New().String()

	var result *models.TopicBoardPostingWithTags

	err = r.db.Transaction(ctx, func(tx *sql.Tx) error {
		// Upsert the posting
		upsertQuery := `
			INSERT INTO topic_board_postings (id, group_id, region_label, auto_region_label, description, is_active)
			VALUES (?, ?, ?, ?, ?, TRUE)
			ON DUPLICATE KEY UPDATE
				region_label = VALUES(region_label),
				auto_region_label = VALUES(auto_region_label),
				description = VALUES(description),
				is_active = TRUE
		`
		_, err := tx.ExecContext(ctx, upsertQuery, postingID, groupID, regionLabel, autoLabel, req.Description)
		if err != nil {
			return fmt.Errorf("upsert posting: %w", err)
		}

		// Fetch the actual posting ID (could be existing if upserted)
		var actualPostingID string
		err = tx.QueryRowContext(ctx,
			"SELECT id FROM topic_board_postings WHERE group_id = ?", groupID,
		).Scan(&actualPostingID)
		if err != nil {
			return fmt.Errorf("fetch posting id: %w", err)
		}

		// Replace tags: delete all then insert new
		_, err = tx.ExecContext(ctx, "DELETE FROM topic_board_tags WHERE posting_id = ?", actualPostingID)
		if err != nil {
			return fmt.Errorf("delete existing tags: %w", err)
		}

		for _, tag := range req.Tags {
			_, err = tx.ExecContext(ctx,
				"INSERT INTO topic_board_tags (posting_id, tag) VALUES (?, ?)",
				actualPostingID, tag,
			)
			if err != nil {
				return fmt.Errorf("insert tag %q: %w", tag, err)
			}
		}

		// Fetch the result
		posting := &models.TopicBoardPostingWithTags{}
		err = tx.QueryRowContext(ctx,
			"SELECT id, group_id, region_label, auto_region_label, description, is_active, created_at, updated_at FROM topic_board_postings WHERE group_id = ?",
			groupID,
		).Scan(
			&posting.ID, &posting.GroupID, &posting.RegionLabel,
			&posting.AutoRegionLabel, &posting.Description, &posting.IsActive,
			&posting.CreatedAt, &posting.UpdatedAt,
		)
		if err != nil {
			return fmt.Errorf("fetch created posting: %w", err)
		}

		posting.Tags = req.Tags
		result = posting
		return nil
	})

	if err != nil {
		return nil, err
	}
	return result, nil
}

// GetPosting retrieves a topic board posting with tags for a given group.
func (r *GroupRepository) GetPosting(ctx context.Context, groupID string) (*models.TopicBoardPostingWithTags, error) {
	posting := &models.TopicBoardPostingWithTags{}
	err := r.db.QueryRowContext(ctx,
		"SELECT id, group_id, region_label, auto_region_label, description, is_active, created_at, updated_at FROM topic_board_postings WHERE group_id = ?",
		groupID,
	).Scan(
		&posting.ID, &posting.GroupID, &posting.RegionLabel,
		&posting.AutoRegionLabel, &posting.Description, &posting.IsActive,
		&posting.CreatedAt, &posting.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrTopicBoardPostingNotFound
		}
		return nil, fmt.Errorf("get posting: %w", err)
	}

	// Fetch tags
	tagRows, err := r.db.QueryContext(ctx,
		"SELECT tag FROM topic_board_tags WHERE posting_id = ? ORDER BY tag",
		posting.ID,
	)
	if err != nil {
		return nil, fmt.Errorf("get posting tags: %w", err)
	}
	defer func() { _ = tagRows.Close() }()

	var tags []string
	for tagRows.Next() {
		var tag string
		if err := tagRows.Scan(&tag); err != nil {
			return nil, fmt.Errorf("scan posting tag: %w", err)
		}
		tags = append(tags, tag)
	}
	if err := tagRows.Err(); err != nil {
		return nil, fmt.Errorf("iterate posting tags: %w", err)
	}
	if tags == nil {
		tags = []string{}
	}
	posting.Tags = tags

	return posting, nil
}

// RemovePosting deletes a topic board posting for a group.
// The CASCADE on topic_board_tags handles tag cleanup.
func (r *GroupRepository) RemovePosting(ctx context.Context, groupID string) error {
	result, err := r.db.ExecContext(ctx,
		"DELETE FROM topic_board_postings WHERE group_id = ?", groupID,
	)
	if err != nil {
		return fmt.Errorf("remove posting: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("remove posting rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return ErrTopicBoardPostingNotFound
	}
	return nil
}

// BrowsePostings returns active topic board postings, optionally filtered by tag,
// excluding postings from groups blocked by browsingGroupID.
// Results are returned in random order, paginated with limit/offset.
// No total count is returned by design.
func (r *GroupRepository) BrowsePostings(ctx context.Context, topicTag string, browsingGroupID string, limit, offset int) ([]models.TopicBoardPostingWithTags, error) {
	var query string
	var args []interface{}

	if topicTag != "" {
		query = `
			SELECT DISTINCT p.id, p.group_id, p.region_label, p.auto_region_label, p.description,
				p.is_active, p.created_at, p.updated_at
			FROM topic_board_postings p
			JOIN topic_board_tags t ON p.id = t.posting_id
			LEFT JOIN group_blocks gb ON gb.blocker_group_id = ? AND gb.blocked_group_id = p.group_id
			WHERE p.is_active = TRUE
				AND t.tag = ?
				AND gb.id IS NULL
				AND p.group_id != ?
			ORDER BY MD5(CONCAT(p.id, CURDATE()))
			LIMIT ? OFFSET ?
		`
		args = []interface{}{browsingGroupID, topicTag, browsingGroupID, limit, offset}
	} else {
		query = `
			SELECT p.id, p.group_id, p.region_label, p.auto_region_label, p.description,
				p.is_active, p.created_at, p.updated_at
			FROM topic_board_postings p
			LEFT JOIN group_blocks gb ON gb.blocker_group_id = ? AND gb.blocked_group_id = p.group_id
			WHERE p.is_active = TRUE
				AND gb.id IS NULL
				AND p.group_id != ?
			ORDER BY MD5(CONCAT(p.id, CURDATE()))
			LIMIT ? OFFSET ?
		`
		args = []interface{}{browsingGroupID, browsingGroupID, limit, offset}
	}

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("browse postings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var postings []models.TopicBoardPostingWithTags
	for rows.Next() {
		var posting models.TopicBoardPostingWithTags
		if err := rows.Scan(
			&posting.ID, &posting.GroupID, &posting.RegionLabel,
			&posting.AutoRegionLabel, &posting.Description, &posting.IsActive,
			&posting.CreatedAt, &posting.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan posting: %w", err)
		}
		postings = append(postings, posting)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate postings: %w", err)
	}

	// Fetch tags for each posting
	for i := range postings {
		tagRows, err := r.db.QueryContext(ctx,
			"SELECT tag FROM topic_board_tags WHERE posting_id = ? ORDER BY tag",
			postings[i].ID,
		)
		if err != nil {
			return nil, fmt.Errorf("get browse posting tags: %w", err)
		}

		var tags []string
		for tagRows.Next() {
			var tag string
			if err := tagRows.Scan(&tag); err != nil {
				_ = tagRows.Close()
				return nil, fmt.Errorf("scan browse posting tag: %w", err)
			}
			tags = append(tags, tag)
		}
		_ = tagRows.Close()
		if err := tagRows.Err(); err != nil {
			return nil, fmt.Errorf("iterate browse posting tags: %w", err)
		}
		if tags == nil {
			tags = []string{}
		}
		postings[i].Tags = tags
	}

	if postings == nil {
		postings = []models.TopicBoardPostingWithTags{}
	}

	return postings, nil
}
