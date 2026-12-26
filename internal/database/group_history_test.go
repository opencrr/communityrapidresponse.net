package database

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func strp(s string) *string { return &s }

func historyEntry(groupID string, at time.Time) models.GroupHistoryEntry {
	return models.GroupHistoryEntry{GroupID: groupID, ActorKind: "admin", Action: "test_action", CreatedAt: at}
}

func addHistory(t *testing.T, db *DB, e models.GroupHistoryEntry) string {
	t.Helper()
	if e.ID == "" {
		e.ID = uuid.New().String()
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := NewGroupHistoryRepository(db).AddTx(context.Background(), tx, e); err != nil {
		_ = tx.Rollback()
		t.Fatalf("AddTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM group_history WHERE id = ?", e.ID) })
	return e.ID
}

func historyIDs(es []models.GroupHistoryEntry) []string {
	ids := []string{}
	for _, e := range es {
		ids = append(ids, e.ID)
	}
	return ids
}

func TestGroupHistory_AddTxRollback(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := uuid.New().String()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := historyEntry(g, time.Time{})
	e.ID = uuid.New().String()
	if err := NewGroupHistoryRepository(db).AddTx(ctx, tx, e); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	var n int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_history WHERE group_id = ?", g).Scan(&n)
	if n != 0 {
		t.Errorf("rows after rollback = %d", n)
	}
}

func TestGroupHistory_ListOrderCursorLimit(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupHistoryRepository(db)
	g := uuid.New().String()
	base := time.Now().UTC().Truncate(time.Second)
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM group_history WHERE group_id = ?", g) })

	oldest := addHistory(t, db, historyEntry(g, base))
	a := historyEntry(g, base.Add(time.Second))
	a.ID = "00000000-0000-0000-0000-00000000000a"
	b := historyEntry(g, base.Add(time.Second))
	b.ID = "00000000-0000-0000-0000-00000000000b"
	addHistory(t, db, a)
	addHistory(t, db, b)
	newest := addHistory(t, db, historyEntry(g, base.Add(2*time.Second+123*time.Microsecond)))

	all, err := repo.ListForGroup(ctx, g, "u", "", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{newest, b.ID, a.ID, oldest}
	if got := historyIDs(all); len(got) != 4 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Fatalf("order = %v, want %v", got, want)
	}

	// Page of 2 splits the tied created_at entries across pages.
	p1, _ := repo.ListForGroup(ctx, g, "u", "", nil, 2)
	if len(p1) != 2 {
		t.Fatalf("page 1 len = %d", len(p1))
	}
	last := p1[1]
	p2, _ := repo.ListForGroup(ctx, g, "u", "", &models.GroupHistoryCursor{CreatedAt: last.CreatedAt, ID: last.ID}, 2)
	if got := historyIDs(p2); len(got) != 2 || got[0] != a.ID || got[1] != oldest {
		t.Errorf("page 2 = %v", got)
	}

	// Clamps.
	if EffectiveGroupHistoryLimit(0) != 50 || EffectiveGroupHistoryLimit(-3) != 50 ||
		EffectiveGroupHistoryLimit(101) != 100 || EffectiveGroupHistoryLimit(7) != 7 {
		t.Error("limit clamps wrong")
	}
	for i := 0; i < 110; i++ {
		addHistory(t, db, historyEntry(g, base.Add(time.Duration(10+i)*time.Second)))
	}
	if d, _ := repo.ListForGroup(ctx, g, "u", "", nil, 0); len(d) != 50 {
		t.Errorf("default limit returned %d", len(d))
	}
	// 114 entries exist, so only the upper clamp holds the page to 100.
	if d, _ := repo.ListForGroup(ctx, g, "u", "", nil, 1000); len(d) != 100 {
		t.Errorf("max limit returned %d", len(d))
	}
}

func TestGroupHistory_Hidden(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupHistoryRepository(db)
	g := uuid.New().String()
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM group_history WHERE group_id = ?", g) })
	now := time.Now().UTC()

	byUser := historyEntry(g, now)
	byUser.HiddenFromUserID = strp("user-a")
	byFp := historyEntry(g, now.Add(time.Second))
	byFp.HiddenFromFingerprint = strp("fp-a")
	empty := historyEntry(g, now.Add(2*time.Second))
	empty.HiddenFromFingerprint = strp("")
	plain := historyEntry(g, now.Add(3*time.Second))
	idUser, idFp, idEmpty, idPlain := addHistory(t, db, byUser), addHistory(t, db, byFp), addHistory(t, db, empty), addHistory(t, db, plain)

	has := func(es []models.GroupHistoryEntry, id string) bool {
		for _, e := range es {
			if e.ID == id {
				return true
			}
		}
		return false
	}
	forA, _ := repo.ListForGroup(ctx, g, "user-a", "fp-a", nil, 0)
	if has(forA, idUser) || has(forA, idFp) || !has(forA, idEmpty) || !has(forA, idPlain) {
		t.Errorf("viewer A sees %v", historyIDs(forA))
	}
	forB, _ := repo.ListForGroup(ctx, g, "user-b", "fp-b", nil, 0)
	if len(forB) != 4 {
		t.Errorf("viewer B sees %d, want 4", len(forB))
	}
	noFp, _ := repo.ListForGroup(ctx, g, "user-b", "", nil, 0)
	if len(noFp) != 4 {
		t.Errorf("empty fingerprint hid entries: %d", len(noFp))
	}
}

