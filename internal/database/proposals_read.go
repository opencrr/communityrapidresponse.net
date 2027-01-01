package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const (
	proposalListDefaultLimit = 50
	proposalListMaxLimit     = 200
	deletedAccountName       = "Deleted account"
)

// ProposalVoteView is one vote as shown to a viewer.
type ProposalVoteView struct {
	models.GroupProposalVote
	Username string `json:"username"` // the admin's display name
	Counts   bool   `json:"counts"`   // whether the vote counts now
}

// ProposalView is a proposal with everything a page needs to show it.
type ProposalView struct {
	Proposal            models.GroupProposal      `json:"proposal"`
	Votes               []ProposalVoteView        `json:"votes"`
	Threshold           int                       `json:"threshold"`
	EligibleAdminCount  int                       `json:"eligible_admin_count"`
	Approvals           int                       `json:"approvals"`  // counting approvals
	Rejections          int                       `json:"rejections"` // counting rejections
	ViewerVote          *models.GroupProposalVote `json:"viewer_vote"`
	ProposerDisplayName string                    `json:"proposer_display_name"`
	SubjectDisplayName  string                    `json:"subject_display_name"`
	PredictedLoss       []string                  `json:"predicted_loss"` // empty for closed proposals
	Frozen              bool                      `json:"frozen"`
}

func effectiveProposalLimit(limit int) int {
	if limit <= 0 {
		return proposalListDefaultLimit
	}
	if limit > proposalListMaxLimit {
		return proposalListMaxLimit
	}
	return limit
}

