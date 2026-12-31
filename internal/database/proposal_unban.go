package database

import (
	"context"
	"database/sql"
	"errors"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const (
	unbanActionName        = "unban_member"
	unbanTargetType        = "ban"
	unbanBanNotFoundCode   = "ban_not_found"
	unbanHistoryAction     = "member_unbanned"
	unbanSelectLockedQuery = `SELECT id, user_id FROM group_blocked_users WHERE id = ? AND group_id = ? FOR UPDATE`
)

// unbanMemberAction lifts a group ban by consensus. The target is the group_blocked_users ID.
type unbanMemberAction struct{ r *ProposalRepository }

func (a *unbanMemberAction) Name() string       { return unbanActionName }
func (a *unbanMemberAction) TargetType() string { return unbanTargetType }

func (a *unbanMemberAction) Options() ActionOptions {
	return ActionOptions{RequiresActiveGroup: true}
}

func (a *unbanMemberAction) LookupUsers(ctx context.Context, groupID, targetID string) ([]string, error) {
	var userID sql.NullString
	err := a.r.db.QueryRowContext(ctx,
		`SELECT user_id FROM group_blocked_users WHERE id = ? AND group_id = ?`, targetID, groupID).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !userID.Valid {
		return nil, nil
	}
	return []string{userID.String}, nil
}

func (a *unbanMemberAction) Prepare(ctx context.Context, tx *sql.Tx, in ProposalInput) (PreparedProposal, error) {
	var id string
	var userID sql.NullString
	err := tx.QueryRowContext(ctx, unbanSelectLockedQuery, in.TargetID, in.GroupID).Scan(&id, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return PreparedProposal{}, &ProposalPreconditionError{Code: unbanBanNotFoundCode, Message: "ban not found"}
	}
	if err != nil {
		return PreparedProposal{}, err
	}
	prep := PreparedProposal{}
	if userID.Valid {
		prep.SubjectUserID = &userID.String
	}
	return prep, nil
}

func (a *unbanMemberAction) Recheck(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (string, error) {
	var id string
	var userID sql.NullString
	err := tx.QueryRowContext(ctx, unbanSelectLockedQuery, optStr(p.TargetID), p.GroupID).Scan(&id, &userID)
	if errors.Is(err, sql.ErrNoRows) {
		return models.GroupProposalReasonPreconditionFailed, nil
	}
	if err != nil {
		return "", err
	}
	return "", nil
}

func (a *unbanMemberAction) Execute(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (ProposalOutcome, error) {
	banID := optStr(p.TargetID)
	if err := a.r.groups.UnbanByIDTx(ctx, tx, p.GroupID, banID); err != nil {
		return ProposalOutcome{}, err
	}
	targetType := unbanTargetType
	actor := ExecutingActor(ctx)
	if err := a.r.history.AddTx(ctx, tx, models.GroupHistoryEntry{
		GroupID: p.GroupID, ActorUserID: actor, ActorKind: a.r.actorEntry(actor), Action: unbanHistoryAction,
		TargetType: &targetType, TargetID: &banID, ProposalID: &p.ID,
	}); err != nil {
		return ProposalOutcome{}, err
	}
	if err := a.r.auditTx(ctx, tx, p, models.AuditActionGroupProposalUnbanExecuted, actor, models.GroupProposalPassed, ""); err != nil {
		return ProposalOutcome{}, err
	}
	return ProposalOutcome{Status: models.GroupProposalPassed}, nil
}
