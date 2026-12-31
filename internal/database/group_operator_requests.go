package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

const maxOperatorRequestReasonRunes = 1000

// ErrInvalidOperatorRequest is returned when an operator request fails validation.
var ErrInvalidOperatorRequest = errors.New("invalid operator request")

// GroupOperatorRequestRepository reads and writes group_operator_requests.
type GroupOperatorRequestRepository struct {
	db *DB
}

// NewGroupOperatorRequestRepository creates a GroupOperatorRequestRepository.
func NewGroupOperatorRequestRepository(db *DB) *GroupOperatorRequestRepository {
	return &GroupOperatorRequestRepository{db: db}
}

// PurgeClosedOlderThan deletes closed requests whose closed_at is older than now minus age,
// in batches of 1,000. Open requests are never purged.
func (r *GroupOperatorRequestRepository) PurgeClosedOlderThan(ctx context.Context, age time.Duration) (int64, error) {
	return purgeInBatches(ctx, r.db, `DELETE FROM group_operator_requests WHERE status = 'closed' AND closed_at < ? LIMIT ?`, time.Now().UTC().Add(-age))
}

func invalidOperatorRequest(msg string) error {
	return fmt.Errorf("%w: %s", ErrInvalidOperatorRequest, msg)
}

// blankID reports whether an optional ID is set but empty after trimming. A
// blank ID would reach MariaDB, which strips trailing spaces from CHAR columns.
func blankID(id *string) bool {
	return id != nil && strings.TrimSpace(*id) == ""
}

func validateOperatorRequest(req *models.GroupOperatorRequest) error {
	if strings.TrimSpace(req.GroupID) == "" {
		return invalidOperatorRequest("group is required")
	}
	switch req.Kind {
	case models.OperatorRequestKindReview, models.OperatorRequestKindMemberReview,
		models.OperatorRequestKindSoleAdminRemoval, models.OperatorRequestKindInactiveAdmin,
		models.OperatorRequestKindRelist, models.OperatorRequestKindRestoreShare,
		models.OperatorRequestKindSoloAddition, models.OperatorRequestKindNoAdmins,
		models.OperatorRequestKindBlockedCreator:
	default:
		return invalidOperatorRequest("unknown kind")
	}
	if blankID(req.RequestedBy) || blankID(req.SoloAdditionID) || blankID(req.TargetUserID) {
		return invalidOperatorRequest("IDs must not be blank")
	}
	hasReason := req.Reason != nil && strings.TrimSpace(*req.Reason) != ""
	if hasReason && utf8.RuneCountInString(*req.Reason) > maxOperatorRequestReasonRunes {
		return invalidOperatorRequest("reason is too long")
	}
	if !hasReason && (req.Kind == models.OperatorRequestKindReview || req.Kind == models.OperatorRequestKindMemberReview) {
		return invalidOperatorRequest("reason is required")
	}
	automatic := req.Kind == models.OperatorRequestKindSoloAddition ||
		req.Kind == models.OperatorRequestKindNoAdmins || req.Kind == models.OperatorRequestKindBlockedCreator
	if automatic != (req.RequestedBy == nil) {
		return invalidOperatorRequest("requested_by must be null exactly for automatic kinds")
	}
	if (req.Kind == models.OperatorRequestKindSoloAddition) != (req.SoloAdditionID != nil) {
		return invalidOperatorRequest("solo_addition_id must be set exactly for solo_addition")
	}
	if req.Kind == models.OperatorRequestKindReview && !req.RequesterIsAdmin {
		return invalidOperatorRequest("review requires an admin requester")
	}
	if req.Kind == models.OperatorRequestKindMemberReview && req.RequesterIsAdmin {
		return invalidOperatorRequest("member_review requires a non-admin requester")
	}
	if req.Kind == models.OperatorRequestKindInactiveAdmin && req.TargetUserID == nil {
		return invalidOperatorRequest("inactive_admin requires a target user")
	}
	return nil
}

// CreateTx inserts an open operator request inside tx and returns its ID.
// For the automatic kinds no_admins and blocked_creator, an already-open request
// of the same kind for the group is returned instead, with created = false.
//
// The caller holds the group lock and the users locks for requested_by and
// target_user_id, as docs/LOCKING.md requires. CreateTx takes no locks of its
// own beyond its insert.
func (r *GroupOperatorRequestRepository) CreateTx(ctx context.Context, tx *sql.Tx, req *models.GroupOperatorRequest) (string, bool, error) {
	if err := validateOperatorRequest(req); err != nil {
		return "", false, err
	}
	id := uuid.New().String()
	createdAt := time.Now().UTC().Truncate(time.Microsecond)
	var reason *string
	if req.Reason != nil && strings.TrimSpace(*req.Reason) != "" {
		reason = req.Reason
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO group_operator_requests (id, group_id, requested_by, requester_is_admin, kind, solo_addition_id,
		                                     target_user_id, reason, status, extends_freeze, notice_sent_at,
		                                     operator_note, created_at, closed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, ?, NULL, ?, NULL)`,
		id, req.GroupID, req.RequestedBy, req.RequesterIsAdmin, req.Kind, req.SoloAdditionID,
		req.TargetUserID, reason, req.ExtendsFreeze, req.NoticeSentAt, createdAt)
	if err != nil {
		var me *mysql.MySQLError
		autoKind := req.Kind == models.OperatorRequestKindNoAdmins || req.Kind == models.OperatorRequestKindBlockedCreator
		if autoKind && errors.As(err, &me) && me.Number == 1062 {
			var existing string
			qerr := tx.QueryRowContext(ctx,
				`SELECT id FROM group_operator_requests WHERE group_id = ? AND kind = ? AND status = 'open' FOR UPDATE`,
				req.GroupID, req.Kind).Scan(&existing)
			if qerr == nil {
				return existing, false, nil
			}
			if !errors.Is(qerr, sql.ErrNoRows) {
				return "", false, fmt.Errorf("finding existing operator request: %w", qerr)
			}
		}
		return "", false, err
	}

	resourceType := "group"
	groupID := req.GroupID
	details := map[string]string{"request_id": id, "kind": req.Kind}
	if err := NewAuditRepository(r.db).LogTx(ctx, tx, req.RequestedBy, models.AuditActionGroupOperatorRequestCreated,
		&resourceType, &groupID, details); err != nil {
		return "", false, fmt.Errorf("auditing operator request: %w", err)
	}
	return id, true, nil
}
