package database

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

var modelsLinkReq = models.CreateInviteLinkRequest{}

func ciInvitation(t *testing.T, db *DB, groupID, userID, invitedBy, status string) string {
	t.Helper()
	id := uuid.New().String()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO group_invitations (id, group_id, user_id, invited_by, status, expires_at) VALUES (?, ?, ?, ?, ?, DATE_ADD(NOW(), INTERVAL 7 DAY))",
		id, groupID, userID, invitedBy, status); err != nil {
		t.Fatalf("insert invitation: %v", err)
	}
	return id
}

func ciLink(t *testing.T, db *DB, groupID, createdBy string) string {
	t.Helper()
	id := uuid.New().String()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO group_invite_links (id, group_id, token, created_by) VALUES (?, ?, ?, ?)",
		id, groupID, uuid.New().String(), createdBy); err != nil {
		t.Fatalf("insert link: %v", err)
	}
	return id
}

func ciStatus(t *testing.T, db *DB, id string) string {
	t.Helper()
	var s string
	if err := db.QueryRowContext(context.Background(), "SELECT status FROM group_invitations WHERE id = ?", id).Scan(&s); err != nil {
		t.Fatalf("invitation status: %v", err)
	}
	return s
}

func ciLinkExists(t *testing.T, db *DB, id string) bool {
	t.Helper()
	return txCount(t, db, "SELECT COUNT(*) FROM group_invite_links WHERE id = ?", id) == 1
}

func ciWantStatus(t *testing.T, db *DB, id, want string) {
	t.Helper()
	if got := ciStatus(t, db, id); got != want {
		t.Errorf("invitation %s: status %q, want %q", id, got, want)
	}
}

// ciWaitLockWait polls INNODB_TRX until the thread waits on a lock.
func ciWaitLockWait(t *testing.T, db *DB, threadID int64, done <-chan struct{}) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM information_schema.INNODB_TRX WHERE trx_mysql_thread_id = ? AND trx_state = 'LOCK WAIT'",
			threadID).Scan(&waiting); err != nil {
			t.Fatalf("poll INNODB_TRX: %v", err)
		}
		if waiting == 1 {
			return
		}
		select {
		case <-done:
			t.Fatal("call returned before waiting on a lock")
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("call never waited on a lock")
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// ciSecondHandle returns a handle limited to one connection and that connection's thread ID.
func ciSecondHandle(t *testing.T) (*DB, int64) {
	t.Helper()
	db2 := testDB(t)
	db2.SetMaxOpenConns(1)
	db2.SetMaxIdleConns(1)
	var threadID int64
	if err := db2.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&threadID); err != nil {
		t.Fatalf("connection id: %v", err)
	}
	return db2, threadID
}

func TestBanCancelsInvitationsAndRevokesLinks(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	other := govGroup(t, db)
	target := govUser(t, db, "bt", "")
	member := govUser(t, db, "bm", "")
	invitee := govUser(t, db, "bi", "")
	admin := govUser(t, db, "ba", "")
	for _, gid := range []string{g, other} {
		govMember(t, db, gid, target, false)
		govMember(t, db, gid, member, false)
	}

	sent := ciInvitation(t, db, g, invitee, target, "pending")
	received := ciInvitation(t, db, g, target, member, "pending")
	sentElsewhere := ciInvitation(t, db, other, invitee, target, "pending")
	memberSent := ciInvitation(t, db, g, admin, member, "pending")
	targetLink := ciLink(t, db, g, target)
	memberLink := ciLink(t, db, g, member)
	targetLinkElsewhere := ciLink(t, db, other, target)

	if err := repo.BlockAndRemoveMember(ctx, g, target, &admin, nil); err != nil {
		t.Fatalf("BlockAndRemoveMember: %v", err)
	}
	ciWantStatus(t, db, sent, "cancelled")
	ciWantStatus(t, db, received, "cancelled")
	ciWantStatus(t, db, sentElsewhere, "pending")
	ciWantStatus(t, db, memberSent, "pending")
	if ciLinkExists(t, db, targetLink) {
		t.Error("target's link should be revoked")
	}
	if !ciLinkExists(t, db, memberLink) || !ciLinkExists(t, db, targetLinkElsewhere) {
		t.Error("other links should be untouched")
	}
}

