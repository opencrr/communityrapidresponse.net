package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// CreateInput is a request to open a proposal.
type CreateInput struct {
	GroupID          string
	Action           string
	TargetID         string
	Reason           string
	Payload          json.RawMessage
	ProposerID       string
	AcknowledgedLoss []string
}

// VoteInput is one admin's vote on a proposal.
type VoteInput struct {
	GroupID          string
	ProposalID       string
	VoterID          string
	Approve          bool
	Round            int
	AcknowledgedLoss []string
}

// ReopenReason says why a proposal is reopened, and so what happens to its votes.
type ReopenReason string

const (
	// ReopenContentChanged starts a new round: approvals are discarded, rejections kept.
	ReopenContentChanged ReopenReason = "content_changed"
	// ReopenLossChanged asks for votes again because the predicted key loss changed. Votes stay.
	ReopenLossChanged ReopenReason = "loss_changed"
	// ReopenFreezeOrAdminChange asks for votes again after a freeze or an admin change. Votes stay.
	ReopenFreezeOrAdminChange ReopenReason = "freeze_or_admin_change"
)

// History actions written by the engine.
const (
	historyProposalCreated       = "proposal_created"
	historyProposalApproved      = "proposal_approved"
	historyProposalRejected      = "proposal_rejected"
	historyProposalReopened      = "proposal_reopened"
	historyProposalStatusChanged = "proposal_status_changed"
	historyProposalPassed        = "proposal_passed"
	historyProposalFailed        = "proposal_failed"
	historyProposalExpired       = "proposal_expired"
	historyProposalCancelled     = "proposal_cancelled"
)