func TestGroupHistory_UnhideAndMarkDeleted(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupHistoryRepository(db)
	g := uuid.New().String()
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM group_history WHERE group_id = ?", g) })
	p1, p2 := uuid.New().String(), uuid.New().String()

	e1 := historyEntry(g, time.Time{})
	e1.ProposalID, e1.HiddenFromUserID, e1.HiddenFromFingerprint = &p1, strp("u"), strp("fp")
	e2 := historyEntry(g, time.Time{})
	e2.ProposalID, e2.HiddenFromUserID = &p2, strp("u")
	id1, id2 := addHistory(t, db, e1), addHistory(t, db, e2)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UnhideProposalTx(ctx, tx, p1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var u1, u2 *string
	_ = db.QueryRowContext(ctx, "SELECT hidden_from_user_id FROM group_history WHERE id = ?", id1).Scan(&u1)
	_ = db.QueryRowContext(ctx, "SELECT hidden_from_user_id FROM group_history WHERE id = ?", id2).Scan(&u2)
	if u1 != nil || u2 == nil {
		t.Errorf("unhide: e1=%v e2=%v", u1, u2)
	}

	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkGroupDeletedTx(ctx, tx, g); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var first time.Time
	_ = db.QueryRowContext(ctx, "SELECT group_deleted_at FROM group_history WHERE id = ?", id1).Scan(&first)
	if first.IsZero() {
		t.Fatal("group_deleted_at not set")
	}
	_, _ = db.ExecContext(ctx, "UPDATE group_history SET group_deleted_at = '2020-01-01 00:00:00' WHERE id = ?", id1)
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkGroupDeletedTx(ctx, tx, g); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var again time.Time
	_ = db.QueryRowContext(ctx, "SELECT group_deleted_at FROM group_history WHERE id = ?", id1).Scan(&again)
	if again.Year() != 2020 {
		t.Errorf("existing group_deleted_at moved to %v", again)
	}
}

func TestGroupHistory_OutlivesGroupAndHasNoFKs(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := govGroup(t, db)
	id := addHistory(t, db, historyEntry(g, time.Time{}))
	if _, err := db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", g); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM group_history WHERE id = ?", id).Scan(&n)
	if n != 1 {
		t.Error("entry did not outlive its group")
	}
	_ = db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM information_schema.REFERENTIAL_CONSTRAINTS WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'group_history'").Scan(&n)
	if n != 0 {
		t.Errorf("group_history has %d foreign keys", n)
	}
}

func TestGroupHistory_ScrubOnUserDeletion(t *testing.T) {
	for _, mode := range []string{"delete", "softdelete"} {
		t.Run(mode, func(t *testing.T) {
			db := testDB(t)
			ctx := context.Background()
			users := NewUserRepository(db)
			g := uuid.New().String()
			victim := govUser(t, db, "victim", "")
			other := govUser(t, db, "other", "")
			t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM group_history WHERE group_id = ?", g) })

			a := historyEntry(g, time.Time{})
			a.ActorUserID, a.TargetType, a.TargetID, a.HiddenFromUserID, a.HiddenFromFingerprint =
				&victim, strp("user"), &victim, &victim, strp("fp-keep")
			b := historyEntry(g, time.Time{})
			b.TargetType, b.TargetID = strp("resource"), &victim
			c := historyEntry(g, time.Time{})
			c.ActorUserID, c.TargetType, c.TargetID, c.HiddenFromUserID = &other, strp("user"), &other, &other
			ia, ib, ic := addHistory(t, db, a), addHistory(t, db, b), addHistory(t, db, c)

			var err error
			if mode == "delete" {
				err = users.Delete(ctx, victim, "fp")
			} else {
				err = users.SoftDelete(ctx, victim, uuid.New().String(), "fp")
			}
			if err != nil {
				t.Fatal(err)
			}
			read := func(id string) (actor, target, hidden, fp *string) {
				_ = db.QueryRowContext(ctx,
					"SELECT actor_user_id, target_id, hidden_from_user_id, hidden_from_fingerprint FROM group_history WHERE id = ?", id).
					Scan(&actor, &target, &hidden, &fp)
				return
			}
			actor, target, hidden, fp := read(ia)
			if actor != nil || target != nil || hidden != nil || fp == nil || *fp != "fp-keep" {
				t.Errorf("entry a not scrubbed correctly: %v %v %v %v", actor, target, hidden, fp)
			}
			if _, target, _, _ := read(ib); target == nil || *target != victim {
				t.Error("non-user target_id was cleared")
			}
			actor, target, hidden, _ = read(ic)
			if actor == nil || target == nil || hidden == nil {
				t.Error("other user's entry was touched")
			}
			if err := scrubMissing(users, mode); err != ErrUserNotFound {
				t.Errorf("unknown ID error = %v", err)
			}
		})
	}
}

func scrubMissing(users *UserRepository, mode string) error {
	ctx := context.Background()
	id := uuid.New().String()
	if mode == "delete" {
		return users.Delete(ctx, id, "fp")
	}
	return users.SoftDelete(ctx, id, uuid.New().String(), "fp")
}
