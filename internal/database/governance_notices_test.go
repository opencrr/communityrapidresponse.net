package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func govTestUser(t *testing.T, db *DB) string {
	t.Helper()
	id := createGroupTestUser(t, db, "gov_"+uuid.New().String()[:8])
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", id) })
	return id
}

func govKey(t *testing.T, db *DB) string {
	t.Helper()
	key := "test:" + uuid.New().String()
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM email_notifications WHERE dedupe_key = ?", key)
	})
	return key
}

func countByKey(t *testing.T, db *DB, key string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func inTx(t *testing.T, db *DB, commit bool, fn func(tx *sql.Tx) error) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if !commit {
		return tx.Rollback()
	}
	return tx.Commit()
}

func TestQueueGovernanceNoticeTx(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	u1, u2, u3 := govTestUser(t, db), govTestUser(t, db), govTestUser(t, db)
	key := govKey(t, db)
	n := GovernanceNotice{UserIDs: []string{u2, u1, u3, u1}, Kind: models.GovernanceNoticeVoteNeeded, DedupeKey: key, ResourceType: "group", ResourceID: "res-1"}

	if err := inTx(t, db, false, func(tx *sql.Tx) error { return QueueGovernanceNoticeTx(ctx, tx, n) }); err != nil {
		t.Fatal(err)
	}
	if got := countByKey(t, db, key); got != 0 {
		t.Fatalf("rows after rollback = %d", got)
	}

	if err := inTx(t, db, true, func(tx *sql.Tx) error { return QueueGovernanceNoticeTx(ctx, tx, n) }); err != nil {
		t.Fatal(err)
	}
	if got := countByKey(t, db, key); got != 3 {
		t.Fatalf("rows = %d, want 3", got)
	}
	var kind, rtype, rid, ntype, status string
	err := db.QueryRowContext(ctx, `SELECT notice_kind, resource_type, resource_id, notification_type, status
		FROM email_notifications WHERE dedupe_key = ? AND user_id = ?`, key, u1).Scan(&kind, &rtype, &rid, &ntype, &status)
	if err != nil {
		t.Fatal(err)
	}
	if kind != "vote_needed" || rtype != "group" || rid != "res-1" || ntype != "governance_notice" || status != "queued" {
		t.Errorf("row = %s %s %s %s %s", kind, rtype, rid, ntype, status)
	}

	// The same key again is queued without error.
	if err := inTx(t, db, true, func(tx *sql.Tx) error { return QueueGovernanceNoticeTx(ctx, tx, n) }); err != nil {
		t.Fatal(err)
	}
	if got := countByKey(t, db, key); got != 6 {
		t.Errorf("rows after second call = %d, want 6", got)
	}
}

