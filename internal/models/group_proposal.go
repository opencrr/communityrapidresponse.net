package models

import (
	"encoding/json"
	"time"
)

// Group proposal statuses. The open states are open, awaiting_acceptance,
// awaiting_groups and scheduled; the closed states are passed, failed, expired
// and cancelled.
const (
	GroupProposalStatusOpen               = "open"
	GroupProposalStatusAwaitingAcceptance = "awaiting_acceptance"
	GroupProposalStatusAwaitingGroups     = "awaiting_groups"
	GroupProposalStatusScheduled          = "scheduled"
	GroupProposalStatusPassed             = "passed"
	GroupProposalStatusFailed             = "failed"
	GroupProposalStatusExpired            = "expired"
	GroupProposalStatusCancelled          = "cancelled"
)

// Group proposal status reasons, stored in status_reason when a proposal closes.
const (
	GroupProposalReasonRejected             = "rejected"
	GroupProposalReasonCancelledByProposer  = "cancelled_by_proposer"
	GroupProposalReasonPreconditionFailed   = "precondition_failed"
	GroupProposalReasonExpectedValueChanged = "expected_value_changed"
	GroupProposalReasonAdminsChanged        = "admins_changed"
)

// IsGroupProposalOpenStatus reports whether status is one of the open states.
func IsGroupProposalOpenStatus(status string) bool {
	switch status {
	case GroupProposalStatusOpen, GroupProposalStatusAwaitingAcceptance,
		GroupProposalStatusAwaitingGroups, GroupProposalStatusScheduled:
		return true
	}
	return false
}

// IsGroupProposalClosedStatus reports whether status is one of the closed states.
func IsGroupProposalClosedStatus(status string) bool {
	switch status {
	case GroupProposalStatusPassed, GroupProposalStatusFailed,
		GroupProposalStatusExpired, GroupProposalStatusCancelled:
		return true
	}
	return false
}

// GroupProposal is a consensus proposal in a group, one row of group_proposals.
type GroupProposal struct {
	ID                   string          `json:"id"`
	GroupID              string          `json:"group_id"`
	Action               string          `json:"action"`
	TargetType           string          `json:"target_type"`
	TargetID             *string         `json:"target_id"`
	TargetUserID         *string         `json:"target_user_id"`
	SubjectUserID        *string         `json:"subject_user_id"`
	TargetFingerprint    *string         `json:"-"`
	Payload              json.RawMessage `json:"-"`
	Reason               *string         `json:"-"`
	ExpectedValue        *string         `json:"-"`
	PredictedLossChatIDs []string        `json:"predicted_loss_chat_ids"`
	ProposedBy           *string         `json:"proposed_by"`
	CountsTowardLimit    bool            `json:"counts_toward_limit"`
	Status               string          `json:"status"`
	StatusReason         *string         `json:"status_reason"`
	OpenKey              *string         `json:"-"`
	ConnectionActionID   *string         `json:"connection_action_id"`
	Round                int             `json:"round"`
	NoticeRound          int             `json:"notice_round"`
	CreatedAt            time.Time       `json:"created_at"`
	ExpiresAt            *time.Time      `json:"expires_at"`
	ExecuteAfter         *time.Time      `json:"execute_after"`
	ResolvedAt           *time.Time      `json:"resolved_at"`
}

// GroupProposalVote is one admin's current vote on a proposal, one row of group_proposal_votes.
type GroupProposalVote struct {
	ID                      string    `json:"id"`
	ProposalID              string    `json:"proposal_id"`
	AdminUserID             string    `json:"admin_user_id"`
	Approve                 bool      `json:"approve"`
	Round                   int       `json:"round"`
	AcknowledgedLossChatIDs []string  `json:"acknowledged_loss_chat_ids"`
	GivenWhileFrozen        bool      `json:"given_while_frozen"`
	CreatedAt               time.Time `json:"created_at"`
	UpdatedAt               time.Time `json:"updated_at"`
}
