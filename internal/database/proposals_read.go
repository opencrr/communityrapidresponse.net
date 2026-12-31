package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const deletedAccountName = "Deleted account"

// ProposalVoteView is one vote with the voter's name and whether it counts now.
type ProposalVoteView struct {
	AdminUserID string    `json:"admin_user_id"`
	Username    string    `json:"username"`
	Approve     bool      `json:"approve"`
	Round       int       `json:"round"`
	Counts      bool      `json:"counts"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// ProposalView is a proposal as one viewer sees it.
type ProposalView struct {
	Proposal           models.GroupProposal `json:"proposal"`
	Votes              []ProposalVoteView   `json:"votes"`
	Threshold          int                  `json:"threshold"`
	EligibleAdminCount int                  `json:"eligible_admin_count"`
	Approvals          int                  `json:"approvals"`
	Rejections         int                  `json:"rejections"`
	ViewerVote         *ProposalVoteView    `json:"viewer_vote"`
	ProposerName       string               `json:"proposer_name"`
	SubjectName        string               `json:"subject_name"`
	PredictedLoss      []string             `json:"predicted_loss"`
	Frozen             bool                 `json:"frozen"`
}

const openStatusList = `('open', 'awaiting_acceptance', 'awaiting_groups', 'scheduled')`

// ListForViewer lists the group's proposals newest first, without locks. Proposals that
// target the viewer are left out. With closed = false it returns proposals in open states
// that have not passed expires_at; with closed = true, closed proposals and those past
// expires_at, which it reports as expired without writing. Only open and
// awaiting_acceptance proposals count as past expires_at.
func (r *ProposalRepository) ListForViewer(ctx context.Context, groupID, viewerID string, closed bool, limit int) ([]ProposalView, error) {
	limit = EffectiveGroupHistoryLimit(limit)
	viewerID = canonicalID(viewerID)
	// One timestamp selects the rows and projects their status, so an open list never shows an expired row.
	now := r.now()
	pastExpiry := `(status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at < ?)`
	where := `status IN ` + openStatusList + ` AND NOT ` + pastExpiry
	if closed {
		where = `status NOT IN ` + openStatusList + ` OR ` + pastExpiry
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+proposalColumns+` FROM group_proposals
		WHERE group_id = ? AND (target_user_id IS NULL OR target_user_id <> ?) AND (`+where+`)
		ORDER BY created_at DESC, id DESC LIMIT ?`, groupID, viewerID, now, limit)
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
		v, err := r.buildView(ctx, p, viewerID, now)
		if err != nil {
			return nil, err
		}
		views = append(views, *v)
	}
	return views, nil
}

// GetForViewer returns one proposal, without locks. It returns ErrProposalNotFound for another
// group's proposal or one that targets the viewer.
func (r *ProposalRepository) GetForViewer(ctx context.Context, groupID, proposalID, viewerID string) (*ProposalView, error) {
	viewerID = canonicalID(viewerID)
	p, err := loadProposal(ctx, r.db, proposalID, false)
	if err != nil {
		return nil, err
	}
	if p.GroupID != groupID || (p.TargetUserID != nil && *p.TargetUserID == viewerID) {
		return nil, ErrProposalNotFound
	}
	return r.buildView(ctx, p, viewerID, r.now())
}

// displayName is the user's username, or "Deleted account" for a NULL ID, a soft-deleted
// account, or one hard-deleted after the proposal or vote row was read.
func (r *ProposalRepository) displayName(ctx context.Context, userID *string) (string, error) {
	if userID == nil {
		return deletedAccountName, nil
	}
	var username string
	var deleted bool
	err := r.db.QueryRowContext(ctx, `SELECT username, deleted_at IS NOT NULL FROM users WHERE id = ?`, *userID).Scan(&username, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return deletedAccountName, nil
	}
	if err != nil {
		return "", err
	}
	if deleted {
		return deletedAccountName, nil
	}
	return username, nil
}

// buildView reports a proposal past expires_at at now as expired, without writing.
func (r *ProposalRepository) buildView(ctx context.Context, p *models.GroupProposal, viewerID string, now time.Time) (*ProposalView, error) {
	if expiredAt(p, now) {
		p.Status = models.GroupProposalExpired
	}
	eligible, err := r.groups.EligibleAdmins(ctx, p.GroupID)
	if err != nil {
		return nil, err
	}
	eligible = canonicalIDs(eligible)
	frozen, err := r.freeze.IsFrozen(ctx, p.GroupID)
	if err != nil {
		return nil, err
	}
	var loss []string
	if models.IsOpenGroupProposalStatus(p.Status) {
		if loss, err = r.loss.PredictLoss(ctx, p); err != nil {
			return nil, err
		}
		loss = normalizeIDs(loss)
	}
	var targetUser string
	if p.TargetUserID != nil {
		targetUser = *p.TargetUserID
	}
	sets := NewAdminSets(eligible, targetUser)
	votes, err := loadVotes(ctx, r.db, p.ID, false)
	if err != nil {
		return nil, err
	}
	v := &ProposalView{
		Proposal: *p, Votes: []ProposalVoteView{}, Threshold: ConsensusThreshold(len(sets.Counted)),
		EligibleAdminCount: len(sets.Counted), PredictedLoss: loss, Frozen: frozen,
	}
	if v.PredictedLoss == nil {
		v.PredictedLoss = []string{}
	}
	v.Approvals, v.Rejections = countVotes(votes, sets.Voting, loss)
	for _, vote := range votes {
		name, err := r.displayName(ctx, &vote.AdminUserID)
		if err != nil {
			return nil, err
		}
		counts := containsID(sets.Voting, vote.AdminUserID) && !vote.GivenWhileFrozen &&
			(!vote.Approve || covers(vote.Acknowledged, loss))
		vv := ProposalVoteView{AdminUserID: vote.AdminUserID, Username: name, Approve: vote.Approve,
			Round: vote.Round, Counts: counts, UpdatedAt: vote.UpdatedAt}
		v.Votes = append(v.Votes, vv)
		if vote.AdminUserID == viewerID {
			c := vv
			v.ViewerVote = &c
		}
	}
	if v.ProposerName, err = r.displayName(ctx, p.ProposedBy); err != nil {
		return nil, err
	}
	if v.SubjectName, err = r.displayName(ctx, p.SubjectUserID); err != nil {
		return nil, err
	}
	return v, nil
}
