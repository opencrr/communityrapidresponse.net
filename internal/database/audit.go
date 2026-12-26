package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	gosentry "github.com/getsentry/sentry-go"
	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

// AuditRepository handles audit log database operations
type AuditRepository struct {
	db *DB
}

// NewAuditRepository creates a new audit repository
func NewAuditRepository(db *DB) *AuditRepository {
	return &AuditRepository{db: db}
}

const auditInsertQuery = `
		INSERT INTO audit_log (id, user_id, action, resource_type, resource_id, details, ip_address, user_agent, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

// buildAuditArgs builds the insert arguments shared by Log and LogTx.
func buildAuditArgs(ctx context.Context, userID *string, action string, resourceType, resourceID *string, details interface{}) []any {
	id := uuid.New().String()
	createdAt := time.Now().UTC()

	// Extract IP and user agent from context
	ip := middleware.GetIPFromContext(ctx)
	userAgent := middleware.GetUserAgentFromContext(ctx)

	var ipPtr, uaPtr *string
	if ip != "" {
		ipPtr = &ip
	}
	if userAgent != "" {
		// Truncate user agent if too long
		if len(userAgent) > 512 {
			slog.DebugContext(ctx, "audit user_agent truncated", "original_length", len(userAgent))
			userAgent = userAgent[:512]
		}
		uaPtr = &userAgent
	}

	// Marshal details to JSON
	var detailsJSON []byte
	if details != nil {
		var err error
		detailsJSON, err = json.Marshal(details)
		if err != nil {
			slog.Warn("failed to marshal audit log details", "error", err)
			detailsJSON = nil
		}
	}

	return []any{id, userID, action, resourceType, resourceID, detailsJSON, ipPtr, uaPtr, createdAt}
}

// Log creates an audit log entry, extracting IP and user agent from context
func (r *AuditRepository) Log(ctx context.Context, userID *string, action string, resourceType *string, resourceID *string, details interface{}) error {
	args := buildAuditArgs(ctx, userID, action, resourceType, resourceID, details)
	if _, err := r.db.ExecContext(ctx, auditInsertQuery, args...); err != nil {
		slog.Error("failed to create audit log entry", "error", err)
		return err
	}
	return nil
}

// LogTx writes the same row as Log inside tx. The insert error is returned so
// the caller can roll the transaction back.
func (r *AuditRepository) LogTx(ctx context.Context, tx *sql.Tx, userID *string, action string, resourceType *string, resourceID *string, details interface{}) error {
	args := buildAuditArgs(ctx, userID, action, resourceType, resourceID, details)
	_, err := tx.ExecContext(ctx, auditInsertQuery, args...)
	return err
}

// Query retrieves audit logs with filters and pagination
func (r *AuditRepository) Query(ctx context.Context, filter models.AuditLogFilter) (*models.AuditLogResponse, error) {
	// Build the WHERE clause dynamically
	var conditions []string
	var args []interface{}

	if filter.UserID != nil && *filter.UserID != "" {
		conditions = append(conditions, "user_id = ?")
		args = append(args, *filter.UserID)
	}

	if len(filter.Actions) > 0 {
		placeholders := make([]string, len(filter.Actions))
		for i, action := range filter.Actions {
			placeholders[i] = "?"
			args = append(args, action)
		}
		conditions = append(conditions, fmt.Sprintf("action IN (%s)", strings.Join(placeholders, ",")))
	}

	if filter.ResourceType != nil && *filter.ResourceType != "" {
		conditions = append(conditions, "resource_type = ?")
		args = append(args, *filter.ResourceType)
	}

	if filter.ResourceID != nil && *filter.ResourceID != "" {
		conditions = append(conditions, "resource_id = ?")
		args = append(args, *filter.ResourceID)
	}

	if filter.DateFrom != nil {
		conditions = append(conditions, "created_at >= ?")
		args = append(args, *filter.DateFrom)
	}

	if filter.DateTo != nil {
		conditions = append(conditions, "created_at <= ?")
		args = append(args, *filter.DateTo)
	}

	if filter.IPAddress != nil && *filter.IPAddress != "" {
		conditions = append(conditions, "ip_address = ?")
		args = append(args, *filter.IPAddress)
	}

	whereClause := ""
	if len(conditions) > 0 {
		whereClause = "WHERE " + strings.Join(conditions, " AND ")
	}

	// Count total matching records
	countQuery := fmt.Sprintf("SELECT COUNT(*) FROM audit_log %s", whereClause)
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, fmt.Errorf("failed to count audit logs: %w", err)
	}

	// Apply pagination defaults
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.Limit < 1 {
		filter.Limit = 50
	}
	if filter.Limit > 100 {
		filter.Limit = 100
	}

	offset := (filter.Page - 1) * filter.Limit

	// Fetch the logs
	selectQuery := fmt.Sprintf(`
		SELECT id, user_id, action, resource_type, resource_id, details, ip_address, user_agent, created_at
		FROM audit_log
		%s
		ORDER BY created_at DESC
		LIMIT ? OFFSET ?
	`, whereClause)

	queryArgs := append(args, filter.Limit, offset)
	rows, err := r.db.QueryContext(ctx, selectQuery, queryArgs...)
	if err != nil {
		return nil, fmt.Errorf("failed to query audit logs: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var logs []models.AuditLog
	for rows.Next() {
		var log models.AuditLog
		var detailsJSON sql.NullString
		if err := rows.Scan(
			&log.ID,
			&log.UserID,
			&log.Action,
			&log.ResourceType,
			&log.ResourceID,
			&detailsJSON,
			&log.IPAddress,
			&log.UserAgent,
			&log.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan audit log: %w", err)
		}

		if detailsJSON.Valid && detailsJSON.String != "" {
			log.Details = json.RawMessage(detailsJSON.String)
		}

		logs = append(logs, log)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate audit logs: %w", err)
	}

	// Initialize empty slice if nil
	if logs == nil {
		logs = []models.AuditLog{}
	}

	return &models.AuditLogResponse{
		Logs:    logs,
		Total:   total,
		Page:    filter.Page,
		Limit:   filter.Limit,
		HasMore: (filter.Page * filter.Limit) < total,
	}, nil
}

// DeleteOlderThan removes audit log entries older than the specified duration
// Returns the number of deleted rows
func (r *AuditRepository) DeleteOlderThan(ctx context.Context, retention time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-retention)

	// Delete in batches to avoid locking issues
	const batchSize = 1000
	var totalDeleted int64

	for {
		query := `DELETE FROM audit_log WHERE created_at < ? LIMIT ?`
		result, err := r.db.ExecContext(ctx, query, cutoff, batchSize)
		if err != nil {
			return totalDeleted, fmt.Errorf("failed to delete old audit logs: %w", err)
		}

		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return totalDeleted, fmt.Errorf("failed to get rows affected: %w", err)
		}

		totalDeleted += rowsAffected

		// If we deleted fewer than batchSize, we're done
		if rowsAffected < batchSize {
			break
		}
	}

	return totalDeleted, nil
}

// StartCleanupWorker starts a background goroutine that periodically cleans up old audit logs
func (r *AuditRepository) StartCleanupWorker(ctx context.Context, interval, retention time.Duration) {
	monitorSlug := "crr-audit-cleanup"
	intervalHours := int(interval.Hours())
	if intervalHours < 1 {
		intervalHours = 1
	}
	monitorConfig := appSentry.IntervalSchedule(intervalHours, gosentry.MonitorScheduleUnitHour)

	runCleanup := func() {
		checkInID := appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusInProgress, nil, monitorConfig)
		deleted, err := r.DeleteOlderThan(ctx, retention)
		if err != nil {
			slog.Error("audit log cleanup failed", "error", err)
			_ = appSentry.CaptureError(err, "component", "audit_worker", "operation", "cleanup")
			appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusError, checkInID, monitorConfig)
		} else {
			if deleted > 0 {
				slog.Info("audit log cleanup deleted old entries", "count", deleted)
			}
			appSentry.CheckIn(monitorSlug, gosentry.CheckInStatusOK, checkInID, monitorConfig)
		}
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		// Run once immediately at startup
		runCleanup()

		for {
			select {
			case <-ctx.Done():
				slog.Info("audit log cleanup worker stopped")
				return
			case <-ticker.C:
				runCleanup()
			}
		}
	}()

	slog.Info("audit log cleanup worker started", "interval", interval, "retention", retention)
}

// auditIdentifyingDetailKeys are details keys that may hold personal data.
// Current handlers no longer write them; they are stripped on account deletion
// so that rows written by earlier versions are scrubbed too.
var auditIdentifyingDetailKeys = []string{
	"$.email", "$.username", "$.target_email", "$.target_username",
	"$.name", "$.new_name", "$.reason", "$.group_name", "$.signal_group_name",
	"$.resource_title", "$.meshtastic_channel_name", "$.tags",
	"$.query", "$.updates",
}

type auditExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func scrubAuditEntriesForUser(ctx context.Context, ex auditExecer, userID string) error {
	removals := strings.TrimSuffix(strings.Repeat("?, ", len(auditIdentifyingDetailKeys)), ", ")
	query := `
		UPDATE audit_log
		SET ip_address = NULL,
		    user_agent = NULL,
		    details = CASE WHEN details IS NULL THEN NULL ELSE JSON_REMOVE(details, ` + removals + `) END
		WHERE user_id = ?
	`
	args := make([]any, 0, len(auditIdentifyingDetailKeys)+1)
	for _, k := range auditIdentifyingDetailKeys {
		args = append(args, k)
	}
	args = append(args, userID)
	if _, err := ex.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("scrubbing audit entries: %w", err)
	}
	return nil
}

// ScrubUserEntries nulls ip_address and user_agent and strips identifying
// details keys from every audit entry belonging to the user.
func (r *AuditRepository) ScrubUserEntries(ctx context.Context, userID string) error {
	return scrubAuditEntriesForUser(ctx, r.db, userID)
}