// Create opens a proposal. confirm, when given, runs with the caller's locked
// row before anything is written; its error is returned as it is.
func (r *ProposalRepository) Create(ctx context.Context, in CreateInput, confirm func(locked *LockedUserAuth) error) (*models.GroupProposal, error) {
	action, ok := Action(in.Action)
	if !ok {
		return nil, ErrUnknownAction
	}
	if utf8.RuneCountInString(in.Reason) > proposalMaxReasonRunes {
		return nil, fmt.Errorf("%w: reason is too long", ErrInvalidProposal)
	}
	in.GroupID = canonicalID(in.GroupID)
	in.TargetID = canonicalID(in.TargetID)
	in.ProposerID = canonicalID(in.ProposerID)
	acknowledged := sortedUnique(in.AcknowledgedLoss)
	opts := action.Options()

	var created *models.GroupProposal
	err := r.withLocks(ctx, lockRequest{
		groupID:  in.GroupID,
		callerID: in.ProposerID,
		creating: true,
		lookup: func(ctx context.Context) ([]string, error) {
			return action.LookupUsers(ctx, in.GroupID, in.TargetID)
		},
		confirm: confirm,
	}, func(lc *proposalLocks) error {
		created = nil
		p, err := r.createTx(ctx, lc, action, opts, in, acknowledged)
		if err != nil {
			return err
		}
		created = p
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (r *ProposalRepository) createTx(ctx context.Context, lc *proposalLocks, action ProposalAction, opts ActionOptions,
	in CreateInput, acknowledged []string) (*models.GroupProposal, error) {
	tx := lc.tx
	if opts.RequiresActiveGroup && lc.groupStatus != string(models.GroupStatusActive) {
		return nil, ErrGroupNotActive
	}
	if !slices.Contains(lc.sets.Counted, in.ProposerID) {
		return nil, ErrNotEligibleAdmin
	}

	prep, err := action.Prepare(ctx, tx, ProposalInput{
		GroupID:    lc.groupID,
		TargetID:   in.TargetID,
		ProposerID: in.ProposerID,
		Reason:     in.Reason,
		Payload:    in.Payload,
	})
	if err != nil {
		return nil, err
	}
	prep.TargetUserID = canonicalID(prep.TargetUserID)
	prep.SubjectUserID = canonicalID(prep.SubjectUserID)
	for _, id := range []string{prep.TargetUserID, prep.SubjectUserID} {
		if id != "" && !lc.locked(id) {
			return nil, errLockSetChanged
		}
	}
	sets := NewAdminSets(lc.eligible, prep.TargetUserID)
	if !slices.Contains(sets.Voting, in.ProposerID) {
		return nil, ErrNotEligibleAdmin
	}
	if !opts.AllowUnwinnable && !sets.CanReachThreshold() {
		return nil, ErrCannotReachThreshold
	}

	// The open-proposal limit and the repeat limit are plain SELECTs, and the
	// transaction's first non-locking reads. The limit spans every group, so a
	// locking read would lock other groups' proposals after users, against the
	// lock order in docs/LOCKING.md. Because every read before this point was a
	// locking read, the snapshot these two reads see is taken here, after the
	// proposer's users lock, which serialises every creation by the same proposer.
	// The group lock serialises the repeat limit.
	if !opts.ExemptFromOpenLimit {
		var open int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM group_proposals
			WHERE proposed_by = ? AND counts_toward_limit = TRUE
			  AND status IN ('open', 'awaiting_acceptance', 'awaiting_groups', 'scheduled')
			  AND NOT (status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at <= ?)`,
			in.ProposerID, lc.now).Scan(&open); err != nil {
			return nil, fmt.Errorf("counting open proposals: %w", err)
		}
		if open >= proposalOpenLimit {
			return nil, ErrOpenProposalLimit
		}
	}
	if err := r.checkRepeatLimitTx(ctx, tx, lc, action, opts, in, prep); err != nil {
		return nil, err
	}

	now := lc.now
	expires := now.Add(proposalLifetime)
	p := &models.GroupProposal{
		ID:                uuid.New().String(),
		GroupID:           lc.groupID,
		Action:            action.Name(),
		TargetType:        action.TargetType(),
		TargetID:          optionalID(in.TargetID),
		TargetUserID:      optionalString(prep.TargetUserID),
		SubjectUserID:     optionalString(prep.SubjectUserID),
		TargetFingerprint: optionalString(prep.TargetFingerprint),
		Payload:           prep.Payload,
		Reason:            optionalString(in.Reason),
		ExpectedValue:     optionalString(prep.ExpectedValue),
		ProposedBy:        optionalString(in.ProposerID),
		CountsTowardLimit: !opts.ExemptFromOpenLimit,
		Status:            models.GroupProposalStatusOpen,
		Round:             1,
		NoticeRound:       1,
		CreatedAt:         now,
		ExpiresAt:         &expires,
	}

	predicted, err := r.loss.PredictLossTx(ctx, tx, p)
	if err != nil {
		return nil, fmt.Errorf("predicting key loss: %w", err)
	}
	predicted = sortedUnique(predicted)
	if !covers(acknowledged, predicted) {
		return nil, &LossWarningChangedError{Predicted: predicted}
	}
	p.PredictedLossChatIDs = predicted

	openKeyTarget := prep.OpenKeyTarget
	if openKeyTarget == "" {
		openKeyTarget = in.TargetID
	}
	openKey := lc.groupID + ":" + p.Action + ":" + openKeyTarget
	p.OpenKey = &openKey
	if err := r.insertProposalTx(ctx, tx, p); err != nil {
		return nil, err
	}

	if !opts.NoProposerApproval {
		frozen, err := r.freeze.IsFrozenTx(ctx, tx, lc.groupID)
		if err != nil {
			return nil, fmt.Errorf("checking freeze: %w", err)
		}
		if err := r.upsertVoteTx(ctx, tx, p, in.ProposerID, true, 1, acknowledged, frozen, now); err != nil {
			return nil, err
		}
	}

	actor := adminActor(in.ProposerID)
	if err := r.historyTx(ctx, tx, p, historyProposalCreated, actor, true); err != nil {
		return nil, err
	}
	if err := r.auditTx(ctx, tx, p, models.AuditActionGroupProposalCreated, actor); err != nil {
		return nil, err
	}
	recipients := make([]string, 0, len(sets.Voting))
	for _, id := range sets.Voting {
		if id != in.ProposerID {
			recipients = append(recipients, id)
		}
	}
	if err := r.queueVoteNeededTx(ctx, tx, p, recipients); err != nil {
		return nil, err
	}
	return p, nil
}

func (r *ProposalRepository) checkRepeatLimitTx(ctx context.Context, tx *sql.Tx, lc *proposalLocks, action ProposalAction,
	opts ActionOptions, in CreateInput, prep PreparedProposal) error {
	match := `target_type = ? AND target_id <=> ?`
	args := []any{lc.groupID, in.ProposerID, action.Name()}
	if opts.RepeatByTargetUser && prep.TargetUserID != "" {
		match = `target_user_id = ?`
		args = append(args, prep.TargetUserID)
	} else {
		args = append(args, action.TargetType(), optionalID(in.TargetID))
	}
	args = append(args, lc.now.Add(-proposalRepeatLimit))
	var resolvedAt time.Time
	err := tx.QueryRowContext(ctx, `
		SELECT resolved_at FROM group_proposals
		WHERE group_id = ? AND proposed_by = ? AND action = ? AND `+match+`
		  AND ((status = 'failed' AND status_reason = 'rejected')
		    OR (status = 'cancelled' AND status_reason = 'cancelled_by_proposer'))
		  AND resolved_at > ?
		ORDER BY resolved_at DESC LIMIT 1`, args...).Scan(&resolvedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking repeat limit: %w", err)
	}
	return &RepeatLimitedError{Until: resolvedAt.UTC().Add(proposalRepeatLimit)}
}

func (r *ProposalRepository) insertProposalTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) error {
	var predicted *string
	if len(p.PredictedLossChatIDs) > 0 {
		var err error
		if predicted, err = marshalIDs(p.PredictedLossChatIDs); err != nil {
			return err
		}
	}
	var payload *string
	if len(p.Payload) > 0 {
		s := string(p.Payload)
		payload = &s
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO group_proposals (id, group_id, action, target_type, target_id, target_user_id, subject_user_id,
			target_fingerprint, payload, reason, expected_value, predicted_loss_chat_ids, proposed_by,
			counts_toward_limit, status, status_reason, open_key, connection_action_id, round, notice_round,
			created_at, expires_at, execute_after, resolved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, NULL, ?, ?, ?, ?, NULL, NULL)`,
		p.ID, p.GroupID, p.Action, p.TargetType, p.TargetID, p.TargetUserID, p.SubjectUserID,
		p.TargetFingerprint, payload, p.Reason, p.ExpectedValue, predicted, p.ProposedBy,
		p.CountsTowardLimit, p.Status, p.OpenKey, p.Round, p.NoticeRound, p.CreatedAt, p.ExpiresAt)
	if err == nil {
		return nil
	}
	var me *mysql.MySQLError
	if errors.As(err, &me) && me.Number == 1062 && strings.Contains(me.Message, "uk_group_proposals_open_key") {
		var existing string
		if qerr := tx.QueryRowContext(ctx, `SELECT id FROM group_proposals WHERE open_key = ?`, p.OpenKey).Scan(&existing); qerr != nil {
			return fmt.Errorf("finding existing proposal: %w", qerr)
		}
		return &ProposalExistsError{ID: canonicalID(existing)}
	}
	return fmt.Errorf("inserting proposal: %w", err)
}

// upsertVoteTx records or updates one admin's vote. acknowledged is stored for
// approvals only. Approving again while already approving is a reaffirmation and
// updates the row the same way.
func (r *ProposalRepository) upsertVoteTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, adminID string,
	approve bool, round int, acknowledged []string, frozen bool, now time.Time) error {
	var ack *string
	if approve {
		var err error
		if ack, err = marshalIDs(acknowledged); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO group_proposal_votes (id, proposal_id, admin_user_id, approve, round, acknowledged_loss_chat_ids,
			given_while_frozen, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE approve = VALUES(approve), round = VALUES(round),
			acknowledged_loss_chat_ids = VALUES(acknowledged_loss_chat_ids),
			given_while_frozen = VALUES(given_while_frozen), updated_at = VALUES(updated_at)`,
		uuid.New().String(), p.ID, adminID, approve, round, ack, frozen, now, now)
	if err != nil {
		return fmt.Errorf("recording vote: %w", err)
	}
	return nil
}

// Vote records an admin's vote and evaluates the proposal. A vote on an expired
// proposal closes it as expired, commits, and returns ErrProposalClosed.
func (r *ProposalRepository) Vote(ctx context.Context, in VoteInput, confirm func(locked *LockedUserAuth) error) (*models.GroupProposal, error) {
	in.GroupID = canonicalID(in.GroupID)
	in.ProposalID = canonicalID(in.ProposalID)
	in.VoterID = canonicalID(in.VoterID)
	acknowledged := sortedUnique(in.AcknowledgedLoss)

	var result *models.GroupProposal
	var expired bool
	err := r.withLocks(ctx, lockRequest{
		groupID:    in.GroupID,
		proposalID: in.ProposalID,
		callerID:   in.VoterID,
		confirm:    confirm,
	}, func(lc *proposalLocks) error {
		result, expired = nil, false
		p := lc.proposal
		if p.TargetUserID != nil && *p.TargetUserID == in.VoterID {
			return ErrProposalNotFound
		}
		if proposalExpired(p, lc.now) {
			// Use a result value, not an error, so the expiry commits.
			expired = true
			return r.closeTx(ctx, lc.tx, p, models.GroupProposalStatusExpired, "", systemActor)
		}
		if p.Status != models.GroupProposalStatusOpen && p.Status != models.GroupProposalStatusAwaitingAcceptance {
			return ErrProposalClosed
		}
		if !slices.Contains(lc.sets.Voting, in.VoterID) {
			return ErrNotEligibleAdmin
		}
		if in.Round != p.Round {
			return ErrRoundMismatch
		}
		final, err := r.voteTx(ctx, lc, in, acknowledged)
		if err != nil {
			return err
		}
		result = final
		return nil
	})
	if err != nil {
		return nil, err
	}
	if expired {
		return nil, ErrProposalClosed
	}
	return result, nil
}

func (r *ProposalRepository) voteTx(ctx context.Context, lc *proposalLocks, in VoteInput, acknowledged []string) (*models.GroupProposal, error) {
	tx, p := lc.tx, lc.proposal
	loss, err := r.loss.PredictLossTx(ctx, tx, p)
	if err != nil {
		return nil, fmt.Errorf("predicting key loss: %w", err)
	}
	loss = sortedUnique(loss)
	if in.Approve && !covers(acknowledged, loss) {
		return nil, &LossWarningChangedError{Predicted: loss}
	}
	frozen, err := r.freeze.IsFrozenTx(ctx, tx, lc.groupID)
	if err != nil {
		return nil, fmt.Errorf("checking freeze: %w", err)
	}
	if err := r.upsertVoteTx(ctx, tx, p, in.VoterID, in.Approve, in.Round, acknowledged, frozen, lc.now); err != nil {
		return nil, err
	}

	actor := adminActor(in.VoterID)
	histAction, auditAction := historyProposalApproved, models.AuditActionGroupProposalVoteApproved
	if !in.Approve {
		histAction, auditAction = historyProposalRejected, models.AuditActionGroupProposalVoteRejected
	}
	if err := r.historyTx(ctx, tx, p, histAction, actor, true); err != nil {
		return nil, err
	}
	if err := r.auditTx(ctx, tx, p, auditAction, actor); err != nil {
		return nil, err
	}

	previous := p.PredictedLossChatIDs
	votes, err := r.evaluateTx(ctx, tx, p, lc.sets, loss, frozen, in.Approve, models.GroupProposalReasonRejected, actor)
	if err != nil {
		return nil, err
	}

	if models.IsGroupProposalOpenStatus(p.Status) && !slices.Equal(loss, sortedUnique(previous)) {
		if err := r.storePredictedLossTx(ctx, tx, p, loss); err != nil {
			return nil, err
		}
		if p.Status == models.GroupProposalStatusOpen && approvalStoppedCounting(votes, lc.sets, previous, loss) {
			if err := r.reopenTx(withProposalActor(ctx, actor), tx, p, lc.sets.Voting, ReopenLossChanged); err != nil {
				return nil, err
			}
		}
	}
	return getProposal(ctx, tx, p.ID, true)
}

func (r *ProposalRepository) storePredictedLossTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, loss []string) error {
	var stored *string
	if len(loss) > 0 {
		var err error
		if stored, err = marshalIDs(loss); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET predicted_loss_chat_ids = ? WHERE id = ?`, stored, p.ID); err != nil {
		return fmt.Errorf("storing predicted loss: %w", err)
	}
	p.PredictedLossChatIDs = loss
	return nil
}

// voteCounts reports whether a vote counts: its admin is in V, it was not given
// while frozen, and an approval's acknowledged set covers the current loss.
func voteCounts(v models.GroupProposalVote, sets AdminSets, loss []string) bool {
	if !slices.Contains(sets.Voting, v.AdminUserID) || v.GivenWhileFrozen {
		return false
	}
	return !v.Approve || covers(v.AcknowledgedLossChatIDs, loss)
}

func countVotes(votes []models.GroupProposalVote, sets AdminSets, loss []string) (approvals, rejections int) {
	for _, v := range votes {
		if !voteCounts(v, sets, loss) {
			continue
		}
		if v.Approve {
			approvals++
		} else {
			rejections++
		}
	}
	return approvals, rejections
}

// approvalStoppedCounting reports whether an approval that counted under the
// previous prediction no longer counts under the new one.
func approvalStoppedCounting(votes []models.GroupProposalVote, sets AdminSets, previous, current []string) bool {
	previous = sortedUnique(previous)
	for _, v := range votes {
		if v.Approve && voteCounts(v, sets, previous) && !voteCounts(v, sets, current) {
			return true
		}
	}
	return false
}

// evaluateTx counts the votes and fails, passes or leaves the proposal. It runs
// under the engine's locks. byApproval is true when an approval triggered it; only
// then can the proposal pass. failReason is the reason stored when it fails on the
// rejection formula. It returns the votes it counted and updates p.
func (r *ProposalRepository) evaluateTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, sets AdminSets,
	loss []string, frozen, byApproval bool, failReason string, actor proposalActor) ([]models.GroupProposalVote, error) {
	votes, err := votesTx(ctx, tx, p.ID)
	if err != nil {
		return nil, err
	}
	approvals, rejections := countVotes(votes, sets, loss)
	threshold := ConsensusThreshold(len(sets.Counted))

	if rejections >= 1 && len(sets.Voting)-rejections < threshold {
		return votes, r.closeTx(ctx, tx, p, models.GroupProposalStatusFailed, failReason, actor)
	}
	if !byApproval || p.Status != models.GroupProposalStatusOpen || approvals < threshold || frozen {
		return votes, nil
	}

	action, ok := Action(p.Action)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownAction, p.Action)
	}
	reason, err := action.Recheck(ctx, tx, p)
	if err != nil {
		return nil, fmt.Errorf("rechecking proposal: %w", err)
	}
	if reason != "" {
		return votes, r.closeTx(ctx, tx, p, models.GroupProposalStatusFailed, reason, actor)
	}
	outcome, err := action.Execute(withProposalActor(ctx, actor), tx, p)
	if err != nil {
		return nil, fmt.Errorf("executing proposal: %w", err)
	}
	switch outcome.Status {
	case models.GroupProposalStatusPassed:
		return votes, r.closeTx(ctx, tx, p, models.GroupProposalStatusPassed, "", actor)
	case models.GroupProposalStatusAwaitingAcceptance, models.GroupProposalStatusAwaitingGroups, models.GroupProposalStatusScheduled:
		if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET status = ?, execute_after = ? WHERE id = ?`,
			outcome.Status, outcome.ExecuteAfter, p.ID); err != nil {
			return nil, fmt.Errorf("updating proposal status: %w", err)
		}
		p.Status = outcome.Status
		p.ExecuteAfter = outcome.ExecuteAfter
		if err := r.historyTx(ctx, tx, p, historyProposalStatusChanged, actor, true); err != nil {
			return nil, err
		}
		return votes, r.auditTx(ctx, tx, p, models.AuditActionGroupProposalStatusChanged, actor)
	default:
		return nil, fmt.Errorf("action %s returned unknown status %q", p.Action, outcome.Status)
	}
}

// ReopenTx reopens a proposal in an open state for new votes. The caller holds the
// group lock, the proposal lock and the users locks of the voting set V. Every
// caller in practice holds the users locks of all the group's is_admin members, as
// EligibleAdminsTx requires, and that is what keeps V from changing under it.
//
// ReopenTx takes no users locks of its own. It finds V with a consistent,
// non-locking read of the eligible admins, so it never waits on, or holds, an
// ineligible admin's users row. That read sees the admins as they are once the
// caller's locks are held: docs/LOCKING.md requires every read after a
// transaction's first lock to be a locking read, and a consistent read's snapshot
// is taken at the transaction's first non-locking read. The engine's own paths
// call reopenTx with the voting set they computed under their locks.
//
// ReopenContentChanged increases round and notice_round and deletes the approvals,
// keeping the rejections. The other reasons increase notice_round only; votes stay
// and count if still valid. Each queues vote_needed to the voting set with the new
// notice round and writes a proposal_reopened history entry. A proposal that is not
// in an open state returns ErrProposalClosed.
func (r *ProposalRepository) ReopenTx(ctx context.Context, tx *sql.Tx, proposalID string, reason ReopenReason) error {
	p, err := getProposal(ctx, tx, canonicalID(proposalID), true)
	if err != nil {
		return err
	}
	if !models.IsGroupProposalOpenStatus(p.Status) {
		return ErrProposalClosed
	}
	eligible, err := queryIDs(ctx, tx, eligibleAdminsQuery, p.GroupID)
	if err != nil {
		return fmt.Errorf("reading eligible admins: %w", err)
	}
	target := ""
	if p.TargetUserID != nil {
		target = *p.TargetUserID
	}
	sets := NewAdminSets(sortedUnique(canonicalIDs(eligible)), target)
	return r.reopenTx(ctx, tx, p, sets.Voting, reason)
}

// reopenTx is ReopenTx for a proposal the caller has already locked and found in
// an open state, with the voting set the caller computed under its locks. It
// updates p's round and notice_round.
func (r *ProposalRepository) reopenTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, voting []string, reason ReopenReason) error {
	if reason == ReopenContentChanged {
		p.Round++
		if _, err := tx.ExecContext(ctx, `DELETE FROM group_proposal_votes WHERE proposal_id = ? AND approve = TRUE`, p.ID); err != nil {
			return fmt.Errorf("discarding approvals: %w", err)
		}
	}
	p.NoticeRound++
	if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET round = ?, notice_round = ? WHERE id = ?`,
		p.Round, p.NoticeRound, p.ID); err != nil {
		return fmt.Errorf("reopening proposal: %w", err)
	}
	actor := systemActor
	if userID, ok := ProposalActorFromContext(ctx); ok {
		actor = adminActor(userID)
	}
	if err := r.historyTx(ctx, tx, p, historyProposalReopened, actor, true); err != nil {
		return err
	}
	if err := r.auditTx(ctx, tx, p, models.AuditActionGroupProposalReopened, actor); err != nil {
		return err
	}
	return r.queueVoteNeededTx(ctx, tx, p, sortedUnique(canonicalIDs(voting)))
}