func TestTwoBansOneInvitee(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	a := govUser(t, db, "a", "")
	b := govUser(t, db, "b", "")
	x := govUser(t, db, "x", "")
	govMember(t, db, g, a, false)
	govMember(t, db, g, b, false)

	if _, err := repo.CreateInvitation(ctx, g, x, a); err != nil {
		t.Fatalf("A invites X: %v", err)
	}
	if err := repo.BlockAndRemoveMember(ctx, g, a, nil, nil); err != nil {
		t.Fatalf("ban A: %v", err)
	}
	if _, err := repo.CreateInvitation(ctx, g, x, b); err != nil {
		t.Fatalf("B invites X: %v", err)
	}
	if err := repo.BlockAndRemoveMember(ctx, g, b, nil, nil); err != nil {
		t.Fatalf("ban B: %v", err)
	}
	if n := txCount(t, db, "SELECT COUNT(*) FROM group_invitations WHERE group_id = ? AND user_id = ? AND status = 'cancelled'", g, x); n != 2 {
		t.Errorf("cancelled rows = %d, want 2", n)
	}
}

func TestReinvitation(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	inviter := govUser(t, db, "i", "")
	x := govUser(t, db, "x", "")
	govMember(t, db, g, inviter, false)

	for i := 0; i < 2; i++ {
		inv, err := repo.CreateInvitation(ctx, g, x, inviter)
		if err != nil {
			t.Fatalf("invitation %d: %v", i, err)
		}
		if _, err := repo.DeclineInvitation(ctx, inv.ID, x); err != nil {
			t.Fatalf("decline %d: %v", i, err)
		}
	}

	// An expired pending invitation does not block a new one.
	old := ciInvitation(t, db, g, x, inviter, "pending")
	if _, err := db.ExecContext(ctx, "UPDATE group_invitations SET expires_at = DATE_SUB(NOW(), INTERVAL 1 DAY) WHERE id = ?", old); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateInvitation(ctx, g, x, inviter); err != nil {
		t.Fatalf("invitation after expiry: %v", err)
	}
	ciWantStatus(t, db, old, "expired")

	if _, err := repo.CreateInvitation(ctx, g, x, inviter); !errors.Is(err, ErrInvitationAlreadyPending) {
		t.Fatalf("second pending invitation: %v, want ErrInvitationAlreadyPending", err)
	}
}

func TestLeavingCancelsInvitationsAndRevokesLinks(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	other := govGroup(t, db)
	leaver := govUser(t, db, "l", "")
	x := govUser(t, db, "x", "")
	govMember(t, db, g, leaver, false)
	govMember(t, db, other, leaver, false)

	inv := ciInvitation(t, db, g, x, leaver, "pending")
	invOther := ciInvitation(t, db, other, x, leaver, "pending")
	link := ciLink(t, db, g, leaver)
	linkOther := ciLink(t, db, other, leaver)

	if err := repo.RemoveMember(ctx, g, leaver); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	ciWantStatus(t, db, inv, "cancelled")
	ciWantStatus(t, db, invOther, "pending")
	if ciLinkExists(t, db, link) || !ciLinkExists(t, db, linkOther) {
		t.Error("only the leaver's link in the left group should be revoked")
	}
}

func TestAccountDeletionCancelsInvitationsAndRevokesLinks(t *testing.T) {
	for _, soft := range []bool{false, true} {
		name := "hard"
		if soft {
			name = "soft"
		}
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			ctx := context.Background()
			repo := NewUserRepository(db)
			g1 := govGroup(t, db)
			g2 := govGroup(t, db)
			sender := govUser(t, db, "s", "")
			x := govUser(t, db, "x", "")
			inv1 := ciInvitation(t, db, g1, x, sender, "pending")
			inv2 := ciInvitation(t, db, g2, x, sender, "pending")
			link1 := ciLink(t, db, g1, sender)
			link2 := ciLink(t, db, g2, sender)

			var err error
			if soft {
				err = repo.SoftDelete(ctx, sender, uuid.New().String(), "hmac:"+uuid.New().String())
			} else {
				err = repo.Delete(ctx, sender, "hmac:"+uuid.New().String())
			}
			if err != nil {
				t.Fatalf("delete: %v", err)
			}
			for _, id := range []string{inv1, inv2} {
				ciWantStatus(t, db, id, "cancelled")
				var by sql.NullString
				if err := db.QueryRowContext(ctx, "SELECT invited_by FROM group_invitations WHERE id = ?", id).Scan(&by); err != nil {
					t.Fatal(err)
				}
				if by.Valid {
					t.Errorf("invitation %s: invited_by = %q, want NULL", id, by.String)
				}
			}
			if ciLinkExists(t, db, link1) || ciLinkExists(t, db, link2) {
				t.Error("links should be deleted")
			}
		})
	}
}

