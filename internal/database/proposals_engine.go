package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const mysqlDuplicateKey = 1062

// CreateInput describes a new proposal.
type CreateInput struct {
	GroupID          string
	Action           string
	TargetID         string
	Reason           string
	Payload          json.RawMessage
	ProposerID       string
	AcknowledgedLoss []string
}

// VoteInput describes one admin's vote.
type VoteInput struct {
	GroupID          string
	ProposalID       string
	VoterID          string
	Approve          bool
	Round            int
	AcknowledgedLoss []string
}

// ReopenReason says why a proposal is reopened for votes.
type ReopenReason int

const (
	// ReopenContentChanged increases round and notice_round and deletes approvals.
	ReopenContentChanged ReopenReason = iota + 1
	// ReopenLossChanged increases notice_round only.
	ReopenLossChanged
	// ReopenFreezeOrAdminChange increases notice_round only.
	ReopenFreezeOrAdminChange
)

func (r *ProposalRepository) actorEntry(actor *string) (kind string) {
	if actor == nil {
		return "system"
	}
	return "admin"
}

// historyTx writes a proposal history entry. It is hidden from the target user until the proposal closes.
func (r *ProposalRepository) historyTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, action string, actor *string, hide bool) error {
	entry := models.GroupHistoryEntry{
		GroupID: p.GroupID, ActorUserID: actor, ActorKind: r.actorEntry(actor), Action: action,
		TargetType: &p.TargetType, TargetID: p.TargetID, ProposalID: &p.ID,
	}
	if hide {
		entry.HiddenFromUserID = p.TargetUserID
	}
	return r.history.AddTx(ctx, tx, entry)
}

// auditTx writes an audit row with no free text.
func (r *ProposalRepository) auditTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, auditAction string, actor *string, status, reason string) error {
	rt, id := proposalResourceType, p.ID
	details := map[string]any{
		"proposal_id": p.ID, "action": p.Action, "target_type": p.TargetType,
		"target_id": optStr(p.TargetID), "status": status, "reason": reason,
	}
	return r.audit.LogTx(ctx, tx, actor, auditAction, &rt, &id, details)
}

// closeTx closes a proposal. status is passed, failed, expired or cancelled. The caller holds
// the group and proposal locks and, when actor is not nil, the actor's users lock.
func (r *ProposalRepository) closeTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, status, reason string, actor *string) error {
	now := r.now()
	_, err := tx.ExecContext(ctx, `UPDATE group_proposals
		SET status = ?, status_reason = ?, resolved_at = ?, open_key = NULL, payload = NULL, reason = NULL,
		    expected_value = NULL, target_fingerprint = NULL, predicted_loss_chat_ids = NULL
		WHERE id = ?`, status, nullIfEmpty(reason), now, p.ID)
	if err != nil {
		return fmt.Errorf("closing proposal: %w", err)
	}
	p.Status, p.StatusReason, p.ResolvedAt = status, nullIfEmpty(reason), &now
	p.OpenKey, p.Payload, p.Reason, p.ExpectedValue, p.TargetFingerprint, p.PredictedLossChatIDs = nil, nil, nil, nil, nil, nil

	var historyAction, auditAction string
	switch status {
	case models.GroupProposalPassed:
		historyAction, auditAction = "proposal_passed", models.AuditActionGroupProposalPassed
	case models.GroupProposalFailed:
		historyAction, auditAction = "proposal_failed", models.AuditActionGroupProposalFailed
	case models.GroupProposalExpired:
		historyAction, auditAction = "proposal_expired", models.AuditActionGroupProposalExpired
	case models.GroupProposalCancelled:
		historyAction, auditAction = "proposal_cancelled", models.AuditActionGroupProposalCancelled
	default:
		return fmt.Errorf("closing proposal with status %q", status)
	}
	if err := r.historyTx(ctx, tx, p, historyAction, actor, false); err != nil {
		return err
	}
	if err := r.history.UnhideProposalTx(ctx, tx, p.ID); err != nil {
		return err
	}
	return r.auditTx(ctx, tx, p, auditAction, actor, status, reason)
}

