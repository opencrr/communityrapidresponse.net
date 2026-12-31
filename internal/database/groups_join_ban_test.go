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

func jbBan(t *testing.T, db *DB, groupID, userID string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)",
		uuid.New().String(), groupID, userID); err != nil {
		t.Fatalf("insert ban: %v", err)
	}
}

func jbIsMember(t *testing.T, db *DB, groupID, userID string) bool {
	t.Helper()
	return txCount(t, db, "SELECT COUNT(*) FROM group_members WHERE group_id = ? AND user_id = ?", groupID, userID) == 1
}

// jbHoldGroupLock opens a transaction holding the group lock and returns it.
func jbHoldGroupLock(t *testing.T, db *DB, groupID string) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if err := LockGroupsTx(context.Background(), tx, groupID); err != nil {
		t.Fatalf("lock group: %v", err)
	}
	return tx
}

type jbJoin func(ctx context.Context, repo *GroupRepository) error

// jbRace runs join on a second handle while hold's transaction holds the group lock, waits for the
// join to block, runs release, and returns the join's error.
func jbRace(t *testing.T, poll *DB, join jbJoin, release func()) error {
	t.Helper()
	db2, threadID := ciSecondHandle(t)
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		done <- join(context.Background(), NewGroupRepository(db2))
		close(finished)
	}()
	ciWaitLockWait(t, poll, threadID, finished)
	release()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("join never returned")
		return nil
	}
}

func jbLinkJoin(token, userID string) jbJoin {
	return func(ctx context.Context, repo *GroupRepository) error {
		_, err := repo.JoinViaInviteLink(ctx, token, userID)
		return err
	}
}

func jbAcceptJoin(invitationID, userID string) jbJoin {
	return func(ctx context.Context, repo *GroupRepository) error {
		_, err := repo.AcceptInvitation(ctx, invitationID, userID)
		return err
	}
}

func TestJoinBanRacesJoin(t *testing.T) {
	db := testDB(t)
	for _, path := range []string{"link", "invitation"} {
		t.Run(path, func(t *testing.T) {
			g := govGroup(t, db)
			creator := govUser(t, db, "jc", "")
			u := govUser(t, db, "ju", "")
			govMember(t, db, g, creator, true)
			var join jbJoin
			if path == "link" {
				id := ciLink(t, db, g, creator)
				var token string
				if err := db.QueryRowContext(context.Background(), "SELECT token FROM group_invite_links WHERE id = ?", id).Scan(&token); err != nil {
					t.Fatal(err)
				}
				join = jbLinkJoin(token, u)
			} else {
				join = jbAcceptJoin(ciInvitation(t, db, g, u, creator, "pending"), u)
			}
			tx := jbHoldGroupLock(t, db, g)
			if _, err := tx.ExecContext(context.Background(),
				"INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)", uuid.New().String(), g, u); err != nil {
				t.Fatal(err)
			}
			err := jbRace(t, db, join, func() {
				if err := tx.Commit(); err != nil {
					t.Errorf("commit: %v", err)
				}
			})
			if !errors.Is(err, ErrUserBlockedFromGroup) {
				t.Fatalf("join = %v, want ErrUserBlockedFromGroup", err)
			}
			if jbIsMember(t, db, g, u) {
				t.Error("banned user became a member")
			}
		})
	}
}