// ListForViewer lists the group's proposals for a viewer, newest first, without
// locks. Proposals whose target user is the viewer are left out. With closed =
// false it returns proposals in open states that have not passed expires_at; with
// closed = true it returns closed proposals and those past expires_at, reported as
// expired without writing. Only open and awaiting_acceptance proposals count as
// past expires_at; scheduled and awaiting_groups proposals are always open.
func (r *ProposalRepository) ListForViewer(ctx context.Context, groupID, viewerID string, closed bool, limit int) ([]ProposalView, error) {
	groupID, viewerID = canonicalID(groupID), canonicalID(viewerID)
	now := r.clock()
	// One timestamp serves both the SQL selection and the status projection.
	filter := `(status IN ('scheduled', 'awaiting_groups')
	        OR (status IN ('open', 'awaiting_acceptance') AND (expires_at IS NULL OR expires_at > ?)))`
	if closed {
		filter = `(status IN ('passed', 'failed', 'expired', 'cancelled')
	        OR (status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at <= ?))`
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+proposalColumns+` FROM group_proposals
		WHERE group_id = ? AND (target_user_id IS NULL OR target_user_id <> ?) AND `+filter+`
		ORDER BY created_at DESC, id DESC LIMIT ?`, groupID, viewerID, now, effectiveProposalLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("listing proposals: %w", err)
	}
	var proposals []*models.GroupProposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		proposals = append(proposals, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	views := make([]ProposalView, 0, len(proposals))
	for _, p := range proposals {
		if p.TargetUserID != nil && *p.TargetUserID == viewerID {
			continue
		}
		v, err := r.buildView(ctx, p, viewerID, now)
		if err != nil {
			return nil, err
		}
		views = append(views, *v)
	}
	return views, nil
}

// GetForViewer reads one proposal for a viewer, without locks. It returns
// ErrProposalNotFound for another group's proposal or one that targets the viewer.
func (r *ProposalRepository) GetForViewer(ctx context.Context, groupID, proposalID, viewerID string) (*ProposalView, error) {
	groupID, viewerID = canonicalID(groupID), canonicalID(viewerID)
	p, err := getProposal(ctx, r.db, canonicalID(proposalID), false)
	if err != nil {
		return nil, err
	}
	if p.GroupID != groupID || (p.TargetUserID != nil && *p.TargetUserID == viewerID) {
		return nil, ErrProposalNotFound
	}
	return r.buildView(ctx, p, viewerID, r.clock())
}

func (r *ProposalRepository) buildView(ctx context.Context, p *models.GroupProposal, viewerID string, now time.Time) (*ProposalView, error) {
	if proposalExpired(p, now) {
		p.Status = models.GroupProposalStatusExpired
		p.StatusReason = nil
	}
	open := models.IsGroupProposalOpenStatus(p.Status)

	eligible, err := queryIDs(ctx, r.db, eligibleAdminsQuery, p.GroupID)
	if err != nil {
		return nil, fmt.Errorf("reading eligible admins: %w", err)
	}
	eligible = sortedUnique(canonicalIDs(eligible))
	target := ""
	if p.TargetUserID != nil {
		target = *p.TargetUserID
	}
	sets := NewAdminSets(eligible, target)

	view := &ProposalView{
		Proposal:           *p,
		Votes:              []ProposalVoteView{},
		Threshold:          ConsensusThreshold(len(sets.Counted)),
		EligibleAdminCount: len(sets.Counted),
		PredictedLoss:      []string{},
	}
	var loss []string
	if open {
		if loss, err = r.loss.PredictLoss(ctx, p); err != nil {
			return nil, fmt.Errorf("predicting key loss: %w", err)
		}
		loss = sortedUnique(loss)
		view.PredictedLoss = loss
		if view.Frozen, err = r.freeze.IsFrozen(ctx, p.GroupID); err != nil {
			return nil, fmt.Errorf("checking freeze: %w", err)
		}
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT v.id, v.proposal_id, v.admin_user_id, v.approve, v.round, v.acknowledged_loss_chat_ids,
		       v.given_while_frozen, v.created_at, v.updated_at, u.username, u.deleted_at
		FROM group_proposal_votes v
		LEFT JOIN users u ON u.id = v.admin_user_id
		WHERE v.proposal_id = ?
		ORDER BY v.created_at, v.id`, p.ID)
	if err != nil {
		return nil, fmt.Errorf("reading votes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var vv ProposalVoteView
		var ack []byte
		var username *string
		var deletedAt *time.Time
		if err := rows.Scan(&vv.ID, &vv.ProposalID, &vv.AdminUserID, &vv.Approve, &vv.Round, &ack, &vv.GivenWhileFrozen,
			&vv.CreatedAt, &vv.UpdatedAt, &username, &deletedAt); err != nil {
			return nil, err
		}
		if vv.AcknowledgedLossChatIDs, err = unmarshalIDs(ack); err != nil {
			return nil, err
		}
		vv.ProposalID, vv.AdminUserID = canonicalID(vv.ProposalID), canonicalID(vv.AdminUserID)
		vv.Username = deletedAccountName
		if username != nil && deletedAt == nil {
			vv.Username = *username
		}
		vv.Counts = open && voteCounts(vv.GroupProposalVote, sets, loss)
		if vv.Counts {
			if vv.Approve {
				view.Approvals++
			} else {
				view.Rejections++
			}
		}
		if vv.AdminUserID == viewerID {
			vote := vv.GroupProposalVote
			view.ViewerVote = &vote
		}
		view.Votes = append(view.Votes, vv)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if view.ProposerDisplayName, err = r.displayName(ctx, p.ProposedBy); err != nil {
		return nil, err
	}
	if view.SubjectDisplayName, err = r.displayName(ctx, p.SubjectUserID); err != nil {
		return nil, err
	}
	return view, nil
}

// displayName is the user's username, or "Deleted account" when the ID is NULL,
// the row is gone, or deleted_at is set.
func (r *ProposalRepository) displayName(ctx context.Context, userID *string) (string, error) {
	if userID == nil {
		return deletedAccountName, nil
	}
	var username string
	var deletedAt *time.Time
	err := r.db.QueryRowContext(ctx, `SELECT username, deleted_at FROM users WHERE id = ?`, *userID).Scan(&username, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return deletedAccountName, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading display name: %w", err)
	}
	if deletedAt != nil {
		return deletedAccountName, nil
	}
	return username, nil
}

// ExpireDue is the expire_proposals job. It closes as expired every open or
// awaiting_acceptance proposal whose expires_at has passed, each in its own
// transaction that locks the group, then the proposal, and rechecks both the
// status and the time. Scheduled and awaiting_groups proposals never expire here.
// It returns the number of proposals it closed.
func (r *ProposalRepository) ExpireDue(ctx context.Context) (int, error) {
	now := r.clock()
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, group_id FROM group_proposals
		WHERE status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at <= ?
		ORDER BY id`, now)
	if err != nil {
		return 0, fmt.Errorf("finding expired proposals: %w", err)
	}
	type due struct{ id, groupID string }
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.groupID); err != nil {
			_ = rows.Close()
			return 0, err
		}
		list = append(list, due{canonicalID(d.id), canonicalID(d.groupID)})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	closed := 0
	for _, d := range list {
		if err := ctx.Err(); err != nil {
			return closed, err
		}
		didClose := false
		err := r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
			didClose = false
			if err := LockGroupsTx(ctx, tx, d.groupID); err != nil {
				if errors.Is(err, ErrLockTargetMissing) {
					return nil // the group is gone, and its proposals with it
				}
				return err
			}
			p, err := getProposal(ctx, tx, d.id, true)
			if errors.Is(err, ErrProposalNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if !proposalExpired(p, now) {
				return nil
			}
			didClose = true
			return r.closeTx(ctx, tx, p, models.GroupProposalStatusExpired, "", systemActor)
		})
		if err != nil {
			return closed, fmt.Errorf("expiring proposal %s: %w", d.id, err)
		}
		if didClose {
			closed++
		}
	}
	return closed, nil
}

// PurgeClosedOlderThan is the purge_closed_proposals job. It deletes proposals in
// closed states whose resolved_at is older than now minus age, in batches of
// 1,000. Their votes go with them by cascade. Open proposals are never purged.
func (r *ProposalRepository) PurgeClosedOlderThan(ctx context.Context, age time.Duration) (int64, error) {
	return purgeInBatches(ctx, r.db, `
		DELETE FROM group_proposals
		WHERE status IN ('passed', 'failed', 'expired', 'cancelled') AND resolved_at IS NOT NULL AND resolved_at < ?
		LIMIT ?`, r.clock().Add(-age))
}