func (r *ProposalRepository) insertVoteTx(ctx context.Context, tx *sql.Tx, proposalID, adminID string,
	approve bool, round int, ack []string, frozen bool) error {
	var ackJSON *string
	if approve {
		s := "[]"
		if e := encodeIDs(ack); e != nil {
			s = *e
		}
		ackJSON = &s
	}
	now := r.now()
	_, err := tx.ExecContext(ctx, `
		INSERT INTO group_proposal_votes (id, proposal_id, admin_user_id, approve, round, acknowledged_loss_chat_ids,
		                                  given_while_frozen, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE approve = VALUES(approve), round = VALUES(round),
		    acknowledged_loss_chat_ids = VALUES(acknowledged_loss_chat_ids),
		    given_while_frozen = VALUES(given_while_frozen), updated_at = VALUES(updated_at)`,
		uuid.New().String(), proposalID, adminID, approve, round, ackJSON, frozen, now, now)
	if err != nil {
		return fmt.Errorf("recording vote: %w", err)
	}
	return nil
}

func (r *ProposalRepository) queueVoteNeededTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, recipients []string) error {
	return QueueGovernanceNoticeTx(ctx, tx, GovernanceNotice{
		UserIDs: recipients, Kind: models.GovernanceNoticeVoteNeeded,
		DedupeKey:    fmt.Sprintf(proposalNoticeKeyFormat, p.ID, p.NoticeRound),
		ResourceType: proposalResourceType, ResourceID: p.ID,
	})
}