func TestJoinRevokedLinkMidJoin(t *testing.T) {
	db := testDB(t)
	g := govGroup(t, db)
	creator := govUser(t, db, "rc", "")
	u := govUser(t, db, "ru", "")
	govMember(t, db, g, creator, true)
	linkID := ciLink(t, db, g, creator)
	var token string
	if err := db.QueryRowContext(context.Background(), "SELECT token FROM group_invite_links WHERE id = ?", linkID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	tx := jbHoldGroupLock(t, db, g)
	err := jbRace(t, db, jbLinkJoin(token, u), func() {
		if _, err := tx.ExecContext(context.Background(), "DELETE FROM group_invite_links WHERE id = ?", linkID); err != nil {
			t.Errorf("delete link: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Errorf("commit: %v", err)
		}
	})
	if !errors.Is(err, ErrInviteLinkNotFound) {
		t.Fatalf("join = %v, want ErrInviteLinkNotFound", err)
	}
	if jbIsMember(t, db, g, u) {
		t.Error("user joined through a revoked link")
	}
}

func TestJoinGroupDeletedMidJoin(t *testing.T) {
	db := testDB(t)
	for _, path := range []string{"link", "invitation"} {
		t.Run(path, func(t *testing.T) {
			g := govGroup(t, db)
			creator := govUser(t, db, "dc", "")
			u := govUser(t, db, "du", "")
			govMember(t, db, g, creator, true)
			var join jbJoin
			want := ErrInvitationNotFound
			if path == "link" {
				id := ciLink(t, db, g, creator)
				var token string
				if err := db.QueryRowContext(context.Background(), "SELECT token FROM group_invite_links WHERE id = ?", id).Scan(&token); err != nil {
					t.Fatal(err)
				}
				join = jbLinkJoin(token, u)
				want = ErrGroupNotFound
			} else {
				join = jbAcceptJoin(ciInvitation(t, db, g, u, creator, "pending"), u)
			}
			tx := jbHoldGroupLock(t, db, g)
			if _, err := tx.ExecContext(context.Background(), "DELETE FROM `groups` WHERE id = ?", g); err != nil {
				t.Fatal(err)
			}
			err := jbRace(t, db, join, func() {
				if err := tx.Commit(); err != nil {
					t.Errorf("commit: %v", err)
				}
			})
			if !errors.Is(err, want) {
				t.Fatalf("join = %v, want %v", err, want)
			}
		})
	}
}

func TestJoinBannedAfterLeaving(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	creator := govUser(t, db, "bc", "")
	u := govUser(t, db, "bu", "")
	govMember(t, db, g, creator, true)
	govMember(t, db, g, u, false)
	if err := repo.RemoveMember(ctx, g, u); err != nil {
		t.Fatalf("RemoveMember: %v", err)
	}
	jbBan(t, db, g, u)

	linkID := ciLink(t, db, g, creator)
	var token string
	if err := db.QueryRowContext(ctx, "SELECT token FROM group_invite_links WHERE id = ?", linkID).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.JoinViaInviteLink(ctx, token, u); !errors.Is(err, ErrUserBlockedFromGroup) {
		t.Errorf("link join = %v, want ErrUserBlockedFromGroup", err)
	}
	inv := ciInvitation(t, db, g, u, creator, "pending")
	if _, err := repo.AcceptInvitation(ctx, inv, u); !errors.Is(err, ErrUserBlockedFromGroup) {
		t.Errorf("accept = %v, want ErrUserBlockedFromGroup", err)
	}
	if jbIsMember(t, db, g, u) {
		t.Error("banned user is a member")
	}
}

// A ban through BlockAndRemoveMember also cancels the person's pending invitations; accepting
// one is then not found rather than blocked.
func TestAcceptInvitationCancelledByBan(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	creator := govUser(t, db, "cb", "")
	u := govUser(t, db, "cu", "")
	govMember(t, db, g, creator, true)
	inv := ciInvitation(t, db, g, u, creator, "pending")
	if err := repo.BlockAndRemoveMember(ctx, g, u, &creator, nil); err != nil {
		t.Fatalf("BlockAndRemoveMember: %v", err)
	}
	var status string
	if err := db.QueryRowContext(ctx, "SELECT status FROM group_invitations WHERE id = ?", inv).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != string(models.InvitationStatusCancelled) {
		t.Fatalf("invitation status = %s, want cancelled", status)
	}
	if _, err := repo.AcceptInvitation(ctx, inv, u); !errors.Is(err, ErrInvitationNotFound) {
		t.Errorf("accept = %v, want ErrInvitationNotFound", err)
	}
	if jbIsMember(t, db, g, u) {
		t.Error("banned user is a member")
	}
}

// A ban from before bans cancelled invitations can leave a pending invitation behind. Once it
// expires, accepting it is expired rather than blocked.
func TestAcceptInvitationExpiredWithLegacyBan(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	creator := govUser(t, db, "eb", "")
	u := govUser(t, db, "eu", "")
	govMember(t, db, g, creator, true)
	inv := ciInvitation(t, db, g, u, creator, "pending")
	jbBan(t, db, g, u)
	if _, err := db.ExecContext(ctx, "UPDATE group_invitations SET expires_at = DATE_SUB(NOW(), INTERVAL 1 DAY) WHERE id = ?", inv); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AcceptInvitation(ctx, inv, u); !errors.Is(err, ErrInvitationExpired) {
		t.Errorf("accept = %v, want ErrInvitationExpired", err)
	}
	if jbIsMember(t, db, g, u) {
		t.Error("banned user is a member")
	}
}

func TestJoinViaInviteLinkBehaviour(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	creator := govUser(t, db, "lc", "")
	govMember(t, db, g, creator, true)
	one := 1
	req := &models.CreateInviteLinkRequest{MaxUses: &one}
	link, err := repo.CreateInviteLink(ctx, g, creator, req)
	if err != nil {
		t.Fatalf("CreateInviteLink: %v", err)
	}
	u1 := govUser(t, db, "l1", "")
	u2 := govUser(t, db, "l2", "")

	got, err := repo.JoinViaInviteLink(ctx, link.Token, u1)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	if got.UseCount != 1 || !jbIsMember(t, db, g, u1) {
		t.Errorf("use_count=%d member=%v, want 1 true", got.UseCount, jbIsMember(t, db, g, u1))
	}
	if _, err := repo.JoinViaInviteLink(ctx, link.Token, u2); !errors.Is(err, ErrInviteLinkExhausted) {
		t.Errorf("exhausted join = %v", err)
	}
	if _, err := repo.JoinViaInviteLink(ctx, "no-such-token", u2); !errors.Is(err, ErrInviteLinkNotFound) {
		t.Errorf("unknown token = %v", err)
	}

	link2, err := repo.CreateInviteLink(ctx, g, creator, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.JoinViaInviteLink(ctx, link2.Token, u1); !errors.Is(err, ErrGroupAlreadyMember) {
		t.Errorf("already member = %v", err)
	}
	if n := txCount(t, db, "SELECT use_count FROM group_invite_links WHERE id = ?", link2.ID); n != 0 {
		t.Errorf("use_count after failed join = %d", n)
	}
	if _, err := db.ExecContext(ctx, "UPDATE group_invite_links SET expires_at = DATE_SUB(NOW(), INTERVAL 1 DAY) WHERE id = ?", link2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.JoinViaInviteLink(ctx, link2.Token, u2); !errors.Is(err, ErrInviteLinkExpired) {
		t.Errorf("expired join = %v", err)
	}

	// Founding flag: a provisional group's joiner is a founding member.
	if _, err := db.ExecContext(ctx, "UPDATE `groups` SET status = 'provisional' WHERE id = ?", g); err != nil {
		t.Fatal(err)
	}
	link3, err := repo.CreateInviteLink(ctx, g, creator, &models.CreateInviteLinkRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.JoinViaInviteLink(ctx, link3.Token, u2); err != nil {
		t.Fatalf("join provisional: %v", err)
	}
	if m, err := repo.GetMember(ctx, g, u2); err != nil || m == nil || !m.IsFoundingMember {
		t.Errorf("provisional joiner = %+v, %v; want founding", m, err)
	}
}

func TestAcceptInvitationBehaviour(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	g := govGroup(t, db)
	creator := govUser(t, db, "ac", "")
	left := govUser(t, db, "al", "")
	u := govUser(t, db, "au", "")
	other := govUser(t, db, "ao", "")
	govMember(t, db, g, creator, true)

	inv := ciInvitation(t, db, g, u, creator, "pending")
	if _, err := repo.AcceptInvitation(ctx, inv, other); !errors.Is(err, ErrInvitationNotFound) {
		t.Errorf("other user accept = %v", err)
	}
	if _, err := repo.AcceptInvitation(ctx, uuid.New().String(), u); !errors.Is(err, ErrInvitationNotFound) {
		t.Errorf("unknown accept = %v", err)
	}
	got, err := repo.AcceptInvitation(ctx, inv, u)
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	if got.Status != models.InvitationStatusAccepted || !jbIsMember(t, db, g, u) {
		t.Errorf("status=%s member=%v", got.Status, jbIsMember(t, db, g, u))
	}
	if _, err := repo.AcceptInvitation(ctx, inv, u); !errors.Is(err, ErrInvitationNotFound) {
		t.Errorf("second accept = %v", err)
	}

	cancelled := ciInvitation(t, db, g, other, creator, "cancelled")
	if _, err := repo.AcceptInvitation(ctx, cancelled, other); !errors.Is(err, ErrInvitationNotFound) {
		t.Errorf("cancelled accept = %v", err)
	}

	fromLeft := ciInvitation(t, db, g, other, left, "pending")
	if _, err := repo.AcceptInvitation(ctx, fromLeft, other); !errors.Is(err, ErrInviterLeft) {
		t.Errorf("inviter left accept = %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE group_invitations SET status = 'cancelled' WHERE id = ?", fromLeft); err != nil {
		t.Fatal(err)
	}

	expired := ciInvitation(t, db, g, other, creator, "pending")
	if _, err := db.ExecContext(ctx, "UPDATE group_invitations SET expires_at = DATE_SUB(NOW(), INTERVAL 1 DAY) WHERE id = ?", expired); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AcceptInvitation(ctx, expired, other); !errors.Is(err, ErrInvitationExpired) {
		t.Errorf("expired accept = %v", err)
	}
}

func TestRestrictedReadsExcludeBannedMembers(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo := NewGroupRepository(db)
	connRepo := NewConnectionRepository(db)

	g := govGroup(t, db)
	u := govUser(t, db, "rr", "")
	regionID := createGroupTestRegion(t, db, "Restricted Reads Region "+uuid.New().String()[:8])
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM user_regions WHERE region_id = ?", regionID)
		_, _ = db.ExecContext(ctx, "DELETE FROM group_regions WHERE region_id = ?", regionID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", regionID)
	})
	if _, err := db.ExecContext(ctx, "INSERT INTO group_regions (id, group_id, region_id) VALUES (?, ?, ?)", uuid.New().String(), g, regionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO user_regions (id, user_id, region_id, verification_status, verified_at) VALUES (?, ?, ?, 'verified', NOW())",
		uuid.New().String(), u, regionID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE users SET postcard_verified = TRUE WHERE id = ?", u); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		"INSERT INTO group_members (id, group_id, user_id, is_admin, trust_level) VALUES (?, ?, ?, TRUE, 'trusted')",
		uuid.New().String(), g, u); err != nil {
		t.Fatal(err)
	}
	connID := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "rr "+connID[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID) })
	if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, g); err != nil {
		t.Fatal(err)
	}

	// A real group-owned Resident chat whose secret u holds.
	_, secret := accessChat(t, db, g, models.AccessTierResident, u, u)

	check := func(t *testing.T, want bool) {
		t.Helper()
		bools := map[string]func() (bool, error){
			"IsUserMember": func() (bool, error) { return repo.IsUserMember(ctx, g, u) },
			"IsUserAdmin":  func() (bool, error) { return repo.IsUserAdmin(ctx, g, u) },
			"GetMember": func() (bool, error) {
				m, err := repo.GetMember(ctx, g, u)
				return m != nil, err
			},
			"IsUserInConnection": func() (bool, error) { return connRepo.IsUserInConnection(ctx, u, connID) },
		}
		for name, fn := range bools {
			got, err := fn()
			if err != nil || got != want {
				t.Errorf("%s = %v, %v; want %v", name, got, err, want)
			}
		}
		facts, err := repo.AccessFacts(ctx, g, u)
		if err != nil {
			t.Fatal(err)
		}
		for _, tier := range []models.AccessTier{models.AccessTierResident, models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly} {
			if got := facts.Meets(tier); got != want {
				t.Errorf("AccessFacts.Meets(%s) = %v, want %v", tier, got, want)
			}
			frag, err := AccessPredicateSQL(tier, "?", "?")
			if err != nil {
				t.Fatal(err)
			}
			var n int
			// #nosec G202 -- test-only; the fragment is a constant
			if err := db.QueryRowContext(ctx, "SELECT "+frag, g, u).Scan(&n); err != nil {
				t.Fatalf("AccessPredicateSQL(%s): %v", tier, err)
			}
			if (n == 1) != want {
				t.Errorf("AccessPredicateSQL(%s) = %v, want %v", tier, n == 1, want)
			}
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		txFacts, err := repo.AccessFactsTx(ctx, tx, g, u)
		_ = tx.Rollback()
		if err != nil {
			t.Fatal(err)
		}
		for _, tier := range []models.AccessTier{models.AccessTierResident, models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly} {
			if got := txFacts.Meets(tier); got != want {
				t.Errorf("AccessFactsTx.Meets(%s) = %v, want %v", tier, got, want)
			}
		}
		var holds int
		// #nosec G202 -- test-only; the fragment is a constant
		q := "SELECT COUNT(*) FROM encrypted_secrets es INNER JOIN users pu ON pu.id = ? WHERE es.id = ? AND " + SecretRecipientSQL("es.id", "pu.id")
		if err := db.QueryRowContext(ctx, q, u, secret.ID).Scan(&holds); err != nil {
			t.Fatalf("SecretRecipientSQL: %v", err)
		}
		if (holds == 1) != want {
			t.Errorf("SecretRecipientSQL for the Resident secret = %v, want %v", holds == 1, want)
		}
		for _, level := range []string{string(models.ConnectionAccessLevelAdminOnly), string(models.ConnectionAccessLevelAllMembers)} {
			frag, err := ConnectionAudienceSQL(level, "?", "?")
			if err != nil {
				t.Fatal(err)
			}
			var n int
			// #nosec G202 -- test-only; the fragment is a constant
			if err := db.QueryRowContext(ctx, "SELECT "+frag, connID, u).Scan(&n); err != nil {
				t.Fatalf("ConnectionAudienceSQL(%s): %v", level, err)
			}
			if (n == 1) != want {
				t.Errorf("ConnectionAudienceSQL(%s) = %v, want %v", level, n == 1, want)
			}
		}
	}

	t.Run("not banned", func(t *testing.T) { check(t, true) })
	jbBan(t, db, g, u)
	t.Run("banned", func(t *testing.T) { check(t, false) })
}
