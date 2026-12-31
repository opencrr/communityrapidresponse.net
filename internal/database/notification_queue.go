package database

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	gosentry "github.com/getsentry/sentry-go"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

// DatabaseQueue implements the NotificationQueue interface using the email_notifications table
type DatabaseQueue struct {
	db *DB
}

// NewDatabaseQueue creates a new DatabaseQueue
func NewDatabaseQueue(db *DB) *DatabaseQueue {
	return &DatabaseQueue{db: db}
}

// Enqueue adds a notification to the queue
func (q *DatabaseQueue) Enqueue(ctx context.Context, n *models.EmailNotification) error {
	query := `
		INSERT INTO email_notifications (id, user_id, notification_type, resource_type, resource_id, status, queued_at, dedupe_key, notice_kind)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`
	// Convert empty UserID to NULL for fan-out events
	var userID interface{}
	if n.UserID == "" {
		userID = nil
	} else {
		userID = n.UserID
	}

	_, err := q.db.ExecContext(ctx, query,
		n.ID,
		userID,
		n.NotificationType,
		n.ResourceType,
		n.ResourceID,
		models.NotificationStatusQueued,
		n.QueuedAt,
		n.DedupeKey,
		n.NoticeKind,
	)
	return err
}

// Dequeue retrieves pending notifications for processing
func (q *DatabaseQueue) Dequeue(ctx context.Context, limit int) ([]*models.EmailNotification, error) {
	query := `
		SELECT id, user_id, notification_type, resource_type, resource_id, status, queued_at, sent_at, error_message, content_hash,
		       dedupe_key, notice_kind, attempts, last_attempt_at
		FROM email_notifications
		WHERE status = ?
		ORDER BY queued_at ASC
		LIMIT ?
	`
	rows, err := q.db.QueryContext(ctx, query, models.NotificationStatusQueued, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var notifications []*models.EmailNotification
	for rows.Next() {
		n := &models.EmailNotification{}
		var userID sql.NullString
		var contentHash sql.NullString
		err := rows.Scan(
			&n.ID,
			&userID,
			&n.NotificationType,
			&n.ResourceType,
			&n.ResourceID,
			&n.Status,
			&n.QueuedAt,
			&n.SentAt,
			&n.ErrorMessage,
			&contentHash,
			&n.DedupeKey,
			&n.NoticeKind,
			&n.Attempts,
			&n.LastAttemptAt,
		)
		if err != nil {
			return nil, err
		}
		if userID.Valid {
			n.UserID = userID.String
		}
		if contentHash.Valid {
			n.ContentHash = &contentHash.String
		}
		notifications = append(notifications, n)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return notifications, nil
}

// Ack marks a notification as successfully processed
func (q *DatabaseQueue) Ack(ctx context.Context, id string, contentHash string) error {
	var query string
	var args []interface{}

	if contentHash != "" {
		query = `
			UPDATE email_notifications
			SET status = ?, sent_at = ?, content_hash = ?
			WHERE id = ?
		`
		args = []interface{}{models.NotificationStatusSent, time.Now().UTC(), contentHash, id}
	} else {
		query = `
			UPDATE email_notifications
			SET status = ?, sent_at = ?
			WHERE id = ?
		`
		args = []interface{}{models.NotificationStatusSent, time.Now().UTC(), id}
	}

	_, err := q.db.ExecContext(ctx, query, args...)
	return err
}

// Nack marks a notification as failed (will be retried)
func (q *DatabaseQueue) Nack(ctx context.Context, id string, errorMsg string) error {
	query := `
		UPDATE email_notifications
		SET status = ?, error_message = ?, attempts = attempts + 1, last_attempt_at = ?
		WHERE id = ?
	`
	_, err := q.db.ExecContext(ctx, query, models.NotificationStatusFailed, errorMsg, time.Now().UTC(), id)
	return err
}

// WasSentRecently checks if a similar notification was sent recently (rate limiting)
func (q *DatabaseQueue) WasSentRecently(ctx context.Context, userID, notificationType, resourceID string, within time.Duration) (bool, error) {
	cutoff := time.Now().UTC().Add(-within)

	var query string
	var args []interface{}

	if resourceID != "" {
		query = `
			SELECT COUNT(*) FROM email_notifications
			WHERE user_id = ? AND notification_type = ? AND resource_id = ? AND status = ? AND sent_at > ?
		`
		args = []interface{}{userID, notificationType, resourceID, models.NotificationStatusSent, cutoff}
	} else {
		query = `
			SELECT COUNT(*) FROM email_notifications
			WHERE user_id = ? AND notification_type = ? AND resource_id IS NULL AND status = ? AND sent_at > ?
		`
		args = []interface{}{userID, notificationType, models.NotificationStatusSent, cutoff}
	}

	var count int
	err := q.db.QueryRowContext(ctx, query, args...).Scan(&count)
	if err != nil {
		return false, err
	}

	return count > 0, nil
}

// WasDedupeKeySentRecently reports whether a row for the user with this dedupe key
// has status 'sent' and a sent_at within the window.
func (q *DatabaseQueue) WasDedupeKeySentRecently(ctx context.Context, userID, dedupeKey string, within time.Duration) (bool, error) {
	cutoff := time.Now().UTC().Add(-within)

	var count int
	err := q.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM email_notifications
		WHERE user_id = ? AND dedupe_key = ? AND status = ? AND sent_at > ?
	`, userID, dedupeKey, models.NotificationStatusSent, cutoff).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

const (
	// GovernanceNoticeMaxAttempts is how many times a governance notice may fail before it stays failed.
	GovernanceNoticeMaxAttempts = 5
	// GovernanceNoticeRetryDelay is how long a failed governance notice waits before it is requeued.
	GovernanceNoticeRetryDelay = 15 * time.Minute
)

// RequeueFailedGovernanceNotices requeues failed rows that have a dedupe key, fewer than
// maxAttempts attempts, and a last attempt older than minAge. Other failed rows are left alone.
func (q *DatabaseQueue) RequeueFailedGovernanceNotices(ctx context.Context, maxAttempts int, minAge time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-minAge)
	result, err := q.db.ExecContext(ctx, `
		UPDATE email_notifications
		SET status = ?, error_message = NULL
		WHERE status = ? AND dedupe_key IS NOT NULL AND attempts < ? AND last_attempt_at < ?
	`, models.NotificationStatusQueued, models.NotificationStatusFailed, maxAttempts, cutoff)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// WasContentSentRecently checks if identical email content was sent to user recently (deduplication)
func (q *DatabaseQueue) WasContentSentRecently(ctx context.Context, contentHash string, within time.Duration) (bool, error) {
	cutoff := time.Now().UTC().Add(-within)

	query := `
		SELECT COUNT(*) FROM email_notifications
		WHERE content_hash = ? AND status = ? AND sent_at > ?
	`

	var count int
	err := q.db.QueryRowContext(ctx, query, contentHash, models.NotificationStatusSent, cutoff).Scan(&count)
	if err != nil {
		return false, err
	}

	return count > 0, nil
}

// QueueDepth returns the number of queued (pending) notifications
func (q *DatabaseQueue) QueueDepth(ctx context.Context) (int64, error) {
	var count int64
	err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM email_notifications WHERE status = ?`,
		models.NotificationStatusQueued).Scan(&count)
	return count, err
}

// RetryFailed re-queues failed notifications for retry
func (q *DatabaseQueue) RetryFailed(ctx context.Context, failedAfter time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-failedAfter)

	query := `
		UPDATE email_notifications
		SET status = ?, error_message = NULL
		WHERE status = ? AND queued_at < ?
	`

	result, err := q.db.ExecContext(ctx, query, models.NotificationStatusQueued, models.NotificationStatusFailed, cutoff)
	if err != nil {
		return 0, err
	}

	return result.RowsAffected()
}

