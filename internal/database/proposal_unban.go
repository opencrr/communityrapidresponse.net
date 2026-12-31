package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const (
	unbanActionName       = "unban_member"
	unbanTargetType       = "ban"
	unbanPreconditionCode = "ban_not_found"
	historyMemberUnbanned = "member_unbanned"
)

// unbanMemberAction lifts a ban, by its group_blocked_users ID, once the group's
// admins approve. It has no target user: the banned person does not vote on or
// see proposals anyway. The subject is the ban's user_id, which may be NULL for an
// orphaned ban; bans are kept for deleted accounts, so this lifts those too. A
// later task adds the fingerprint lock to this path.
type unbanMemberAction struct {
	history *GroupHistoryRepository
	audit   *AuditRepository
}

func (a *unbanMemberAction) Name() string       { return unbanActionName }
func (a *unbanMemberAction) TargetType() string { return unbanTargetType }

func (a *unbanMemberAction) Options() ActionOptions {
	return ActionOptions{RequiresActiveGroup: true}
}

// LookupUsers returns the ban's user_id, read without a lock, when it is not NULL.
func (a *unbanMemberAction) LookupUsers(ctx context.Context, groupID, targetID string) ([]string, error) {
	db, ok := proposalDBFromContext(ctx)
	if !ok {
		db = a.history.db
	}
	var userID *string
	err := db.QueryRowContext(ctx, `SELECT user_id FROM group_blocked_users WHERE id = ? AND group_id = ?`,
		targetID, groupID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && userID == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("looking up ban: %w", err)
	}
	return []string{*userID}, nil
}

func readBanTx(ctx context.Context, tx *sql.Tx, groupID, banID string) (*string, error) {
	var id string
	var userID *string
	err := tx.QueryRowContext(ctx, `SELECT id, user_id FROM group_blocked_users WHERE id = ? AND group_id = ? FOR UPDATE`,
		banID, groupID).Scan(&id, &userID)
	if err != nil {
		return nil, err
	}
	return userID, nil
}

// Prepare checks that the ban exists with a locking read and returns its user as the subject.
func (a *unbanMemberAction) Prepare(ctx context.Context, tx *sql.Tx, in ProposalInput) (PreparedProposal, error) {
	userID, err := readBanTx(ctx, tx, in.GroupID, in.TargetID)
	if errors.Is(err, sql.ErrNoRows) {
		return PreparedProposal{}, &ProposalPreconditionError{Code: unbanPreconditionCode, Message: "the ban does not exist"}
	}
	if err != nil {
		return PreparedProposal{}, fmt.Errorf("reading ban: %w", err)
	}
	prep := PreparedProposal{}
	if userID != nil {
		prep.SubjectUserID = *userID
	}
	return prep, nil
}

// Recheck confirms the ban still exists under the execution locks.
func (a *unbanMemberAction) Recheck(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (string, error) {
	if p.TargetID == nil {
		return models.GroupProposalReasonPreconditionFailed, nil
	}
	_, err := readBanTx(ctx, tx, p.GroupID, *p.TargetID)
	if errors.Is(err, sql.ErrNoRows) {
		return models.GroupProposalReasonPreconditionFailed, nil
	}
	if err != nil {
		return "", fmt.Errorf("rechecking ban: %w", err)
	}
	return "", nil
}

// Execute lifts the ban and records member_unbanned in history and the audit log.
func (a *unbanMemberAction) Execute(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (ProposalOutcome, error) {
	if p.TargetID == nil {
		return ProposalOutcome{}, ErrBanNotFound
	}
	if err := unbanByIDTx(ctx, tx, p.GroupID, *p.TargetID); err != nil {
		return ProposalOutcome{}, err
	}
	actor := systemActor
	if userID, ok := ProposalActorFromContext(ctx); ok {
		actor = adminActor(userID)
	}
	targetType := unbanTargetType
	proposalID := p.ID
	if err := a.history.AddTx(ctx, tx, models.GroupHistoryEntry{
		GroupID:     p.GroupID,
		ActorUserID: actor.userIDPtr(),
		ActorKind:   actor.kind,
		Action:      historyMemberUnbanned,
		TargetType:  &targetType,
		TargetID:    p.TargetID,
		ProposalID:  &proposalID,
	}); err != nil {
		return ProposalOutcome{}, err
	}
	resourceType := "group"
	groupID := p.GroupID
	details := map[string]any{"proposal_id": p.ID, "ban_id": *p.TargetID, "subject_user_id": p.SubjectUserID}
	if err := a.audit.LogTx(ctx, tx, actor.userIDPtr(), models.AuditActionGroupMemberUnbanned, &resourceType, &groupID, details); err != nil {
		return ProposalOutcome{}, fmt.Errorf("auditing unban: %w", err)
	}
	return ProposalOutcome{Status: models.GroupProposalStatusPassed}, nil
}