func without(ids []string, id string) []string {
	out := make([]string, 0, len(ids))
	for _, x := range ids {
		if x != id {
			out = append(out, x)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Create

// Create opens a proposal. confirm, when not nil, runs under the caller's users lock.
func (r *ProposalRepository) Create(ctx context.Context, in CreateInput, confirm func(*LockedUserAuth) error) (*models.GroupProposal, error) {
	action, ok := r.Action(in.Action)
	if !ok {
		return nil, ErrUnknownAction
	}
	opts := action.Options()
	in.ProposerID = canonicalID(in.ProposerID)
	var created *models.GroupProposal
	lookup := func() ([]string, error) { return action.LookupUsers(ctx, in.GroupID, in.TargetID) }
	err := r.withLocks(ctx, lockParams{groupID: in.GroupID, callerID: in.ProposerID, lookup: lookup, creating: true, confirm: confirm},
		func(tx *sql.Tx, st *lockedState) (error, error) {
			created = nil
			p, err := r.createTx(ctx, tx, st, in, action, opts)
			created = p
			return nil, err
		})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (r *ProposalRepository) createTx(ctx context.Context, tx *sql.Tx, st *lockedState, in CreateInput,
	action ProposalAction, opts ActionOptions) (*models.GroupProposal, error) {
	// 1. Input.
	if utf8.RuneCountInString(in.Reason) > proposalMaxReasonRunes {
		return nil, fmt.Errorf("%w: reason is too long", ErrInvalidProposal)
	}
	// 2. Group status.
	if opts.RequiresActiveGroup {
		var status string
		if err := tx.QueryRowContext(ctx, "SELECT status FROM `groups` WHERE id = ? LOCK IN SHARE MODE", in.GroupID).Scan(&status); err != nil {
			return nil, err
		}
		if status != "active" {
			return nil, ErrGroupNotActive
		}
	}
	// 3. Proposer.
	if !containsID(st.eligible, in.ProposerID) {
		return nil, ErrNotEligibleAdmin
	}
	// 4. Prepare.
	prep, err := action.Prepare(ctx, tx, ProposalInput{
		GroupID: in.GroupID, TargetID: in.TargetID, ProposerID: in.ProposerID, Reason: in.Reason, Payload: in.Payload,
	})
	if err != nil {
		return nil, err
	}
	prep.TargetUserID, prep.SubjectUserID = canonicalIDPtr(prep.TargetUserID), canonicalIDPtr(prep.SubjectUserID)
	for _, id := range []*string{prep.TargetUserID, prep.SubjectUserID} {
		if id != nil {
			if _, ok := st.locked[*id]; !ok {
				return nil, errLockSetChanged
			}
		}
	}
	var targetUser string
	if prep.TargetUserID != nil {
		targetUser = *prep.TargetUserID
	}
	sets := NewAdminSets(st.eligible, targetUser)
	if !containsID(sets.Voting, in.ProposerID) {
		return nil, ErrNotEligibleAdmin
	}
	// 5. Winnable.
	if !opts.AllowUnwinnable && !sets.CanReachThreshold() {
		return nil, ErrCannotReachThreshold
	}
	// 6. Open-proposal limit. This count spans every group, so it is a plain SELECT: a locking
	// read would lock other groups' proposals after users, against the lock order. It and the
	// repeat-limit read below are this transaction's first non-locking reads, so their snapshot
	// is taken after the proposer's users lock, which serialises every creation by the same proposer.
	now := r.now()
	if !opts.ExemptFromOpenLimit {
		var open int
		err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM group_proposals
			WHERE proposed_by = ? AND counts_toward_limit = TRUE
			  AND status IN ('open', 'awaiting_acceptance', 'awaiting_groups', 'scheduled')
			  AND NOT (status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at < ?)`,
			in.ProposerID, now).Scan(&open)
		if err != nil {
			return nil, err
		}
		if open >= proposalOpenLimit {
			return nil, ErrOpenProposalLimit
		}
	}
	// 7. Repeat limit. The group lock serialises it.
	repeatQuery := `SELECT MAX(resolved_at) FROM group_proposals
		WHERE group_id = ? AND proposed_by = ? AND action = ? AND `
	repeatArgs := []any{in.GroupID, in.ProposerID, action.Name()}
	if opts.RepeatByTargetUser {
		repeatQuery += `target_user_id <=> ?`
		repeatArgs = append(repeatArgs, prep.TargetUserID)
	} else {
		repeatQuery += `target_type = ? AND target_id <=> ?`
		repeatArgs = append(repeatArgs, action.TargetType(), nullIfEmpty(in.TargetID))
	}
	repeatQuery += ` AND ((status = 'failed' AND status_reason = 'rejected')
		OR (status = 'cancelled' AND status_reason = 'cancelled_by_proposer')) AND resolved_at > ?`
	repeatArgs = append(repeatArgs, now.Add(-proposalRepeatWindow))
	var last sql.NullTime
	if err := tx.QueryRowContext(ctx, repeatQuery, repeatArgs...).Scan(&last); err != nil {
		return nil, err
	}
	if last.Valid {
		return nil, &RepeatLimitedError{Until: last.Time.Add(proposalRepeatWindow)}
	}

	// 8. Lost keys.
	expires := now.Add(proposalLifetime)
	openKeyTarget := prep.OpenKeyTarget
	if openKeyTarget == "" {
		openKeyTarget = in.TargetID
	}
	openKey := fmt.Sprintf("%s:%s:%s", in.GroupID, action.Name(), openKeyTarget)
	p := &models.GroupProposal{
		ID: uuid.New().String(), GroupID: in.GroupID, Action: action.Name(), TargetType: action.TargetType(),
		TargetID: nullIfEmpty(in.TargetID), TargetUserID: prep.TargetUserID, SubjectUserID: prep.SubjectUserID,
		TargetFingerprint: nullIfEmpty(prep.TargetFingerprint), Reason: nullIfEmpty(in.Reason),
		ExpectedValue: nullIfEmpty(prep.ExpectedValue), ProposedBy: &in.ProposerID,
		CountsTowardLimit: !opts.ExemptFromOpenLimit, Status: models.GroupProposalOpen, OpenKey: &openKey,
		Round: 1, NoticeRound: 1, CreatedAt: now, ExpiresAt: &expires,
	}
	if len(prep.Payload) > 0 {
		s := string(prep.Payload)
		p.Payload = &s
	}
	loss, err := r.loss.PredictLossTx(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	loss = normalizeIDs(loss)
	ack := normalizeIDs(in.AcknowledgedLoss)
	if !covers(ack, loss) {
		return nil, &LossWarningChangedError{Predicted: loss}
	}
	p.PredictedLossChatIDs = loss
	if len(loss) == 0 {
		p.PredictedLossChatIDs = nil
	}

	// 9. Insert.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO group_proposals (id, group_id, action, target_type, target_id, target_user_id, subject_user_id,
		    target_fingerprint, payload, reason, expected_value, predicted_loss_chat_ids, proposed_by,
		    counts_toward_limit, status, open_key, round, notice_round, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, 1, 1, ?, ?)`,
		p.ID, p.GroupID, p.Action, p.TargetType, p.TargetID, p.TargetUserID, p.SubjectUserID,
		p.TargetFingerprint, p.Payload, p.Reason, p.ExpectedValue, encodeIDs(loss), p.ProposedBy,
		p.CountsTowardLimit, openKey, now, expires)
	if err != nil {
		var myErr *mysql.MySQLError
		if errors.As(err, &myErr) && myErr.Number == mysqlDuplicateKey {
			var existing string
			if qerr := tx.QueryRowContext(ctx, `SELECT id FROM group_proposals WHERE open_key = ? LOCK IN SHARE MODE`, openKey).Scan(&existing); qerr == nil {
				return nil, &ProposalExistsError{ID: existing}
			}
		}
		return nil, fmt.Errorf("inserting proposal: %w", err)
	}
	// 10. Proposer's vote.
	if !opts.NoProposerApproval {
		frozen, err := r.freeze.IsFrozenTx(ctx, tx, in.GroupID)
		if err != nil {
			return nil, err
		}
		if err := r.insertVoteTx(ctx, tx, p.ID, in.ProposerID, true, 1, ack, frozen); err != nil {
			return nil, err
		}
	}
	// 11. Record and notify.
	if err := r.historyTx(ctx, tx, p, "proposal_created", &in.ProposerID, true); err != nil {
		return nil, err
	}
	if err := r.auditTx(ctx, tx, p, models.AuditActionGroupProposalCreated, &in.ProposerID, p.Status, ""); err != nil {
		return nil, err
	}
	if err := r.queueVoteNeededTx(ctx, tx, p, without(sets.Voting, in.ProposerID)); err != nil {
		return nil, err
	}
	return p, nil
}

// ---------------------------------------------------------------------------
// Vote

// Vote records an admin's approval or rejection. confirm, when not nil, runs under the voter's users lock.
func (r *ProposalRepository) Vote(ctx context.Context, in VoteInput, confirm func(*LockedUserAuth) error) (*models.GroupProposal, error) {
	var result *models.GroupProposal
	in.VoterID = canonicalID(in.VoterID)
	err := r.withLocks(ctx, lockParams{groupID: in.GroupID, proposalID: in.ProposalID, callerID: in.VoterID, confirm: confirm},
		func(tx *sql.Tx, st *lockedState) (error, error) {
			result = nil
			p := st.proposal
			// 1. Not found.
			if p.TargetUserID != nil && *p.TargetUserID == in.VoterID {
				return nil, ErrProposalNotFound
			}
			// 2. Expiry. The expiry commits, so it is reported after the transaction.
			if r.expired(p) {
				if err := r.closeTx(ctx, tx, p, models.GroupProposalExpired, "", nil); err != nil {
					return nil, err
				}
				return ErrProposalClosed, nil
			}
			// 3. Closed.
			if p.Status != models.GroupProposalOpen && p.Status != models.GroupProposalAwaitingAcceptance {
				return nil, ErrProposalClosed
			}
			// 4. Voter.
			var targetUser string
			if p.TargetUserID != nil {
				targetUser = *p.TargetUserID
			}
			sets := NewAdminSets(st.eligible, targetUser)
			if !containsID(sets.Voting, in.VoterID) {
				return nil, ErrNotEligibleAdmin
			}
			// 5. Round.
			if in.Round != p.Round {
				return nil, ErrRoundMismatch
			}
			// 6. Loss check.
			loss, err := r.loss.PredictLossTx(ctx, tx, p)
			if err != nil {
				return nil, err
			}
			loss = normalizeIDs(loss)
			ack := normalizeIDs(in.AcknowledgedLoss)
			if in.Approve && !covers(ack, loss) {
				return nil, &LossWarningChangedError{Predicted: loss}
			}
			// 7. Upsert the vote.
			frozen, err := r.freeze.IsFrozenTx(ctx, tx, p.GroupID)
			if err != nil {
				return nil, err
			}
			if err := r.insertVoteTx(ctx, tx, p.ID, in.VoterID, in.Approve, in.Round, ack, frozen); err != nil {
				return nil, err
			}
			// 8. Record.
			histAction := "proposal_rejected"
			if in.Approve {
				histAction = "proposal_approved"
			}
			if err := r.historyTx(ctx, tx, p, histAction, &in.VoterID, true); err != nil {
				return nil, err
			}
			if err := r.auditTx(ctx, tx, p, models.AuditActionGroupProposalVoted, &in.VoterID, p.Status, ""); err != nil {
				return nil, err
			}
			// 9. Evaluate.
			if err := r.evaluateTx(ctx, tx, p, st.eligible, evalInput{
				byApproval: in.Approve, failReason: models.GroupProposalReasonRejected, actor: &in.VoterID, loss: loss,
			}); err != nil {
				return nil, err
			}
			// 10. Loss changed.
			oldLoss := normalizeIDs(p.PredictedLossChatIDs)
			if models.IsOpenGroupProposalStatus(p.Status) && !sameIDList(loss, oldLoss) {
				if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET predicted_loss_chat_ids = ? WHERE id = ?`,
					encodeIDs(loss), p.ID); err != nil {
					return nil, fmt.Errorf("storing predicted loss: %w", err)
				}
				p.PredictedLossChatIDs = loss
				if p.Status == models.GroupProposalOpen {
					votes, err := loadVotes(ctx, tx, p.ID, true)
					if err != nil {
						return nil, err
					}
					stopped := false
					for _, v := range votes {
						if v.Approve && containsID(sets.Voting, v.AdminUserID) && !v.GivenWhileFrozen &&
							covers(v.Acknowledged, oldLoss) && !covers(v.Acknowledged, loss) {
							stopped = true
						}
					}
					if stopped {
						if err := r.ReopenTx(ctx, tx, p.ID, ReopenLossChanged); err != nil {
							return nil, err
						}
						p.NoticeRound++
					}
				}
			}
			result = p
			return nil, nil
		})
	if err != nil {
		return nil, err
	}
	return result, nil
}

type executingActorKey struct{}

func withExecutingActor(ctx context.Context, actor *string) context.Context {
	return context.WithValue(ctx, executingActorKey{}, actor)
}

// ExecutingActor returns, inside an action's Execute, the admin whose vote is executing the
// proposal, or nil when the system is. Actions use it for their own history and audit entries.
func ExecutingActor(ctx context.Context) *string {
	actor, _ := ctx.Value(executingActorKey{}).(*string)
	return actor
}

type evalInput struct {
	byApproval bool
	failReason string
	actor      *string // nil for the system
	loss       []string
}

// countVotes returns the counting approvals and rejections among the votes.
func countVotes(votes []proposalVote, voting, loss []string) (approvals, rejections int) {
	for _, v := range votes {
		if !containsID(voting, v.AdminUserID) || v.GivenWhileFrozen {
			continue
		}
		if !v.Approve {
			rejections++
		} else if covers(v.Acknowledged, loss) {
			approvals++
		}
	}
	return approvals, rejections
}

// evaluateTx fails or passes the proposal. The caller holds the group lock, the proposal
// lock and the users locks of every eligible admin. p is updated in place.
func (r *ProposalRepository) evaluateTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal, eligible []string, in evalInput) error {
	var targetUser string
	if p.TargetUserID != nil {
		targetUser = *p.TargetUserID
	}
	sets := NewAdminSets(eligible, targetUser)
	threshold := ConsensusThreshold(len(sets.Counted))
	votes, err := loadVotes(ctx, tx, p.ID, true)
	if err != nil {
		return err
	}
	approvals, rejections := countVotes(votes, sets.Voting, in.loss)

	if rejections >= 1 && len(sets.Voting)-rejections < threshold {
		return r.closeTx(ctx, tx, p, models.GroupProposalFailed, in.failReason, in.actor)
	}
	if !in.byApproval || p.Status != models.GroupProposalOpen || approvals < threshold {
		return nil
	}
	frozen, err := r.freeze.IsFrozenTx(ctx, tx, p.GroupID)
	if err != nil {
		return err
	}
	if frozen {
		return nil
	}
	action, ok := r.Action(p.Action)
	if !ok {
		return ErrUnknownAction
	}
	reason, err := action.Recheck(ctx, tx, p)
	if err != nil {
		return err
	}
	if reason != "" {
		return r.closeTx(ctx, tx, p, models.GroupProposalFailed, reason, in.actor)
	}
	outcome, err := action.Execute(withExecutingActor(ctx, in.actor), tx, p)
	if err != nil {
		return err
	}
	switch outcome.Status {
	case models.GroupProposalPassed:
		return r.closeTx(ctx, tx, p, models.GroupProposalPassed, "", in.actor)
	case models.GroupProposalAwaitingAcceptance, models.GroupProposalAwaitingGroups, models.GroupProposalScheduled:
		if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET status = ?, execute_after = ? WHERE id = ?`,
			outcome.Status, outcome.ExecuteAfter, p.ID); err != nil {
			return fmt.Errorf("updating proposal status: %w", err)
		}
		p.Status, p.ExecuteAfter = outcome.Status, outcome.ExecuteAfter
		if err := r.historyTx(ctx, tx, p, "proposal_status_changed", in.actor, true); err != nil {
			return err
		}
		return r.auditTx(ctx, tx, p, models.AuditActionGroupProposalStatusChanged, in.actor, p.Status, "")
	default:
		return fmt.Errorf("action %s returned status %q", p.Action, outcome.Status)
	}
}

// ---------------------------------------------------------------------------
// Reopen, re-evaluate

// ReopenTx reopens an open proposal for votes and queues vote_needed notices to V. The caller
// holds the group lock, the proposal lock and the users locks of V. It never waits for a users
// row outside V; see votingAdminsTx.
func (r *ProposalRepository) ReopenTx(ctx context.Context, tx *sql.Tx, proposalID string, reason ReopenReason) error {
	p, err := loadProposal(ctx, tx, proposalID, true)
	if err != nil {
		return err
	}
	switch reason {
	case ReopenContentChanged:
		if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET round = round + 1, notice_round = notice_round + 1 WHERE id = ?`, p.ID); err != nil {
			return fmt.Errorf("reopening proposal: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM group_proposal_votes WHERE proposal_id = ? AND approve = TRUE`, p.ID); err != nil {
			return fmt.Errorf("discarding approvals: %w", err)
		}
		p.Round++
	case ReopenLossChanged, ReopenFreezeOrAdminChange:
		if _, err := tx.ExecContext(ctx, `UPDATE group_proposals SET notice_round = notice_round + 1 WHERE id = ?`, p.ID); err != nil {
			return fmt.Errorf("reopening proposal: %w", err)
		}
	default:
		return fmt.Errorf("unknown reopen reason %d", reason)
	}
	p.NoticeRound++
	voting, err := votingAdminsTx(ctx, tx, p)
	if err != nil {
		return err
	}
	if err := r.queueVoteNeededTx(ctx, tx, p, voting); err != nil {
		return err
	}
	if err := r.historyTx(ctx, tx, p, "proposal_reopened", nil, true); err != nil {
		return err
	}
	return r.auditTx(ctx, tx, p, models.AuditActionGroupProposalReopened, nil, p.Status, "")
}

// votingAdminsTx returns V for the proposal: its group's eligible admins without its target
// user, sorted. The caller holds the group lock and the users locks of V, taken before the
// transaction's first non-locking read.
//
// It never locks a users row outside V. A locking read locks every row it examines, including
// those its WHERE clause then filters out, so the eligibility filter runs first as a plain read.
// Its snapshot is taken after the caller's users locks, so it sees V's rows as they are now.
// Ineligible admins and the target are never read with a lock. The remaining candidates are
// then reread with a shared lock that skips rows another transaction holds: the caller's own
// locks never conflict, so every member of V is read, and a row another transaction holds
// cannot be in V.
func votingAdminsTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) ([]string, error) {
	query := `SELECT gm.user_id FROM group_members gm
		JOIN users u ON u.id = gm.user_id
		LEFT JOIN group_blocked_users gbu ON gbu.group_id = gm.group_id AND gbu.user_id = gm.user_id
		WHERE gm.group_id = ? AND gm.is_admin = TRUE AND gbu.id IS NULL
		  AND u.is_blocked = FALSE AND u.deleted_at IS NULL AND u.is_superuser = FALSE`
	args := []any{p.GroupID}
	if p.TargetUserID != nil {
		query += ` AND gm.user_id <> ?`
		args = append(args, *p.TargetUserID)
	}
	candidates, err := queryIDs(ctx, tx, query+` ORDER BY gm.user_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading admin members: %w", err)
	}
	if len(candidates) == 0 {
		return []string{}, nil
	}
	args = make([]any, len(candidates))
	for i, id := range candidates {
		args[i] = id
	}
	ids, err := queryIDs(ctx, tx, `SELECT id FROM users
		WHERE id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(candidates)), ",")+`)
		  AND is_blocked = FALSE AND deleted_at IS NULL AND is_superuser = FALSE
		ORDER BY id LOCK IN SHARE MODE SKIP LOCKED`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading voting admins: %w", err)
	}
	return canonicalIDs(ids), nil
}

// ReevaluateGroupTx evaluates each proposal with byApproval = false after the group's admins
// changed. It can fail a proposal with admins_changed, but never passes one. The caller holds
// the group lock, the locks from LockOpenProposalsTx and the users locks of every is_admin
// member, in that order.
func (r *ProposalRepository) ReevaluateGroupTx(ctx context.Context, tx *sql.Tx, groupID string, proposalIDs []string) error {
	eligible, err := EligibleAdminsTx(ctx, tx, groupID)
	if err != nil {
		return err
	}
	eligible = canonicalIDs(eligible)
	for _, id := range proposalIDs {
		p, err := loadProposal(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if !models.IsOpenGroupProposalStatus(p.Status) || p.GroupID != groupID {
			continue
		}
		loss, err := r.loss.PredictLossTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := r.evaluateTx(ctx, tx, p, eligible, evalInput{
			failReason: models.GroupProposalReasonAdminsChanged, loss: normalizeIDs(loss),
		}); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Cancel

// Cancel lets the proposer withdraw an open proposal.
func (r *ProposalRepository) Cancel(ctx context.Context, groupID, proposalID, callerID string) error {
	callerID = canonicalID(callerID)
	return r.withLocks(ctx, lockParams{groupID: groupID, proposalID: proposalID, callerID: callerID},
		func(tx *sql.Tx, st *lockedState) (error, error) {
			p := st.proposal
			if p.TargetUserID != nil && *p.TargetUserID == callerID {
				return nil, ErrProposalNotFound
			}
			if r.expired(p) {
				if err := r.closeTx(ctx, tx, p, models.GroupProposalExpired, "", nil); err != nil {
					return nil, err
				}
				return ErrProposalClosed, nil
			}
			if p.Status != models.GroupProposalOpen && p.Status != models.GroupProposalAwaitingAcceptance {
				return nil, ErrProposalClosed
			}
			if p.ProposedBy == nil || *p.ProposedBy != callerID || !containsID(st.eligible, callerID) {
				return nil, ErrNotProposer
			}
			return nil, r.closeTx(ctx, tx, p, models.GroupProposalCancelled, models.GroupProposalReasonCancelledByProposer, &callerID)
		})
}

// ---------------------------------------------------------------------------
// Jobs

// ExpireProposals closes open and awaiting_acceptance proposals whose expires_at has passed.
// scheduled and awaiting_groups proposals never expire here. It returns the number closed.
func (r *ProposalRepository) ExpireProposals(ctx context.Context) (int, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, group_id FROM group_proposals
		WHERE status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at < ?`, r.now())
	if err != nil {
		return 0, err
	}
	type pair struct{ id, groupID string }
	var due []pair
	for rows.Next() {
		var pr pair
		if err := rows.Scan(&pr.id, &pr.groupID); err != nil {
			_ = rows.Close()
			return 0, err
		}
		due = append(due, pr)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()

	closed := 0
	for _, pr := range due {
		var did bool
		err := r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
			did = false
			if err := LockGroupsTx(ctx, tx, pr.groupID); err != nil {
				if errors.Is(err, ErrLockTargetMissing) {
					return nil
				}
				return err
			}
			p, err := loadProposal(ctx, tx, pr.id, true)
			if errors.Is(err, ErrProposalNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if !r.expired(p) {
				return nil
			}
			did = true
			return r.closeTx(ctx, tx, p, models.GroupProposalExpired, "", nil)
		})
		if err != nil {
			return closed, err
		}
		if did {
			closed++
		}
	}
	return closed, nil
}

// PurgeClosedOlderThan deletes closed proposals resolved more than age ago, in batches of 1,000.
// Their votes go with them by cascade.
func (r *ProposalRepository) PurgeClosedOlderThan(ctx context.Context, age time.Duration) (int64, error) {
	return purgeInBatches(ctx, r.db,
		`DELETE FROM group_proposals WHERE status IN ('passed', 'failed', 'expired', 'cancelled') AND resolved_at < ? LIMIT ?`,
		r.now().Add(-age))
}
