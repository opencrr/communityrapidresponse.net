package models

import "time"

// Group proposal statuses. The open states are open, awaiting_acceptance,
// awaiting_groups and scheduled; the closed states are passed, failed, expired
// and cancelled.
const (
	GroupProposalOpen               = "open"
	GroupProposalAwaitingAcceptance = "awaiting_acceptance"
	GroupProposalAwaitingGroups     = "awaiting_groups"
	GroupProposalScheduled          = "scheduled"
	GroupProposalPassed             = "passed"
	GroupProposalFailed             = "failed"
	GroupProposalExpired            = "expired"
	GroupProposalCancelled          = "cancelled"
)

// Group proposal status reasons.
const (
	GroupProposalReasonRejected             = "rejected"
	GroupProposalReasonCancelledByProposer  = "cancelled_by_proposer"
	GroupProposalReasonPreconditionFailed   = "precondition_failed"
	GroupProposalReasonExpectedValueChanged = "expected_value_changed"
	GroupProposalReasonAdminsChanged        = "admins_changed"
)

// IsOpenGroupProposalStatus reports whether the status is one of the open states.
func IsOpenGroupProposalStatus(status string) bool {
	switch status {
	case GroupProposalOpen, GroupProposalAwaitingAcceptance, GroupProposalAwaitingGroups, GroupProposalScheduled:
		return true
	}
	return false
}

// GroupProposal is a row of group_proposals.
type GroupProposal struct {
	ID                   string     `json:"id"`
	GroupID              string     `json:"group_id"`
	Action               string     `json:"action"`
	TargetType           string     `json:"target_type"`
	TargetID             *string    `json:"target_id"`
	TargetUserID         *string    `json:"target_user_id"`
	SubjectUserID        *string    `json:"subject_user_id"`
	TargetFingerprint    *string    `json:"-"`
	Payload              *string    `json:"-"`
	Reason               *string    `json:"-"`
	ExpectedValue        *string    `json:"-"`
	PredictedLossChatIDs []string   `json:"predicted_loss_chat_ids,omitempty"`
	ProposedBy           *string    `json:"proposed_by"`
	CountsTowardLimit    bool       `json:"counts_toward_limit"`
	Status               string     `json:"status"`
	StatusReason         *string    `json:"status_reason"`
	OpenKey              *string    `json:"-"`
	ConnectionActionID   *string    `json:"connection_action_id,omitempty"`
	Round                int        `json:"round"`
	NoticeRound          int        `json:"notice_round"`
	CreatedAt            time.Time  `json:"created_at"`
	ExpiresAt            *time.Time `json:"expires_at"`
	ExecuteAfter         *time.Time `json:"execute_after"`
	ResolvedAt           *time.Time `json:"resolved_at"`
}

// GroupProposalVote is a row of group_proposal_votes.
type GroupProposalVote struct {
	ID                      string    `json:"id"`
	ProposalID              string    `json:"proposal_id"`
	AdminUserID             string    `json:"admin_user_id"`
	Approve                 bool      `json:"approve"`
	Round                   int       `json:"round"`
	AcknowledgedLossChatIDs []string  `json:"acknowledged_loss_chat_ids,omitempty"`
	GivenWhileFrozen        bool      `json:"given_while_frozen"`
	CreatedAt               time.Time `json:"created_at"`
	UpdatedAt               time.Time `json:"updated_at"`
}