func TestSenderChecks(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	x := govUser(t, db, "x", "")
	banned := govUser(t, db, "banned", "")
	left := govUser(t, db, "left", "")
	plain := govUser(t, db, "plain", "")
	bannedSuper := govUser(t, db, "bsuper", ", is_superuser")
	govMember(t, db, g, banned, true)
	govMember(t, db, g, plain, false)
	for _, u := range []string{banned, bannedSuper} {
		if _, err := db.ExecContext(ctx, "INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)", uuid.New().String(), g, u); err != nil {
			t.Fatal(err)
		}
	}

	for name, sender := range map[string]string{"banned": banned, "left": left, "banned superuser": bannedSuper} {
		if _, err := repo.CreateInvitation(ctx, g, x, sender); !errors.Is(err, ErrInviterLeft) {
			t.Errorf("%s invitation: %v, want ErrInviterLeft", name, err)
		}
		if _, err := repo.CreateInviteLink(ctx, g, sender, &modelsLinkReq); !errors.Is(err, ErrInviterLeft) {
			t.Errorf("%s link: %v, want ErrInviterLeft", name, err)
		}
	}
	if _, err := repo.CreateInviteLink(ctx, g, plain, &modelsLinkReq); !errors.Is(err, ErrInviterLeft) {
		t.Errorf("non-admin link: %v, want ErrInviterLeft", err)
	}
	if _, err := repo.CreateInvitation(ctx, g, x, plain); err != nil {
		t.Errorf("member invitation: %v", err)
	}
}

func TestBanRacingCreate(t *testing.T) {
	for _, kind := range []string{"invitation", "link"} {
		t.Run(kind, func(t *testing.T) {
			db := testDB(t)
			ctx := context.Background()
			repo := NewGroupRepository(db)
			g := govGroup(t, db)
			sender := govUser(t, db, "s", "")
			x := govUser(t, db, "x", "")
			govMember(t, db, g, sender, true)

			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if err := LockGroupsTx(ctx, tx, g); err != nil {
				t.Fatal(err)
			}
			if err := repo.BlockAndRemoveMemberTx(ctx, tx, g, sender, nil, nil); err != nil {
				t.Fatalf("ban: %v", err)
			}

			db2, threadID := ciSecondHandle(t)
			repo2 := NewGroupRepository(db2)
			errCh := make(chan error, 1)
			done := make(chan struct{})
			go func() {
				var err error
				if kind == "invitation" {
					_, err = repo2.CreateInvitation(ctx, g, x, sender)
				} else {
					_, err = repo2.CreateInviteLink(ctx, g, sender, &modelsLinkReq)
				}
				close(done)
				errCh <- err
			}()
			ciWaitLockWait(t, db, threadID, done)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-errCh; !errors.Is(err, ErrInviterLeft) {
				t.Fatalf("create after ban: %v, want ErrInviterLeft", err)
			}
			table := "group_invitations"
			if kind == "link" {
				table = "group_invite_links"
			}
			if n := txCount(t, db, "SELECT COUNT(*) FROM "+table+" WHERE group_id = ?", g); n != 0 {
				t.Errorf("%s rows = %d, want 0", table, n)
			}
		})
	}
}

func TestDeclineRacingCancel(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	g := govGroup(t, db)
	sender := govUser(t, db, "s", "")
	x := govUser(t, db, "x", "")
	inv := ciInvitation(t, db, g, x, sender, "pending")

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "UPDATE group_invitations SET status = 'cancelled' WHERE id = ?", inv); err != nil {
		t.Fatal(err)
	}

	db2, threadID := ciSecondHandle(t)
	repo2 := NewGroupRepository(db2)
	errCh := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		_, err := repo2.DeclineInvitation(ctx, inv, x)
		close(done)
		errCh <- err
	}()
	ciWaitLockWait(t, db, threadID, done)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-errCh; !errors.Is(err, ErrInvitationNotFound) {
		t.Fatalf("decline: %v, want ErrInvitationNotFound", err)
	}
	ciWantStatus(t, db, inv, "cancelled")
}

func TestMissingGroupOrUserLocks(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	u := govUser(t, db, "u", "")
	missing := uuid.New().String()

	if err := repo.UnblockUser(ctx, missing, u); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("UnblockUser: %v, want ErrGroupNotFound", err)
	}
	if err := repo.RemoveMember(ctx, missing, u); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("RemoveMember group: %v, want ErrGroupNotFound", err)
	}
	if err := repo.RemoveMember(ctx, g, missing); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("RemoveMember user: %v, want ErrUserNotFound", err)
	}
	if err := repo.BlockAndRemoveMember(ctx, g, missing, nil, nil); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("BlockAndRemoveMember: %v, want ErrUserNotFound", err)
	}
}
