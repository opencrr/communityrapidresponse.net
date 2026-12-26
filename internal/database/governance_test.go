package database

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
)

func govUser(t *testing.T, db *DB, label string, flags string) string {
	t.Helper()
	id := uuid.New().String()
	sfx := id[:8]
	q := `INSERT INTO users (id, username, email, password_hash` + flags + `) VALUES (?, ?, ?, 'hash'`
	switch flags {
	case "":
	case ", is_blocked":
		q += ", TRUE"
	case ", deleted_at":
		q += ", NOW()"
	case ", is_superuser":
		q += ", TRUE"
	}
	q += ")"
	if _, err := db.ExecContext(context.Background(), q, id, "gov_"+label+"_"+sfx, "gov_"+label+"_"+sfx+"@example.test"); err != nil {
		t.Fatalf("insert user %s: %v", label, err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", id) })
	return id
}

func govGroup(t *testing.T, db *DB) string {
	t.Helper()
	id := uuid.New().String()
	if _, err := db.ExecContext(context.Background(), "INSERT INTO `groups` (id, name) VALUES (?, ?)", id, "gov_"+id[:8]); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM `groups` WHERE id = ?", id) })
	return id
}

func govMember(t *testing.T, db *DB, groupID, userID string, admin bool) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO group_members (id, group_id, user_id, is_admin) VALUES (?, ?, ?, ?)",
		uuid.New().String(), groupID, userID, admin); err != nil {
		t.Fatalf("insert member: %v", err)
	}
}

func TestEligibleAdmins(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)

	ord1 := govUser(t, db, "ord1", "")
	ord2 := govUser(t, db, "ord2", "")
	plain := govUser(t, db, "plain", "")
	blocked := govUser(t, db, "blocked", ", is_blocked")
	deleted := govUser(t, db, "deleted", ", deleted_at")
	super := govUser(t, db, "super", ", is_superuser")
	banned := govUser(t, db, "banned", "")

	for _, id := range []string{ord1, ord2, blocked, deleted, super, banned} {
		govMember(t, db, g, id, true)
	}
	govMember(t, db, g, plain, false)
	if _, err := db.ExecContext(ctx, "INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)",
		uuid.New().String(), g, banned); err != nil {
		t.Fatalf("ban: %v", err)
	}

	wantAdmins := []string{ord1, ord2, blocked, deleted, super, banned}
	sort.Strings(wantAdmins)
	gotAdmins, err := repo.AdminMemberIDs(ctx, g)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotAdmins, wantAdmins) {
		t.Fatalf("AdminMemberIDs = %v, want %v", gotAdmins, wantAdmins)
	}

	want := []string{ord1, ord2}
	sort.Strings(want)

	got, err := repo.EligibleAdmins(ctx, g)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("EligibleAdmins = %v, want %v", got, want)
	}

	all := map[string]bool{ord1: true, ord2: true, plain: false, blocked: false, deleted: false, super: false, banned: false}
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(ctx, tx, g); err != nil {
			return err
		}
		if err := LockUsersTx(ctx, tx, gotAdmins...); err != nil {
			return err
		}
		got, err := EligibleAdminsTx(ctx, tx, g)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("EligibleAdminsTx = %v, want %v", got, want)
		}
		for id, exp := range all {
			ok, err := IsEligibleAdminTx(ctx, tx, g, id)
			if err != nil {
				return err
			}
			if ok != exp {
				t.Errorf("IsEligibleAdminTx(%s) = %v, want %v", id, ok, exp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestConsensusThreshold(t *testing.T) {
	want := []int{2, 2, 2, 2, 3, 3, 4, 4}
	for n, w := range want {
		if got := ConsensusThreshold(n); got != w {
			t.Errorf("ConsensusThreshold(%d) = %d, want %d", n, got, w)
		}
	}
}

func TestCanReachThreshold(t *testing.T) {
	cases := []struct {
		counted  []string
		excluded []string
		want     bool
	}{
		{[]string{"a", "b"}, []string{"a"}, false},
		{[]string{"a", "b", "c"}, []string{"a"}, true},
		{[]string{"a", "b", "c", "d"}, []string{"a", "b"}, false},
	}
	for i, c := range cases {
		if got := NewAdminSets(c.counted, c.excluded...).CanReachThreshold(); got != c.want {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestNewAdminSets(t *testing.T) {
	in := []string{"a", "b", "c"}
	s := NewAdminSets(in, "b", "zzz")
	in[0], in[1], in[2] = "x", "y", "z"
	if !reflect.DeepEqual(s.Counted, []string{"a", "b", "c"}) {
		t.Errorf("Counted = %v", s.Counted)
	}
	if !reflect.DeepEqual(s.Voting, []string{"a", "c"}) {
		t.Errorf("Voting = %v", s.Voting)
	}
	s2 := NewAdminSets([]string{"a"}, "nope")
	if !reflect.DeepEqual(s2.Voting, []string{"a"}) {
		t.Errorf("Voting = %v", s2.Voting)
	}
}

// testLockOrder checks that lock(B, A) takes A first and B only after A is released.
func testLockOrder(t *testing.T, db *DB, table string, a, b string, lock func(context.Context, *sql.Tx, ...string) error) {
	ctx := context.Background()
	if a > b {
		a, b = b, a
	}
	sel := func(id string) string { return "SELECT id FROM " + table + " WHERE id = '" + id + "' FOR UPDATE" }

	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := blocker.ExecContext(ctx, sel(a)); err != nil {
		t.Fatal(err)
	}

	connCh := make(chan int64, 1)
	done := make(chan error, 1)
	go func() {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			connCh <- 0
			done <- err
			return
		}
		var cid int64
		if err := tx.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&cid); err != nil {
			connCh <- 0
			_ = tx.Rollback()
			done <- err
			return
		}
		connCh <- cid
		if err := lock(ctx, tx, b, a); err != nil {
			_ = tx.Rollback()
			done <- err
			return
		}
		done <- tx.Commit()
	}()

	cid := <-connCh
	if cid == 0 {
		t.Fatalf("goroutine failed: %v", <-done)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.INNODB_TRX WHERE trx_mysql_thread_id = ? AND trx_state = 'LOCK WAIT'", cid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second transaction never reached LOCK WAIT")
		}
		time.Sleep(250 * time.Millisecond)
	}

	third, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := third.QueryRowContext(ctx, sel(b)+" NOWAIT").Scan(&got); err != nil {
		t.Errorf("B was locked before A: %v", err)
	}
	_ = third.Rollback()
	_ = blocker.Rollback()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second transaction: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second transaction did not finish")
	}
}

func TestLockGroupsTxOrder(t *testing.T) {
	db := testDB(t)
	testLockOrder(t, db, "`groups`", govGroup(t, db), govGroup(t, db), LockGroupsTx)
}

func TestLockUsersTxOrder(t *testing.T) {
	db := testDB(t)
	testLockOrder(t, db, "users", govUser(t, db, "l1", ""), govUser(t, db, "l2", ""), LockUsersTx)
}

func TestLockTxMissingAndDuplicates(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := govGroup(t, db)
	err := db.Transaction(ctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(ctx, tx); err != nil {
			t.Errorf("no ids: %v", err)
		}
		if err := LockGroupsTx(ctx, tx, g, g, ""); err != nil {
			t.Errorf("duplicates: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		return LockConnectionsTx(ctx, tx, uuid.New().String())
	})
	if !errors.Is(err, ErrLockTargetMissing) {
		t.Fatalf("got %v, want ErrLockTargetMissing", err)
	}
}