// LockOpenProposalsTx locks the group's proposals in open states, in ID order, and
// returns their IDs. Call it right after LockGroupsTx, before any users lock.
func (r *ProposalRepository) LockOpenProposalsTx(ctx context.Context, tx *sql.Tx, groupID string) ([]string, error) {
	ids, err := queryIDs(ctx, tx, `
		SELECT id FROM group_proposals
		WHERE group_id = ? AND status IN ('open', 'awaiting_acceptance', 'awaiting_groups', 'scheduled')
		ORDER BY id FOR UPDATE`, canonicalID(groupID))
	if err != nil {
		return nil, fmt.Errorf("locking open proposals: %w", err)
	}
	return canonicalIDs(ids), nil
}

// ReevaluateGroupTx re-evaluates the given proposals after the group's admins
// changed. It can fail a proposal with admins_changed, but never passes one. The
// caller holds the group lock, the proposals' locks from LockOpenProposalsTx, and
// the users locks of every is_admin member of the group, as EligibleAdminsTx requires.
//
// It does not call the lost-key calculator or the freeze checker. Only the
// rejection formula can close a proposal here, and that formula depends on
// neither; the hooks also expect the proposal's own users rows (its target and
// subject) to be locked, which this path's caller does not hold.
func (r *ProposalRepository) ReevaluateGroupTx(ctx context.Context, tx *sql.Tx, groupID string, proposalIDs []string) error {
	groupID = canonicalID(groupID)
	eligible, err := EligibleAdminsTx(ctx, tx, groupID)
	if err != nil {
		return fmt.Errorf("reading eligible admins: %w", err)
	}
	eligible = sortedUnique(canonicalIDs(eligible))
	for _, id := range proposalIDs {
		p, err := getProposal(ctx, tx, canonicalID(id), true)
		if err != nil {
			return err
		}
		if p.GroupID != groupID || !models.IsGroupProposalOpenStatus(p.Status) {
			continue
		}
		target := ""
		if p.TargetUserID != nil {
			target = *p.TargetUserID
		}
		sets := NewAdminSets(eligible, target)
		// byApproval is false, so approvals are never acted on and the loss and
		// freeze inputs are irrelevant: a nil loss and an unfrozen group are passed.
		if _, err := r.evaluateTx(ctx, tx, p, sets, nil, false, false,
			models.GroupProposalReasonAdminsChanged, systemActor); err != nil {
			return err
		}
	}
	return nil
}