func TestQueueGovernanceNoticeTx_Invalid(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	u := govTestUser(t, db)
	key := govKey(t, db)
	cases := map[string]GovernanceNotice{
		"unknown kind":   {UserIDs: []string{u}, Kind: "nope", DedupeKey: key},
		"empty key":      {UserIDs: []string{u}, Kind: models.GovernanceNoticeVoteNeeded, DedupeKey: ""},
		"192-byte key":   {UserIDs: []string{u}, Kind: models.GovernanceNoticeVoteNeeded, DedupeKey: strings.Repeat("k", 192)},
		"37-byte res ID": {UserIDs: []string{u}, Kind: models.GovernanceNoticeVoteNeeded, DedupeKey: key, ResourceID: strings.Repeat("r", 37)},
	}
	for name, n := range cases {
		err := inTx(t, db, true, func(tx *sql.Tx) error { return QueueGovernanceNoticeTx(ctx, tx, n) })
		if !errors.Is(err, ErrInvalidGovernanceNotice) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if got := countByKey(t, db, key); got != 0 {
		t.Errorf("rows = %d, want 0", got)
	}
	var total int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM email_notifications WHERE user_id = ? AND dedupe_key = ?", u, strings.Repeat("k", 192)).Scan(&total)
	if total != 0 {
		t.Errorf("long-key rows = %d", total)
	}

	// No recipients is a no-op, even with an otherwise empty notice.
	if err := inTx(t, db, true, func(tx *sql.Tx) error { return QueueGovernanceNoticeTx(ctx, tx, GovernanceNotice{}) }); err != nil {
		t.Errorf("empty notice: err = %v", err)
	}
	err := inTx(t, db, true, func(tx *sql.Tx) error {
		return QueueGovernanceNoticeTx(ctx, tx, GovernanceNotice{Kind: models.GovernanceNoticeVoteNeeded, DedupeKey: key})
	})
	if err != nil {
		t.Errorf("no users: %v", err)
	}
}

func TestQueueGroupMembersNoticeTx(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	key := govKey(t, db)
	groupID := uuid.New().String()
	if err := inTx(t, db, true, func(tx *sql.Tx) error {
		return QueueGroupMembersNoticeTx(ctx, tx, groupID, models.GovernanceNoticeGroupUpdate, key)
	}); err != nil {
		t.Fatal(err)
	}
	var userID sql.NullString
	var ntype, rtype, rid string
	err := db.QueryRowContext(ctx, `SELECT user_id, notification_type, resource_type, resource_id FROM email_notifications WHERE dedupe_key = ?`, key).
		Scan(&userID, &ntype, &rtype, &rid)
	if err != nil {
		t.Fatal(err)
	}
	if userID.Valid || ntype != "group_members_notice" || rtype != "group" || rid != groupID {
		t.Errorf("row = %v %s %s %s", userID, ntype, rtype, rid)
	}
}

func TestDatabaseQueue_NackCountsAttempts(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	q := NewDatabaseQueue(db)
	u := govTestUser(t, db)
	id := queueRow(t, db, u, "k:"+uuid.New().String(), "queued", 0, nil, nil)
	if err := q.Nack(ctx, id, "boom"); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var last sql.NullTime
	if err := db.QueryRowContext(ctx, "SELECT attempts, last_attempt_at FROM email_notifications WHERE id = ?", id).Scan(&attempts, &last); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || !last.Valid {
		t.Errorf("attempts = %d, last_attempt_at valid = %v", attempts, last.Valid)
	}
}

// queueRow inserts a notification row directly. key may be empty for none.
func queueRow(t *testing.T, db *DB, userID, key, status string, attempts int, sentAt, lastAttempt *time.Time) string {
	t.Helper()
	id := uuid.New().String()
	var dk any
	if key != "" {
		dk = key
	}
	_, err := db.ExecContext(context.Background(), `
		INSERT INTO email_notifications (id, user_id, notification_type, status, queued_at, sent_at, dedupe_key, attempts, last_attempt_at)
		VALUES (?, ?, 'governance_notice', ?, ?, ?, ?, ?, ?)`,
		id, userID, status, time.Now().UTC().Add(-time.Hour), sentAt, dk, attempts, lastAttempt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM email_notifications WHERE id = ?", id)
	})
	return id
}

func TestDatabaseQueue_WasDedupeKeySentRecently(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	q := NewDatabaseQueue(db)
	u, other := govTestUser(t, db), govTestUser(t, db)
	now := time.Now().UTC()
	recent, old := now.Add(-time.Hour), now.Add(-48*time.Hour)

	queueRow(t, db, u, "sent", "sent", 0, &recent, nil)
	queueRow(t, db, u, "queued", "queued", 0, nil, nil)
	queueRow(t, db, u, "failed", "failed", 1, nil, &recent)
	queueRow(t, db, u, "old", "sent", 0, &old, nil)

	check := func(user, key string, want bool) {
		t.Helper()
		got, err := q.WasDedupeKeySentRecently(ctx, user, key, 24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s/%s = %v, want %v", user, key, got, want)
		}
	}
	check(u, "sent", true)
	check(u, "queued", false)
	check(u, "failed", false)
	check(u, "old", false)
	check(other, "sent", false)

	queueRow(t, db, u, "review:Event", "sent", 0, &recent, nil)
	check(u, "review:Event", true)
	check(u, "review:event", false)
	check(u, "review:Event ", false)
}

