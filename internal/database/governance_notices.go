package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const (
	maxDedupeKeyBytes  = 191
	maxResourceIDBytes = 36
)

// ErrInvalidGovernanceNotice is returned when a governance notice fails validation.
var ErrInvalidGovernanceNotice = errors.New("invalid governance notice")

// GovernanceNotice describes one notice sent to each of UserIDs.
//
// A dedupe key names one event, and every recipient of that event gets the same key.
// Its form is "<event>:<id>", with more parts where one ID is not enough, for example
// "proposal_vote:<proposal ID>:<notice round>". A repeat of the same event with the
// same key within 24 hours is sent once; a new event gets a new key.
type GovernanceNotice struct {
	UserIDs      []string
	Kind         models.GovernanceNoticeKind
	DedupeKey    string
	ResourceType string // optional
	ResourceID   string // optional, at most 36 characters
}

func invalidGovernanceNotice(msg string) error {
	return fmt.Errorf("%w: %s", ErrInvalidGovernanceNotice, msg)
}

func validateGovernanceNotice(kind models.GovernanceNoticeKind, dedupeKey, resourceID string) error {
	if !models.IsKnownGovernanceNoticeKind(kind) {
		return invalidGovernanceNotice("unknown kind")
	}
	if dedupeKey == "" {
		return invalidGovernanceNotice("dedupe key is required")
	}
	if len(dedupeKey) > maxDedupeKeyBytes {
		return invalidGovernanceNotice("dedupe key is too long")
	}
	if len(resourceID) > maxResourceIDBytes {
		return invalidGovernanceNotice("resource ID is too long")
	}
	return nil
}

func insertNoticeRow(ctx context.Context, tx *sql.Tx, userID *string, nt models.NotificationType,
	kind models.GovernanceNoticeKind, dedupeKey string, resourceType, resourceID *string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO email_notifications (id, user_id, notification_type, resource_type, resource_id, status, queued_at, dedupe_key, notice_kind)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.New().String(), userID, nt, resourceType, resourceID, models.NotificationStatusQueued,
		time.Now().UTC(), dedupeKey, string(kind))
	if err != nil {
		return fmt.Errorf("queueing governance notice: %w", err)
	}
	return nil
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// QueueGovernanceNoticeTx queues one governance_notice for each distinct ID in n.UserIDs,
// in ascending order, using tx. The caller rolls back tx on error.
//
// A row in email_notifications has a foreign key to users, so the caller must already
// hold the users locks of every recipient, as docs/LOCKING.md requires.
//
// A transaction that deletes a group must use this function for every member, not
// QueueGroupMembersNoticeTx: it locks every member's users row and calls this function
// for all of them before the deletion. The worker never reads the group for a governance_notice.
//
// A second row with the same dedupe key is queued without error; the worker drops it at send time.
func QueueGovernanceNoticeTx(ctx context.Context, tx *sql.Tx, n GovernanceNotice) error {
	if len(n.UserIDs) == 0 {
		return nil
	}
	if err := validateGovernanceNotice(n.Kind, n.DedupeKey, n.ResourceID); err != nil {
		return err
	}
	ids := append([]string(nil), n.UserIDs...)
	sort.Strings(ids)
	resourceType, resourceID := optionalString(n.ResourceType), optionalString(n.ResourceID)
	for i, id := range ids {
		if i > 0 && id == ids[i-1] {
			continue
		}
		id := id
		if err := insertNoticeRow(ctx, tx, &id, models.NotificationTypeGovernanceNotice, n.Kind, n.DedupeKey, resourceType, resourceID); err != nil {
			return err
		}
	}
	return nil
}

// QueueGroupMembersNoticeTx queues one group_members_notice fan-out event for the group,
// with no user_id. The worker expands it to one governance_notice per member.
//
// The fan-out reads the group's members when the worker runs, so a transaction that
// deletes the group must not use this function; see QueueGovernanceNoticeTx.
func QueueGroupMembersNoticeTx(ctx context.Context, tx *sql.Tx, groupID string, kind models.GovernanceNoticeKind, dedupeKey string) error {
	if err := validateGovernanceNotice(kind, dedupeKey, groupID); err != nil {
		return err
	}
	resourceType := "group"
	return insertNoticeRow(ctx, tx, nil, models.NotificationTypeGroupMembersNotice, kind, dedupeKey, &resourceType, &groupID)
}