// Cancel closes an open proposal as cancelled by its proposer. Only the proposer,
// while an eligible admin, may cancel; anyone else, including a proposer who is no
// longer an eligible admin, gets ErrNotProposer. A proposal
// past expires_at is closed as expired instead, and ErrProposalClosed is returned.
func (r *ProposalRepository) Cancel(ctx context.Context, groupID, proposalID, callerID string) error {
	callerID = canonicalID(callerID)
	var expired bool
	err := r.withLocks(ctx, lockRequest{
		groupID:    groupID,
		proposalID: proposalID,
		callerID:   callerID,
	}, func(lc *proposalLocks) error {
		expired = false
		p := lc.proposal
		if p.TargetUserID != nil && *p.TargetUserID == callerID {
			return ErrProposalNotFound
		}
		if proposalExpired(p, lc.now) {
			expired = true
			return r.closeTx(ctx, lc.tx, p, models.GroupProposalStatusExpired, "", systemActor)
		}
		if p.Status != models.GroupProposalStatusOpen && p.Status != models.GroupProposalStatusAwaitingAcceptance {
			return ErrProposalClosed
		}
		// Only the proposer, while still an eligible admin, may cancel. Both
		// failures are reported as ErrNotProposer.
		if p.ProposedBy == nil || *p.ProposedBy != callerID || !slices.Contains(lc.sets.Counted, callerID) {
			return ErrNotProposer
		}
		return r.closeTx(ctx, lc.tx, p, models.GroupProposalStatusCancelled, models.GroupProposalReasonCancelledByProposer, adminActor(callerID))
	})
	if err != nil {
		return err
	}
	if expired {
		return ErrProposalClosed
	}
	return nil
}

