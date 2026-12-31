package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const (
	groupHistoryDefaultLimit = 50
	groupHistoryMaxLimit     = 100
)

// GroupHistoryRepository reads and writes group_history.
type GroupHistoryRepository struct {
	db *DB
}

// NewGroupHistoryRepository creates a GroupHistoryRepository.
func NewGroupHistoryRepository(db *DB) *GroupHistoryRepository {
	return &GroupHistoryRepository{db: db}
}

// AddTx inserts a history entry. Callers write history in the same transaction as the action.
func (r *GroupHistoryRepository) AddTx(ctx context.Context, tx *sql.Tx, entry models.GroupHistoryEntry) error {
	if entry.ID == "" {
		entry.ID = uuid.New().String()
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO group_history (id, group_id, actor_user_id, actor_kind, action, target_type, target_id,
		                           proposal_id, hidden_from_user_id, hidden_from_fingerprint, created_at, group_deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.ID, entry.GroupID, entry.ActorUserID, entry.ActorKind, entry.Action, entry.TargetType, entry.TargetID,
		entry.ProposalID, entry.HiddenFromUserID, entry.HiddenFromFingerprint, entry.CreatedAt, entry.GroupDeletedAt)
	if err != nil {
		return fmt.Errorf("adding group history entry: %w", err)
	}
	return nil
}

// UnhideProposalTx makes every entry of the proposal visible to all viewers.
func (r *GroupHistoryRepository) UnhideProposalTx(ctx context.Context, tx *sql.Tx, proposalID string) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE group_history SET hidden_from_user_id = NULL, hidden_from_fingerprint = NULL WHERE proposal_id = ?`,
		proposalID)
	if err != nil {
		return fmt.Errorf("unhiding proposal history: %w", err)
	}
	return nil
}

// MarkGroupDeletedTx sets group_deleted_at on the group's entries that have none.
// Call it after the transaction's last history entry for the group. Entries added
// later have no `group_deleted_at`, so the purge would miss them.
func (r *GroupHistoryRepository) MarkGroupDeletedTx(ctx context.Context, tx *sql.Tx, groupID string) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE group_history SET group_deleted_at = ? WHERE group_id = ? AND group_deleted_at IS NULL`,
		time.Now().UTC(), groupID)
	if err != nil {
		return fmt.Errorf("marking group history deleted: %w", err)
	}
	return nil
}

// PurgeDeletedGroupsOlderThan deletes entries whose group_deleted_at is older than now minus age,
// in batches of 1,000. Entries with no group_deleted_at are never purged.
func (r *GroupHistoryRepository) PurgeDeletedGroupsOlderThan(ctx context.Context, age time.Duration) (int64, error) {
	return purgeInBatches(ctx, r.db, `DELETE FROM group_history WHERE group_deleted_at < ? LIMIT ?`, time.Now().UTC().Add(-age))
}

// purgeInBatches runs a "DELETE ... LIMIT ?" statement with the cutoff as its first argument
// until a batch is not full, and returns the number of rows deleted.
func purgeInBatches(ctx context.Context, db *DB, query string, cutoff time.Time) (int64, error) {
	const batchSize = 1000
	var total int64
	for {
		result, err := db.ExecContext(ctx, query, cutoff, batchSize)
		if err != nil {
			return total, fmt.Errorf("purging rows: %w", err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return total, fmt.Errorf("purging rows: %w", err)
		}
		total += n
		if n < batchSize {
			return total, nil
		}
	}
}

// ListForGroup returns the group's history newest first, leaving out entries hidden from the viewer.
// An empty viewerFingerprint matches nothing.
func (r *GroupHistoryRepository) ListForGroup(ctx context.Context, groupID, viewerUserID, viewerFingerprint string,
	before *models.GroupHistoryCursor, limit int) ([]models.GroupHistoryEntry, error) {
	limit = EffectiveGroupHistoryLimit(limit)
	query := `
		SELECT h.id, h.group_id, h.actor_user_id, u.username, h.actor_kind, h.action, h.target_type,
		       h.target_id, h.proposal_id, h.hidden_from_user_id, h.hidden_from_fingerprint,
		       h.created_at, h.group_deleted_at
		FROM group_history h
		LEFT JOIN users u ON u.id = h.actor_user_id AND u.deleted_at IS NULL
		WHERE h.group_id = ?
		  AND (h.hidden_from_user_id IS NULL OR h.hidden_from_user_id <> ?)
		  AND (? = '' OR h.hidden_from_fingerprint IS NULL OR h.hidden_from_fingerprint <> ?)`
	args := []any{groupID, viewerUserID, viewerFingerprint, viewerFingerprint}
	if before != nil {
		query += ` AND (h.created_at < ? OR (h.created_at = ? AND h.id < ?))`
		args = append(args, before.CreatedAt, before.CreatedAt, before.ID)
	}
	query += ` ORDER BY h.created_at DESC, h.id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("listing group history: %w", err)
	}
	defer func() { _ = rows.Close() }()

	entries := []models.GroupHistoryEntry{}
	for rows.Next() {
		var e models.GroupHistoryEntry
		if err := rows.Scan(&e.ID, &e.GroupID, &e.ActorUserID, &e.ActorUsername, &e.ActorKind, &e.Action,
			&e.TargetType, &e.TargetID, &e.ProposalID, &e.HiddenFromUserID, &e.HiddenFromFingerprint,
			&e.CreatedAt, &e.GroupDeletedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// EffectiveGroupHistoryLimit applies the default and the maximum page size.
func EffectiveGroupHistoryLimit(limit int) int {
	if limit <= 0 {
		return groupHistoryDefaultLimit
	}
	if limit > groupHistoryMaxLimit {
		return groupHistoryMaxLimit
	}
	return limit
}

// scrubGroupHistoryForUser removes a deleted user's ID from group history. It leaves
// hidden_from_fingerprint alone: the proposal engine clears it when the proposal closes.
func scrubGroupHistoryForUser(ctx context.Context, ex auditExecer, userID string) error {
	stmts := []string{
		`UPDATE group_history SET actor_user_id = NULL WHERE actor_user_id = ?`,
		`UPDATE group_history SET target_id = NULL WHERE target_type = 'user' AND target_id = ?`,
		`UPDATE group_history SET hidden_from_user_id = NULL WHERE hidden_from_user_id = ?`,
	}
	for _, stmt := range stmts {
		if _, err := ex.ExecContext(ctx, stmt, userID); err != nil {
			return fmt.Errorf("scrubbing group history: %w", err)
		}
	}
	return nil
}
