package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func createOperatorRequestGroup(t *testing.T, db *DB) string {
	t.Helper()
	id := uuid.New().String()
	if _, err := db.ExecContext(context.Background(), "INSERT INTO `groups` (id, name) VALUES (?, 'Operator Request Group')", id); err != nil {
		t.Fatalf("create group: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(context.Background(), "DELETE FROM `groups` WHERE id = ?", id)
	})
	return id
}

func createOperatorRequestUser(t *testing.T, db *DB) string {
	t.Helper()
	id := createGroupTestUser(t, db, "opreq_"+uuid.New().String()[:8])
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", id) })
	return id
}

// createOpReq runs CreateTx in its own committed transaction and registers cleanup.
func createOpReq(t *testing.T, db *DB, req *models.GroupOperatorRequest) (string, bool, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, created, err := NewGroupOperatorRequestRepository(db).CreateTx(ctx, tx, req)
	if err != nil {
		_ = tx.Rollback()
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_operator_requests WHERE id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE resource_id = ? AND action = ?", req.GroupID, models.AuditActionGroupOperatorRequestCreated)
	})
	return id, created, nil
}

func countOpReqs(t *testing.T, db *DB, groupID string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM group_operator_requests WHERE group_id = ?", groupID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestGroupOperatorRequests_Created(t *testing.T) {
	db := testDB(t)
	g := createOperatorRequestGroup(t, db)
	u := createOperatorRequestUser(t, db)
	before := time.Now().UTC().Add(-time.Second)
	id, created, err := createOpReq(t, db, &models.GroupOperatorRequest{
		ID: "ignored", GroupID: g, RequestedBy: &u, RequesterIsAdmin: true,
		Kind: models.OperatorRequestKindReview, Reason: strp("please look"), Status: "closed",
	})
	if err != nil || !created {
		t.Fatalf("CreateTx = %v, %v", created, err)
	}
	if _, perr := uuid.Parse(id); perr != nil || id == "ignored" {
		t.Errorf("id = %q", id)
	}
	var status string
	var reason sql.NullString
	var at time.Time
	if err := db.QueryRowContext(context.Background(), "SELECT status, reason, created_at FROM group_operator_requests WHERE id = ?", id).Scan(&status, &reason, &at); err != nil {
		t.Fatal(err)
	}
	if status != "open" || at.Before(before) {
		t.Errorf("status=%s created_at=%v", status, at)
	}
	if !reason.Valid || reason.String != "please look" {
		t.Errorf("reason = %+v, want %q", reason, "please look")
	}
}