// expireInGroupTx locks and closes as expired every open or awaiting_acceptance
// proposal of the group whose expires_at has passed, in ID order.
func (r *ProposalRepository) expireInGroupTx(ctx context.Context, tx *sql.Tx, groupID string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+proposalColumns+` FROM group_proposals
		WHERE group_id = ? AND status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at <= ?
		ORDER BY id FOR UPDATE`, groupID, now)
	if err != nil {
		return fmt.Errorf("locking expired proposals: %w", err)
	}
	var due []*models.GroupProposal
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			_ = rows.Close()
			return err
		}
		due = append(due, p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	for _, p := range due {
		if err := r.closeTx(ctx, tx, p, models.GroupProposalStatusExpired, "", systemActor); err != nil {
			return err
		}
	}
	return nil
}

// closeTx closes the proposal: it sets status, status_reason and resolved_at,
// clears open_key, payload, reason, expected_value, target_fingerprint and
// predicted_loss_chat_ids, writes the outcome's history and audit entries, and
// unhides the proposal's history. Only the action, the target, the subject, the
// outcome and the votes remain.
func (r *ProposalRepository) closeTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, status, reason string, actor proposalActor) error {
	now := r.clock()
	if _, err := tx.ExecContext(ctx, `
		UPDATE group_proposals
		SET status = ?, status_reason = ?, resolved_at = ?, open_key = NULL, payload = NULL, reason = NULL,
		    expected_value = NULL, target_fingerprint = NULL, predicted_loss_chat_ids = NULL
		WHERE id = ?`, status, optionalString(reason), now, p.ID); err != nil {
		return fmt.Errorf("closing proposal: %w", err)
	}
	p.Status = status
	p.StatusReason = optionalString(reason)
	p.ResolvedAt = &now
	p.OpenKey, p.Payload, p.Reason, p.ExpectedValue, p.TargetFingerprint, p.PredictedLossChatIDs = nil, nil, nil, nil, nil, nil

	var histAction, auditAction string
	switch status {
	case models.GroupProposalStatusPassed:
		histAction, auditAction = historyProposalPassed, models.AuditActionGroupProposalPassed
	case models.GroupProposalStatusFailed:
		histAction, auditAction = historyProposalFailed, models.AuditActionGroupProposalFailed
	case models.GroupProposalStatusExpired:
		histAction, auditAction = historyProposalExpired, models.AuditActionGroupProposalExpired
	case models.GroupProposalStatusCancelled:
		histAction, auditAction = historyProposalCancelled, models.AuditActionGroupProposalCancelled
	default:
		return fmt.Errorf("closeTx: %q is not a closed status", status)
	}
	if err := r.historyTx(ctx, tx, p, histAction, actor, false); err != nil {
		return err
	}
	if err := r.history.UnhideProposalTx(ctx, tx, p.ID); err != nil {
		return err
	}
	return r.auditTx(ctx, tx, p, auditAction, actor)
}

