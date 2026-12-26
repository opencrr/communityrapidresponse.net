package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// ErrLockTargetMissing is returned by the ordered lock helpers when an ID has no row.
var ErrLockTargetMissing = errors.New("lock target missing")

const eligibleAdminsSelect = `
	SELECT STRAIGHT_JOIN gm.user_id
	FROM group_members gm
	JOIN users u ON u.id = gm.user_id
	LEFT JOIN group_blocked_users gbu ON gbu.group_id = gm.group_id AND gbu.user_id = gm.user_id
	WHERE gm.group_id = ?
	  AND gm.is_admin = TRUE
	  AND u.is_blocked = FALSE
	  AND u.deleted_at IS NULL
	  AND u.is_superuser = FALSE
	  AND gbu.id IS NULL`

const (
	eligibleAdminsQuery     = eligibleAdminsSelect + ` ORDER BY gm.user_id`
	eligibleAdminsLockQuery = eligibleAdminsQuery + ` LOCK IN SHARE MODE`
	eligibleAdminOneQuery   = eligibleAdminsSelect + ` AND gm.user_id = ? ORDER BY gm.user_id LOCK IN SHARE MODE`
)

type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func scanIDs(rows *sql.Rows) ([]string, error) {
	defer func() { _ = rows.Close() }()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func queryIDs(ctx context.Context, q rowQuerier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanIDs(rows)
}

// EligibleAdminsTx returns the user IDs of the group's eligible admins, sorted
// ascending. An eligible admin is an is_admin member whose user is not blocked,
// not deleted, not a superuser, and who has no group_blocked_users row for the group.
//
// The caller must already hold, in this order:
//  1. the group's row lock, from LockGroupsTx;
//  2. the users row locks, from LockUsersTx, of every member with is_admin = TRUE,
//     eligible or not.
//
// The caller looks these IDs up before the transaction with AdminMemberIDs. If
// the set has changed once the locks are held, the caller restarts the transaction.
func EligibleAdminsTx(ctx context.Context, tx *sql.Tx, groupID string) ([]string, error) {
	return queryIDs(ctx, tx, eligibleAdminsLockQuery, groupID)
}

// IsEligibleAdminTx reports whether one user is an eligible admin of the group.
// The caller must hold the group's row lock and that user's users row lock.
func IsEligibleAdminTx(ctx context.Context, tx *sql.Tx, groupID, userID string) (bool, error) {
	ids, err := queryIDs(ctx, tx, eligibleAdminOneQuery, groupID, userID)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// IsEligibleAdmin is IsEligibleAdminTx without a transaction or lock, for read-only pages.
func (r *GroupRepository) IsEligibleAdmin(ctx context.Context, groupID, userID string) (bool, error) {
	ids, err := queryIDs(ctx, r.db, eligibleAdminsSelect+` AND gm.user_id = ?`, groupID, userID)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// AdminMemberIDs returns the user IDs of all is_admin members, sorted ascending,
// with no eligibility filter and no lock.
func (r *GroupRepository) AdminMemberIDs(ctx context.Context, groupID string) ([]string, error) {
	return queryIDs(ctx, r.db,
		`SELECT user_id FROM group_members WHERE group_id = ? AND is_admin = TRUE ORDER BY user_id`, groupID)
}

// EligibleAdmins is EligibleAdminsTx without a transaction or lock, for read-only pages.
func (r *GroupRepository) EligibleAdmins(ctx context.Context, groupID string) ([]string, error) {
	return queryIDs(ctx, r.db, eligibleAdminsQuery, groupID)
}

// AdminSets separates the admins counted toward the threshold from those who may vote.
type AdminSets struct {
	Counted []string
	Voting  []string
}

// NewAdminSets builds AdminSets. Counted is a copy of counted; Voting is counted
// without the excluded IDs. A proposal's target counts toward the threshold but
// cannot vote on it.
func NewAdminSets(counted []string, excludedFromVoting ...string) AdminSets {
	excluded := make(map[string]struct{}, len(excludedFromVoting))
	for _, id := range excludedFromVoting {
		excluded[id] = struct{}{}
	}
	s := AdminSets{
		Counted: append([]string{}, counted...),
		Voting:  make([]string, 0, len(counted)),
	}
	for _, id := range counted {
		if _, skip := excluded[id]; !skip {
			s.Voting = append(s.Voting, id)
		}
	}
	return s
}

// ConsensusThreshold is the group-governance approval threshold: max(2, counted/2 + 1).
// It deliberately does not use ConsensusConfig.RequiredVotes, which has a floor of 3
// and stays unchanged.
func ConsensusThreshold(counted int) int {
	return max(2, counted/2+1)
}

// CanReachThreshold reports whether enough admins can vote to reach the threshold.
func (s AdminSets) CanReachThreshold() bool {
	return len(s.Voting) >= ConsensusThreshold(len(s.Counted))
}

const (
	lockGroupsQuery      = "SELECT id FROM `groups` WHERE id = ? FOR UPDATE"
	lockConnectionsQuery = "SELECT id FROM connections WHERE id = ? FOR UPDATE"
	lockUsersQuery       = "SELECT id FROM users WHERE id = ? FOR UPDATE"
)

// LockGroupsTx locks the groups rows in ascending ID order. See docs/LOCKING.md.
func LockGroupsTx(ctx context.Context, tx *sql.Tx, groupIDs ...string) error {
	return lockOrdered(ctx, tx, "groups", lockGroupsQuery, groupIDs)
}

// LockConnectionsTx locks the connections rows in ascending ID order. See docs/LOCKING.md.
func LockConnectionsTx(ctx context.Context, tx *sql.Tx, connectionIDs ...string) error {
	return lockOrdered(ctx, tx, "connections", lockConnectionsQuery, connectionIDs)
}

// LockUsersTx locks the users rows in ascending ID order. See docs/LOCKING.md.
func LockUsersTx(ctx context.Context, tx *sql.Tx, userIDs ...string) error {
	return lockOrdered(ctx, tx, "users", lockUsersQuery, userIDs)
}

func lockOrdered(ctx context.Context, tx *sql.Tx, table, query string, ids []string) error {
	seen := make(map[string]struct{}, len(ids))
	sorted := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		sorted = append(sorted, id)
	}
	sort.Strings(sorted)
	for _, id := range sorted {
		var got string
		err := tx.QueryRowContext(ctx, query, id).Scan(&got)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s %s", ErrLockTargetMissing, table, id)
		}
		if err != nil {
			return fmt.Errorf("locking %s %s: %w", table, id, err)
		}
	}
	return nil
}
