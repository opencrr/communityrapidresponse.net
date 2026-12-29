package models

import "time"

// Operator request kinds.
const (
	OperatorRequestKindReview           = "review"
	OperatorRequestKindMemberReview     = "member_review"
	OperatorRequestKindSoleAdminRemoval = "sole_admin_removal"
	OperatorRequestKindInactiveAdmin    = "inactive_admin"
	OperatorRequestKindRelist           = "relist"
	OperatorRequestKindRestoreShare     = "restore_share"
	OperatorRequestKindSoloAddition     = "solo_addition"
	OperatorRequestKindNoAdmins         = "no_admins"
	OperatorRequestKindBlockedCreator   = "blocked_creator"
)

// Operator request statuses.
const (
	OperatorRequestStatusOpen   = "open"
	OperatorRequestStatusClosed = "closed"
)

// GroupOperatorRequest is a request for the platform operators to review a group.
type GroupOperatorRequest struct {
	ID               string     `json:"id"`
	GroupID          string     `json:"group_id"`
	RequestedBy      *string    `json:"requested_by"`
	RequesterIsAdmin bool       `json:"requester_is_admin"`
	Kind             string     `json:"kind"`
	SoloAdditionID   *string    `json:"solo_addition_id"`
	TargetUserID     *string    `json:"target_user_id"`
	Reason           *string    `json:"-"`
	Status           string     `json:"status"`
	ExtendsFreeze    bool       `json:"extends_freeze"`
	NoticeSentAt     *time.Time `json:"notice_sent_at"`
	OperatorNote     *string    `json:"-"`
	CreatedAt        time.Time  `json:"created_at"`
	ClosedAt         *time.Time `json:"closed_at"`
}