// historyTx writes a group_history entry for the proposal. hidden hides it from
// the target user until the proposal closes.
func (r *ProposalRepository) historyTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, action string, actor proposalActor, hidden bool) error {
	targetType := p.TargetType
	proposalID := p.ID
	entry := models.GroupHistoryEntry{
		GroupID:     p.GroupID,
		ActorUserID: actor.userIDPtr(),
		ActorKind:   actor.kind,
		Action:      action,
		TargetType:  &targetType,
		TargetID:    p.TargetID,
		ProposalID:  &proposalID,
	}
	if hidden {
		entry.HiddenFromUserID = p.TargetUserID
	}
	return r.history.AddTx(ctx, tx, entry)
}

// auditTx writes an audit_log entry for the proposal. The details hold only the
// proposal ID, action, target type and ID, status and reason code: never the
// free-text reason.
func (r *ProposalRepository) auditTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, action string, actor proposalActor) error {
	resourceType := proposalResourceType
	resourceID := p.ID
	details := map[string]any{
		"proposal_id":   p.ID,
		"action":        p.Action,
		"target_type":   p.TargetType,
		"target_id":     p.TargetID,
		"status":        p.Status,
		"status_reason": p.StatusReason,
	}
	if err := r.audit.LogTx(ctx, tx, actor.userIDPtr(), action, &resourceType, &resourceID, details); err != nil {
		return fmt.Errorf("auditing proposal: %w", err)
	}
	return nil
}

// queueVoteNeededTx queues a vote_needed notice to the recipients for the
// proposal's current notice round. The caller holds the recipients' users locks.
func (r *ProposalRepository) queueVoteNeededTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, recipients []string) error {
	return QueueGovernanceNoticeTx(ctx, tx, GovernanceNotice{
		UserIDs:      recipients,
		Kind:         models.GovernanceNoticeVoteNeeded,
		DedupeKey:    fmt.Sprintf("proposal_vote:%s:%d", p.ID, p.NoticeRound),
		ResourceType: proposalResourceType,
		ResourceID:   p.ID,
	})
}
