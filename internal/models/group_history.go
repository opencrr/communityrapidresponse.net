package models

import "time"

// GroupHistoryEntry is one row of a group's governance history. It holds no free text.
type GroupHistoryEntry struct {
	ID                    string     `json:"id"`
	GroupID               string     `json:"-"`
	ActorUserID           *string    `json:"actor_user_id"`
	ActorUsername         *string    `json:"actor_username"`
	ActorKind             string     `json:"actor_kind"`
	Action                string     `json:"action"`
	TargetType            *string    `json:"target_type"`
	TargetID              *string    `json:"target_id"`
	ProposalID            *string    `json:"proposal_id"`
	HiddenFromUserID      *string    `json:"-"`
	HiddenFromFingerprint *string    `json:"-"`
	CreatedAt             time.Time  `json:"created_at"`
	GroupDeletedAt        *time.Time `json:"-"`
}

// GroupHistoryCursor marks the position after which the next page of history starts.
type GroupHistoryCursor struct {
	CreatedAt time.Time
	ID        string
}