func TestGroupOperatorRequests_Validation(t *testing.T) {
	db := testDB(t)
	g := createOperatorRequestGroup(t, db)
	u := createOperatorRequestUser(t, db)
	long := strings.Repeat("é", 1001)
	ok := strings.Repeat("é", 1000)
	base := func(kind string) models.GroupOperatorRequest {
		r := models.GroupOperatorRequest{GroupID: g, Kind: kind}
		switch kind {
		case models.OperatorRequestKindReview:
			r.RequestedBy, r.RequesterIsAdmin, r.Reason = &u, true, strp("why")
		case models.OperatorRequestKindMemberReview:
			r.RequestedBy, r.Reason = &u, strp("why")
		case models.OperatorRequestKindSoloAddition:
			r.SoloAdditionID = strp(uuid.New().String())
		case models.OperatorRequestKindInactiveAdmin:
			r.RequestedBy, r.TargetUserID = &u, &u
		case models.OperatorRequestKindNoAdmins, models.OperatorRequestKindBlockedCreator:
		default:
			r.RequestedBy = &u
		}
		return r
	}
	cases := map[string]func(r *models.GroupOperatorRequest){
		"no group":                   func(r *models.GroupOperatorRequest) { r.GroupID = "" },
		"blank group":                func(r *models.GroupOperatorRequest) { r.GroupID = "   " },
		"blank requester":            func(r *models.GroupOperatorRequest) { r.RequestedBy = strp("   ") },
		"blank target":               func(r *models.GroupOperatorRequest) { r.TargetUserID = strp("   ") },
		"unknown kind":               func(r *models.GroupOperatorRequest) { r.Kind = "bogus" },
		"long reason":                func(r *models.GroupOperatorRequest) { r.Reason = &long },
		"missing reason":             func(r *models.GroupOperatorRequest) { r.Reason = nil },
		"blank reason":               func(r *models.GroupOperatorRequest) { r.Reason = strp(" \t\n") },
		"review not admin":           func(r *models.GroupOperatorRequest) { r.RequesterIsAdmin = false },
		"requester missing":          func(r *models.GroupOperatorRequest) { r.RequestedBy = nil },
		"solo_addition_id on review": func(r *models.GroupOperatorRequest) { r.SoloAdditionID = strp(uuid.New().String()) },
	}
	for name, mutate := range cases {
		r := base(models.OperatorRequestKindReview)
		mutate(&r)
		if _, _, err := createOpReq(t, db, &r); !errors.Is(err, ErrInvalidOperatorRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	other := map[string]models.GroupOperatorRequest{}
	r := base(models.OperatorRequestKindMemberReview)
	r.RequesterIsAdmin = true
	other["member_review admin"] = r
	r = base(models.OperatorRequestKindMemberReview)
	r.Reason = nil
	other["member_review missing reason"] = r
	r = base(models.OperatorRequestKindMemberReview)
	r.Reason = strp(" \t\n")
	other["member_review blank reason"] = r
	r = base(models.OperatorRequestKindNoAdmins)
	r.RequestedBy = &u
	other["no_admins with requester"] = r
	r = base(models.OperatorRequestKindSoloAddition)
	r.SoloAdditionID = nil
	other["solo_addition without id"] = r
	r = base(models.OperatorRequestKindInactiveAdmin)
	r.TargetUserID = nil
	other["inactive_admin without target"] = r
	r = base(models.OperatorRequestKindRelist)
	r.RequestedBy = nil
	other["relist without requester"] = r
	r = base(models.OperatorRequestKindSoloAddition)
	r.SoloAdditionID = strp("")
	other["solo_addition empty id"] = r
	r = base(models.OperatorRequestKindInactiveAdmin)
	r.TargetUserID = strp("")
	other["inactive_admin empty target"] = r
	r = base(models.OperatorRequestKindSoloAddition)
	r.SoloAdditionID = strp("   ")
	other["solo_addition blank id"] = r
	r = base(models.OperatorRequestKindInactiveAdmin)
	r.TargetUserID = strp("   ")
	other["inactive_admin blank target"] = r
	r = base(models.OperatorRequestKindNoAdmins)
	r.GroupID = "   "
	other["no_admins blank group"] = r
	for name, req := range other {
		req := req
		if _, _, err := createOpReq(t, db, &req); !errors.Is(err, ErrInvalidOperatorRequest) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if n := countOpReqs(t, db, g); n != 0 {
		t.Errorf("rows after invalid requests = %d", n)
	}
	r = base(models.OperatorRequestKindReview)
	r.Reason = &ok
	if _, _, err := createOpReq(t, db, &r); err != nil {
		t.Errorf("1000-rune reason rejected: %v", err)
	}
}

func TestGroupOperatorRequests_BlankOptionalReason(t *testing.T) {
	db := testDB(t)
	g := createOperatorRequestGroup(t, db)
	// Whitespace-only counts as missing, however long, so the length limit does not apply.
	blank := strings.Repeat("\u2003", 1001)
	id, created, err := createOpReq(t, db, &models.GroupOperatorRequest{GroupID: g, Kind: models.OperatorRequestKindNoAdmins, Reason: &blank})
	if err != nil || !created {
		t.Fatalf("long blank optional reason: created=%v err=%v", created, err)
	}
	var reason sql.NullString
	if err := db.QueryRowContext(context.Background(), "SELECT reason FROM group_operator_requests WHERE id = ?", id).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason.Valid {
		t.Errorf("reason = %q, want NULL", reason.String)
	}
	long := "x" + strings.Repeat("\u2003", 1000)
	if _, _, err := createOpReq(t, db, &models.GroupOperatorRequest{GroupID: g, Kind: models.OperatorRequestKindBlockedCreator, Reason: &long}); !errors.Is(err, ErrInvalidOperatorRequest) {
		t.Errorf("long nonblank optional reason: err = %v", err)
	}
	if n := countOpReqs(t, db, g); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
}

func TestGroupOperatorRequests_StoredValues(t *testing.T) {
	db := testDB(t)
	g := createOperatorRequestGroup(t, db)
	u := createOperatorRequestUser(t, db)
	target := createOperatorRequestUser(t, db)
	note := "note"
	closed := time.Now().UTC()
	notice := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	id, _, err := createOpReq(t, db, &models.GroupOperatorRequest{
		GroupID: g, RequestedBy: &u, RequesterIsAdmin: true, Kind: models.OperatorRequestKindInactiveAdmin, TargetUserID: &target,
		ExtendsFreeze: true, NoticeSentAt: &notice, OperatorNote: &note, ClosedAt: &closed,
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotNote sql.NullString
	var gotClosed, gotNotice sql.NullTime
	var freeze, isAdmin bool
	var gotTarget sql.NullString
	err = db.QueryRowContext(context.Background(),
		"SELECT operator_note, closed_at, extends_freeze, target_user_id, notice_sent_at, requester_is_admin FROM group_operator_requests WHERE id = ?", id).
		Scan(&gotNote, &gotClosed, &freeze, &gotTarget, &gotNotice, &isAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if gotNote.Valid || gotClosed.Valid || !freeze || gotTarget.String != target || !isAdmin || !gotNotice.Valid || !gotNotice.Time.Equal(notice) {
		t.Errorf("stored: note=%v closed=%v freeze=%v target=%v notice=%v", gotNote, gotClosed, freeze, gotTarget, gotNotice)
	}
}

func TestGroupOperatorRequests_AutomaticDuplicates(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := createOperatorRequestGroup(t, db)
	auto := func(kind string) *models.GroupOperatorRequest {
		return &models.GroupOperatorRequest{GroupID: g, Kind: kind}
	}

	first, created, err := createOpReq(t, db, auto(models.OperatorRequestKindNoAdmins))
	if err != nil || !created {
		t.Fatalf("first = %v, %v", created, err)
	}
	second, created, err := createOpReq(t, db, auto(models.OperatorRequestKindNoAdmins))
	if err != nil || created || second != first {
		t.Fatalf("second = %s, %v, %v (want %s, false)", second, created, err, first)
	}
	if n := countOpReqs(t, db, g); n != 1 {
		t.Errorf("rows = %d", n)
	}
	if _, err := db.ExecContext(ctx, "UPDATE group_operator_requests SET status = 'closed' WHERE id = ?", first); err != nil {
		t.Fatal(err)
	}
	third, created, err := createOpReq(t, db, auto(models.OperatorRequestKindNoAdmins))
	if err != nil || !created || third == first {
		t.Fatalf("after close = %s, %v, %v", third, created, err)
	}
	if _, created, err = createOpReq(t, db, auto(models.OperatorRequestKindBlockedCreator)); err != nil || !created {
		t.Errorf("blocked_creator = %v, %v", created, err)
	}
	u := createOperatorRequestUser(t, db)
	for i := 0; i < 2; i++ {
		_, created, err := createOpReq(t, db, &models.GroupOperatorRequest{
			GroupID: g, RequestedBy: &u, RequesterIsAdmin: true, Kind: models.OperatorRequestKindReview, Reason: strp("again"),
		})
		if err != nil || !created {
			t.Errorf("review %d = %v, %v", i, created, err)
		}
	}
}

func TestGroupOperatorRequests_RolledBack(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := createOperatorRequestGroup(t, db)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewGroupOperatorRequestRepository(db).CreateTx(ctx, tx, &models.GroupOperatorRequest{GroupID: g, Kind: models.OperatorRequestKindNoAdmins}); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	var audits int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?", g, models.AuditActionGroupOperatorRequestCreated).Scan(&audits)
	if n := countOpReqs(t, db, g); n != 0 || audits != 0 {
		t.Errorf("requests=%d audits=%d", n, audits)
	}
}

func TestGroupOperatorRequests_Audit(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := createOperatorRequestGroup(t, db)
	u := createOperatorRequestUser(t, db)
	secret := "super-secret-reason-text"
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	id, _, err := NewGroupOperatorRequestRepository(db).CreateTx(ctx, tx, &models.GroupOperatorRequest{
		GroupID: g, RequestedBy: &u, RequesterIsAdmin: true, Kind: models.OperatorRequestKindReview, Reason: &secret,
	})
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	var details, resType string
	var userID sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT user_id, resource_type, details FROM audit_log WHERE resource_id = ? AND action = ?",
		g, models.AuditActionGroupOperatorRequestCreated).Scan(&userID, &resType, &details)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("audit row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM group_operator_requests WHERE id = ?", id)
		_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE resource_id = ? AND action = ?", g, models.AuditActionGroupOperatorRequestCreated)
	})
	var decoded map[string]any
	if err := json.Unmarshal([]byte(details), &decoded); err != nil {
		t.Fatalf("details not JSON: %v (%s)", err, details)
	}
	if userID.String != u || resType != "group" || len(decoded) != 2 ||
		decoded["request_id"] != id || decoded["kind"] != models.OperatorRequestKindReview || strings.Contains(details, secret) {
		t.Errorf("audit user=%v type=%s details=%s", userID, resType, details)
	}
	// An existing automatic request writes no further audit entry.
	auto := &models.GroupOperatorRequest{GroupID: g, Kind: models.OperatorRequestKindNoAdmins}
	_, _, _ = createOpReq(t, db, auto)
	_, created, _ := createOpReq(t, db, auto)
	var n int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?", g, models.AuditActionGroupOperatorRequestCreated).Scan(&n)
	if created || n != 2 {
		t.Errorf("created=%v audits=%d (want false, 2)", created, n)
	}
}

func TestGroupOperatorRequests_GroupDeleted(t *testing.T) {
	db := testDB(t)
	g := createOperatorRequestGroup(t, db)
	if _, _, err := createOpReq(t, db, &models.GroupOperatorRequest{GroupID: g, Kind: models.OperatorRequestKindNoAdmins}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), "DELETE FROM `groups` WHERE id = ?", g); err != nil {
		t.Fatal(err)
	}
	if n := countOpReqs(t, db, g); n != 0 {
		t.Errorf("rows = %d", n)
	}
}

func TestGroupOperatorRequests_AccountDeletion(t *testing.T) {
	for _, soft := range []bool{false, true} {
		name := "hard"
		if soft {
			name = "soft"
		}
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			ctx := context.Background()
			g := createOperatorRequestGroup(t, db)
			requester := createOperatorRequestUser(t, db)
			target := createOperatorRequestUser(t, db)
			bystander := createOperatorRequestUser(t, db)
			mine, _, err := createOpReq(t, db, &models.GroupOperatorRequest{
				GroupID: g, RequestedBy: &requester, Kind: models.OperatorRequestKindInactiveAdmin, TargetUserID: &target})
			if err != nil {
				t.Fatal(err)
			}
			theirs, _, err := createOpReq(t, db, &models.GroupOperatorRequest{
				GroupID: g, RequestedBy: &bystander, Kind: models.OperatorRequestKindInactiveAdmin, TargetUserID: &bystander})
			if err != nil {
				t.Fatal(err)
			}
			del := func(id string) {
				if soft {
					if err := NewUserRepository(db).SoftDelete(ctx, id, uuid.New().String(), "hmac:"+id); err != nil {
						t.Fatal(err)
					}
				} else if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", id); err != nil {
					t.Fatal(err)
				}
			}
			del(requester)
			del(target)
			var by, tg sql.NullString
			var status string
			if err := db.QueryRowContext(ctx, "SELECT requested_by, target_user_id, status FROM group_operator_requests WHERE id = ?", mine).Scan(&by, &tg, &status); err != nil {
				t.Fatal(err)
			}
			if by.Valid || tg.Valid || status != "open" {
				t.Errorf("mine: by=%v target=%v status=%s", by, tg, status)
			}
			if err := db.QueryRowContext(ctx, "SELECT requested_by, target_user_id FROM group_operator_requests WHERE id = ?", theirs).Scan(&by, &tg); err != nil {
				t.Fatal(err)
			}
			if by.String != bystander || tg.String != bystander {
				t.Errorf("bystander request changed: by=%v target=%v", by, tg)
			}
		})
	}
}
