package database

import (
	"context"
	"testing"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func TestDatabaseQueue_EnqueueDequeue(t *testing.T) {
	// This test requires a database connection
	// Skip if no database is available
	t.Skip("Integration test - requires database connection")

	// The actual implementation would look like:
	// db, err := setupTestDB()
	// if err != nil {
	//     t.Fatalf("Failed to setup test DB: %v", err)
	// }
	// defer db.Close()
	//
	// queue := NewDatabaseQueue(db)
	// ...
}

func TestDatabaseQueue_RateLimiting(t *testing.T) {
	// This test requires a database connection
	t.Skip("Integration test - requires database connection")
}

func TestDatabaseQueue_ContentDeduplication(t *testing.T) {
	// This test requires a database connection
	t.Skip("Integration test - requires database connection")
}

// TestEmailNotificationModel tests the EmailNotification struct
func TestEmailNotificationModel(t *testing.T) {
	now := time.Now().UTC()
	resourceType := "signal_group"
	resourceID := "test-resource-id"

	notification := &models.EmailNotification{
		ID:               "test-id",
		UserID:           "user-123",
		NotificationType: models.NotificationTypeInviteLinkUpdated,
		ResourceType:     &resourceType,
		ResourceID:       &resourceID,
		Status:           models.NotificationStatusQueued,
		QueuedAt:         now,
	}

	if notification.ID != "test-id" {
		t.Errorf("Expected ID 'test-id', got '%s'", notification.ID)
	}

	if notification.UserID != "user-123" {
		t.Errorf("Expected UserID 'user-123', got '%s'", notification.UserID)
	}

	if notification.NotificationType != models.NotificationTypeInviteLinkUpdated {
		t.Errorf("Expected NotificationType 'invite_link_updated', got '%s'", notification.NotificationType)
	}

	if notification.Status != models.NotificationStatusQueued {
		t.Errorf("Expected Status 'queued', got '%s'", notification.Status)
	}

	if *notification.ResourceType != "signal_group" {
		t.Errorf("Expected ResourceType 'signal_group', got '%s'", *notification.ResourceType)
	}

	if *notification.ResourceID != "test-resource-id" {
		t.Errorf("Expected ResourceID 'test-resource-id', got '%s'", *notification.ResourceID)
	}
}

// MockQueue is a mock implementation of NotificationQueue for testing
type MockQueue struct {
	notifications []*models.EmailNotification
	sentRecently  map[string]bool
	contentSent   map[string]bool
	// rowKeys remembers each dequeued row's user and dedupe key by ID, so Ack can record a sent key.
	rowKeys    map[string][2]string
	keysSent   map[string]bool
	enqueueErr error
	nacked     map[string]string
}

func NewMockQueue() *MockQueue {
	return &MockQueue{
		notifications: make([]*models.EmailNotification, 0),
		sentRecently:  make(map[string]bool),
		contentSent:   make(map[string]bool),
		rowKeys:       make(map[string][2]string),
		keysSent:      make(map[string]bool),
		nacked:        make(map[string]string),
	}
}

func (q *MockQueue) Enqueue(ctx context.Context, n *models.EmailNotification) error {
	if q.enqueueErr != nil {
		return q.enqueueErr
	}
	q.notifications = append(q.notifications, n)
	return nil
}

func (q *MockQueue) Dequeue(ctx context.Context, limit int) ([]*models.EmailNotification, error) {
	if len(q.notifications) == 0 {
		return nil, nil
	}

	count := limit
	if count > len(q.notifications) {
		count = len(q.notifications)
	}

	result := q.notifications[:count]
	q.notifications = q.notifications[count:]
	for _, n := range result {
		if n.DedupeKey != nil {
			q.rowKeys[n.ID] = [2]string{n.UserID, *n.DedupeKey}
		}
	}
	return result, nil
}

func (q *MockQueue) Ack(ctx context.Context, id string, contentHash string) error {
	if k, ok := q.rowKeys[id]; ok {
		q.keysSent[k[0]+":"+k[1]] = true
	}
	if contentHash != "" {
		q.contentSent[contentHash] = true
	}
	return nil
}

func (q *MockQueue) Nack(ctx context.Context, id string, errorMsg string) error {
	q.nacked[id] = errorMsg
	return nil
}

func (q *MockQueue) WasDedupeKeySentRecently(ctx context.Context, userID, dedupeKey string, within time.Duration) (bool, error) {
	return q.keysSent[userID+":"+dedupeKey], nil
}

func (q *MockQueue) WasSentRecently(ctx context.Context, userID, notificationType, resourceID string, within time.Duration) (bool, error) {
	key := userID + ":" + notificationType + ":" + resourceID
	return q.sentRecently[key], nil
}

func (q *MockQueue) WasContentSentRecently(ctx context.Context, contentHash string, within time.Duration) (bool, error) {
	return q.contentSent[contentHash], nil
}

func (q *MockQueue) QueueDepth(ctx context.Context) (int64, error) {
	return int64(len(q.notifications)), nil
}

func TestMockQueue_EnqueueDequeue(t *testing.T) {
	ctx := context.Background()
	queue := NewMockQueue()

	// Test enqueue
	notification := &models.EmailNotification{
		ID:               "test-1",
		UserID:           "user-1",
		NotificationType: models.NotificationTypeVerificationComplete,
		Status:           models.NotificationStatusQueued,
		QueuedAt:         time.Now().UTC(),
	}

	err := queue.Enqueue(ctx, notification)
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	// Test dequeue
	notifications, err := queue.Dequeue(ctx, 10)
	if err != nil {
		t.Fatalf("Dequeue failed: %v", err)
	}

	if len(notifications) != 1 {
		t.Fatalf("Expected 1 notification, got %d", len(notifications))
	}

	if notifications[0].ID != "test-1" {
		t.Errorf("Expected ID 'test-1', got '%s'", notifications[0].ID)
	}

	// Queue should be empty now
	notifications, err = queue.Dequeue(ctx, 10)
	if err != nil {
		t.Fatalf("Dequeue failed: %v", err)
	}

	if len(notifications) != 0 {
		t.Errorf("Expected 0 notifications after dequeue, got %d", len(notifications))
	}
}

func TestMockQueue_RateLimiting(t *testing.T) {
	ctx := context.Background()
	queue := NewMockQueue()

	// Mark a notification as sent recently
	queue.sentRecently["user-1:invite_link_updated:region-1"] = true

	// Check if it's detected
	wasSent, err := queue.WasSentRecently(ctx, "user-1", "invite_link_updated", "region-1", 24*time.Hour)
	if err != nil {
		t.Fatalf("WasSentRecently failed: %v", err)
	}

	if !wasSent {
		t.Error("Expected WasSentRecently to return true")
	}

	// Check a different notification
	wasSent, err = queue.WasSentRecently(ctx, "user-2", "invite_link_updated", "region-1", 24*time.Hour)
	if err != nil {
		t.Fatalf("WasSentRecently failed: %v", err)
	}

	if wasSent {
		t.Error("Expected WasSentRecently to return false for different user")
	}
}

func TestMockQueue_ContentDeduplication(t *testing.T) {
	ctx := context.Background()
	queue := NewMockQueue()

	contentHash := "abc123hash"

	// Ack with content hash
	err := queue.Ack(ctx, "notification-1", contentHash)
	if err != nil {
		t.Fatalf("Ack failed: %v", err)
	}

	// Check if content is detected as sent
	wasSent, err := queue.WasContentSentRecently(ctx, contentHash, 24*time.Hour)
	if err != nil {
		t.Fatalf("WasContentSentRecently failed: %v", err)
	}

	if !wasSent {
		t.Error("Expected WasContentSentRecently to return true")
	}

	// Check a different hash
	wasSent, err = queue.WasContentSentRecently(ctx, "differenthash", 24*time.Hour)
	if err != nil {
		t.Fatalf("WasContentSentRecently failed: %v", err)
	}

	if wasSent {
		t.Error("Expected WasContentSentRecently to return false for different hash")
	}
}

func TestDatabaseQueue_DeleteOlderThan(t *testing.T) {
	db := testDB(t)
	queue := NewDatabaseQueue(db)
	ctx := context.Background()

	now := time.Now().UTC()
	oldTime := now.Add(-100 * 24 * time.Hour)   // 100 days ago
	recentTime := now.Add(-10 * 24 * time.Hour) // 10 days ago

	// Create a test user so FK constraints are satisfied
	userRepo := NewUserRepository(db)
	user := &models.User{
		Username:     "cleanup_test_user",
		Email:        "cleanup_test@example.test",
		PasswordHash: "hash",
	}
	if err := userRepo.Create(ctx, user); err != nil {
		t.Fatalf("failed to create test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	})

	// Insert test notifications directly with specific timestamps
	// Old sent notification - should be deleted
	if _, err := db.ExecContext(ctx, `
		INSERT INTO email_notifications (id, user_id, notification_type, status, queued_at, sent_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		"old-sent-1", user.ID, "test", models.NotificationStatusSent, oldTime, oldTime,
	); err != nil {
		t.Fatalf("failed to insert old sent notification: %v", err)
	}

	// Recent sent notification - should NOT be deleted
	if _, err := db.ExecContext(ctx, `
		INSERT INTO email_notifications (id, user_id, notification_type, status, queued_at, sent_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		"recent-sent-1", user.ID, "test", models.NotificationStatusSent, recentTime, recentTime,
	); err != nil {
		t.Fatalf("failed to insert recent sent notification: %v", err)
	}

	// Old queued notification - should NOT be deleted (still being processed)
	if _, err := db.ExecContext(ctx, `
		INSERT INTO email_notifications (id, user_id, notification_type, status, queued_at)
		VALUES (?, ?, ?, ?, ?)`,
		"old-queued-1", user.ID, "test", models.NotificationStatusQueued, oldTime,
	); err != nil {
		t.Fatalf("failed to insert old queued notification: %v", err)
	}

	// Old failed notification - should be deleted
	if _, err := db.ExecContext(ctx, `
		INSERT INTO email_notifications (id, user_id, notification_type, status, queued_at, error_message)
		VALUES (?, ?, ?, ?, ?, ?)`,
		"old-failed-1", user.ID, "test", models.NotificationStatusFailed, oldTime, "test error",
	); err != nil {
		t.Fatalf("failed to insert old failed notification: %v", err)
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM email_notifications WHERE user_id = ?", user.ID)
	})

	// Run cleanup with 90-day retention
	deleted, err := queue.DeleteOlderThan(ctx, 90*24*time.Hour)
	if err != nil {
		t.Fatalf("DeleteOlderThan failed: %v", err)
	}

	// Should delete old-sent-1 and old-failed-1 (2 rows)
	if deleted != 2 {
		t.Errorf("expected 2 notifications deleted (old sent and old failed), got %d", deleted)
	}

	// Verify that recent sent and old queued are still there
	var count int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM email_notifications WHERE user_id = ? AND id IN (?, ?)",
		user.ID, "recent-sent-1", "old-queued-1",
	).Scan(&count); err != nil {
		t.Fatalf("failed to count remaining rows: %v", err)
	}
	if count != 2 {
		t.Errorf("expected 2 remaining notifications (recent sent and old queued), got %d", count)
	}

	// Verify that old rows are gone
	var oldCount int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM email_notifications WHERE user_id = ? AND id IN (?, ?)",
		user.ID, "old-sent-1", "old-failed-1",
	).Scan(&oldCount); err != nil {
		t.Fatalf("failed to count deleted rows: %v", err)
	}
	if oldCount != 0 {
		t.Errorf("expected 0 old rows remaining, got %d", oldCount)
	}
}