func TestDatabaseQueue_RequeueFailedGovernanceNotices(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	q := NewDatabaseQueue(db)
	u := govTestUser(t, db)
	long := time.Now().UTC().Add(-time.Hour)
	fresh := time.Now().UTC().Add(-time.Minute)

	zero := queueRow(t, db, u, "k0", "failed", 0, nil, &long)
	four := queueRow(t, db, u, "k4", "failed", 4, nil, &long)
	five := queueRow(t, db, u, "k5", "failed", 5, nil, &long)
	keyless := queueRow(t, db, u, "", "failed", 0, nil, &long)
	recent := queueRow(t, db, u, "kr", "failed", 1, nil, &fresh)

	if _, err := q.RequeueFailedGovernanceNotices(ctx, GovernanceNoticeMaxAttempts, GovernanceNoticeRetryDelay); err != nil {
		t.Fatal(err)
	}
	statusOf := func(id string) string {
		var s string
		if err := db.QueryRowContext(ctx, "SELECT status FROM email_notifications WHERE id = ?", id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for id, want := range map[string]string{zero: "queued", four: "queued", five: "failed", keyless: "failed", recent: "failed"} {
		if got := statusOf(id); got != want {
			t.Errorf("row %s status = %s, want %s", id, got, want)
		}
	}
}

func TestGroupRepository_NoticeRecipientIDs(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	groupID := createOperatorRequestGroup(t, db)

	member, blocked, deleted, outsider := govTestUser(t, db), govTestUser(t, db), govTestUser(t, db), govTestUser(t, db)
	_ = outsider
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_blocked = TRUE WHERE id = ?", blocked); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE users SET deleted_at = NOW() WHERE id = ?", deleted); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{member, blocked, deleted} {
		if _, err := db.ExecContext(ctx, "INSERT INTO group_members (id, group_id, user_id, joined_at) VALUES (?, ?, ?, NOW())", uuid.New().String(), groupID, u); err != nil {
			t.Fatal(err)
		}
	}

	ids, err := repo.NoticeRecipientIDs(ctx, groupID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != member {
		t.Errorf("recipients = %v, want [%s]", ids, member)
	}
	ids, err = repo.NoticeRecipientIDs(ctx, uuid.New().String())
	if err != nil || ids == nil || len(ids) != 0 {
		t.Errorf("missing group: ids = %v, err = %v", ids, err)
	}
}

func TestGroupHistory_PurgeDeletedGroupsOlderThan(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupHistoryRepository(db)
	g := uuid.New().String()
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM group_history WHERE group_id = ?", g) })
	day := 24 * time.Hour
	now := time.Now().UTC()

	insert := func(deletedAt *time.Time) string {
		e := historyEntry(g, now)
		e.ID = uuid.New().String()
		e.GroupDeletedAt = deletedAt
		return addHistory(t, db, e)
	}
	d366, d364 := now.Add(-366*day), now.Add(-364*day)
	old, recent, kept := insert(&d366), insert(&d364), insert(nil)

	if _, err := repo.PurgeDeletedGroupsOlderThan(ctx, 365*day); err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool {
		var n int
		_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_history WHERE id = ?", id).Scan(&n)
		return n == 1
	}
	if exists(old) || !exists(recent) || !exists(kept) {
		t.Errorf("exists old=%v recent=%v null=%v", exists(old), exists(recent), exists(kept))
	}

	// More than one batch.
	for i := 0; i < 1005; i++ {
		_, err := db.ExecContext(ctx, `INSERT INTO group_history (id, group_id, actor_kind, action, created_at, group_deleted_at)
			VALUES (?, ?, 'admin', 'bulk', ?, ?)`, uuid.New().String(), g, now, d366)
		if err != nil {
			t.Fatal(err)
		}
	}
	n, err := repo.PurgeDeletedGroupsOlderThan(ctx, 365*day)
	if err != nil || n != 1005 {
		t.Errorf("purged %d, err %v, want 1005", n, err)
	}
}

func TestGroupOperatorRequests_PurgeClosedOlderThan(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupOperatorRequestRepository(db)
	day := 24 * time.Hour
	now := time.Now().UTC()

	insert := func(status string, createdAt time.Time, closedAt *time.Time) string {
		g := createOperatorRequestGroup(t, db)
		id := uuid.New().String()
		_, err := db.ExecContext(ctx, `INSERT INTO group_operator_requests (id, group_id, kind, status, created_at, closed_at)
			VALUES (?, ?, 'review', ?, ?, ?)`, id, g, status, createdAt, closedAt)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	c91, c89 := now.Add(-91*day), now.Add(-89*day)
	old := insert("closed", now.Add(-100*day), &c91)
	recent := insert("closed", now.Add(-100*day), &c89)
	open := insert("open", now.Add(-200*day), nil)

	if _, err := repo.PurgeClosedOlderThan(ctx, 90*day); err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool {
		var n int
		_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_operator_requests WHERE id = ?", id).Scan(&n)
		return n == 1
	}
	if exists(old) || !exists(recent) || !exists(open) {
		t.Errorf("exists old=%v recent=%v open=%v", exists(old), exists(recent), exists(open))
	}
}