// DeleteOlderThan deletes terminal notifications older than the retention period
func (q *DatabaseQueue) DeleteOlderThan(ctx context.Context, retention time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-retention)

	const batchSize = 1000
	var totalDeleted int64

	for {
		query := `DELETE FROM email_notifications WHERE status IN (?, ?) AND queued_at < ? LIMIT ?`
		result, err := q.db.ExecContext(ctx, query, models.NotificationStatusSent, models.NotificationStatusFailed, cutoff, batchSize)
		if err != nil {
			return totalDeleted, fmt.Errorf("failed to delete old notifications: %w", err)
		}

		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return totalDeleted, fmt.Errorf("failed to get rows affected: %w", err)
		}

		totalDeleted += rowsAffected

		if rowsAffected < batchSize {
			break
		}
	}

	return totalDeleted, nil
}

// StartCleanupWorker starts a background goroutine that periodically cleans up old notifications
func (q *DatabaseQueue) StartCleanupWorker(ctx context.Context, interval, retention time.Duration) {
	monitorSlug := "crr-notification-cleanup"
	intervalHours := int(interval.Hours())
	if intervalHours < 1 {
		intervalHours = 1
	}
	monitorConfig := appSentry.IntervalSchedule(intervalHours, gosentry.MonitorScheduleUnitHour)

	runCleanup := func() {
		checkInID := appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusInProgress, nil, monitorConfig)
		deleted, err := q.DeleteOlderThan(ctx, retention)
		if err != nil {
			slog.Error("notification cleanup failed", "error", err)
			_ = appSentry.CaptureError(err, "component", "notification_worker", "operation", "cleanup")
			appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusError, checkInID, monitorConfig)
		} else {
			if deleted > 0 {
				slog.Info("notification cleanup deleted old entries", "count", deleted)
			}
			appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusOK, checkInID, monitorConfig)
		}
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		runCleanup()

		for {
			select {
			case <-ctx.Done():
				slog.Info("notification cleanup worker stopped")
				return
			case <-ticker.C:
				runCleanup()
			}
		}
	}()

	slog.Info("notification cleanup worker started", "interval", interval, "retention", retention)
}
