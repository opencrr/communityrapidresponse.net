package database

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

type propClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *propClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *propClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type propEnv struct {
	db    *DB
	repo  *ProposalRepository
	clock *propClock
	group string
	admin []string
}

// newPropEnv creates an active group with n admins, ordered as returned.
func newPropEnv(t *testing.T, n int) *propEnv {
	t.Helper()
	db := testDB(t)
	e := &propEnv{db: db, clock: &propClock{t: time.Now().UTC().Truncate(time.Second)}}
	e.repo = NewProposalRepository(db, NewUserRepository(db), NewGroupHistoryRepository(db), NewAuditRepository(db))
	e.repo.now = e.clock.Now
	e.group = govGroup(t, db)
	if _, err := db.ExecContext(context.Background(), "UPDATE `groups` SET status = 'active' WHERE id = ?", e.group); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		id := govUser(t, db, "admin", "")
		govMember(t, db, e.group, id, true)
		e.admin = append(e.admin, id)
	}
	return e
}

func (e *propEnv) ban(t *testing.T) (banID, userID string) {
	t.Helper()
	userID = govUser(t, e.db, "banned", "")
	banID = uuid.New().String()
	if _, err := e.db.ExecContext(context.Background(),
		"INSERT INTO group_blocked_users (id, group_id, user_id, blocked_by) VALUES (?, ?, ?, ?)",
		banID, e.group, userID, e.admin[0]); err != nil {
		t.Fatal(err)
	}
	return banID, userID
}

func (e *propEnv) propose(by, banID string) (*models.GroupProposal, error) {
	return e.repo.Create(context.Background(), CreateInput{
		GroupID: e.group, Action: unbanActionName, TargetID: banID, Reason: "please", ProposerID: by,
	}, nil)
}

func (e *propEnv) vote(by, proposalID string, approve bool) (*models.GroupProposal, error) {
	return e.repo.Vote(context.Background(), VoteInput{
		GroupID: e.group, ProposalID: proposalID, VoterID: by, Approve: approve, Round: 1,
	}, nil)
}

func (e *propEnv) status(t *testing.T, id string) (status string, reason sql.NullString) {
	t.Helper()
	if err := e.db.QueryRowContext(context.Background(),
		"SELECT status, status_reason FROM group_proposals WHERE id = ?", id).Scan(&status, &reason); err != nil {
		t.Fatal(err)
	}
	return status, reason
}

func (e *propEnv) banExists(t *testing.T, banID string) bool {
	t.Helper()
	var n int
	if err := e.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM group_blocked_users WHERE id = ?", banID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func TestProposal_UnbanPassesAndScrubs(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		t.Fatalf("status = %s", st)
	}
	if e.banExists(t, banID) {
		t.Fatal("ban still exists")
	}
	var reason, payload, expected, fp, openKey, loss sql.NullString
	if err := e.db.QueryRowContext(context.Background(),
		"SELECT reason, payload, expected_value, target_fingerprint, open_key, predicted_loss_chat_ids FROM group_proposals WHERE id = ?",
		p.ID).Scan(&reason, &payload, &expected, &fp, &openKey, &loss); err != nil {
		t.Fatal(err)
	}
	for _, v := range []sql.NullString{reason, payload, expected, fp, openKey, loss} {
		if v.Valid {
			t.Fatalf("closed proposal kept a field: %+v", v)
		}
	}
	var n int
	_ = e.db.QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND details LIKE '%please%'", p.ID).Scan(&n)
	if n != 0 {
		t.Fatal("audit row holds the reason text")
	}
}

func TestProposal_Thresholds(t *testing.T) {
	for _, tc := range []struct{ admins, needed int }{{4, 3}, {2, 2}} {
		e := newPropEnv(t, tc.admins)
		banID, _ := e.ban(t)
		p, err := e.propose(e.admin[0], banID)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i < tc.needed; i++ {
			if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
				t.Fatalf("%d admins: closed after %d approvals", tc.admins, i)
			}
			if _, err := e.vote(e.admin[i], p.ID, true); err != nil {
				t.Fatal(err)
			}
		}
		if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
			t.Fatalf("%d admins: status = %s after %d approvals", tc.admins, st, tc.needed)
		}
	}
}

func TestProposal_RejectionFailsOnlyWhenUnwinnable(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, false); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s after one rejection", st)
	}
	// admin[0] approved at creation; changing to reject leaves 3-2 < 2.
	if _, err := e.vote(e.admin[2], p.ID, false); err != nil {
		t.Fatal(err)
	}
	st, reason := e.status(t, p.ID)
	if st != models.GroupProposalFailed || reason.String != models.GroupProposalReasonRejected {
		t.Fatalf("status = %s/%s", st, reason.String)
	}
}

func TestProposal_ReevaluationNeverPasses(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(context.Background(),
		"UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", e.group, e.admin[3]); err != nil {
		t.Fatal(err)
	}
	err = e.db.TransactionWithRetry(context.Background(), func(tx *sql.Tx) error {
		if err := LockGroupsTx(context.Background(), tx, e.group); err != nil {
			return err
		}
		ids, err := e.repo.LockOpenProposalsTx(context.Background(), tx, e.group)
		if err != nil {
			return err
		}
		if err := LockUsersTx(context.Background(), tx, e.admin...); err != nil {
			return err
		}
		return e.repo.ReevaluateGroupTx(context.Background(), tx, e.group, ids)
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s, want open", st)
	}
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		t.Fatalf("status = %s, want passed after reaffirmation", st)
	}
}

func TestProposal_ProvisionalGroupRefused(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	if _, err := e.db.ExecContext(context.Background(), "UPDATE `groups` SET status = 'provisional' WHERE id = ?", e.group); err != nil {
		t.Fatal(err)
	}
	if _, err := e.propose(e.admin[0], banID); !errors.Is(err, ErrGroupNotActive) {
		t.Fatalf("err = %v", err)
	}
}

func TestProposal_DuplicateAndExpiredReplacement(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	first, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.propose(e.admin[1], banID)
	var exists *ProposalExistsError
	if !errors.As(err, &exists) || exists.ID != first.ID {
		t.Fatalf("err = %v", err)
	}
	e.clock.Add(8 * 24 * time.Hour)
	second, err := e.propose(e.admin[1], banID)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, first.ID); st != models.GroupProposalExpired {
		t.Fatalf("first status = %s", st)
	}
	if second.ID == first.ID {
		t.Fatal("expected a new proposal")
	}
}

func TestProposal_OpenLimit(t *testing.T) {
	e := newPropEnv(t, 3)
	for i := 0; i < proposalOpenLimit; i++ {
		banID, _ := e.ban(t)
		if _, err := e.propose(e.admin[0], banID); err != nil {
			t.Fatalf("proposal %d: %v", i, err)
		}
	}
	banID, _ := e.ban(t)
	if _, err := e.propose(e.admin[0], banID); !errors.Is(err, ErrOpenProposalLimit) {
		t.Fatalf("err = %v", err)
	}
	// Past expires_at but not yet closed: no longer counts.
	e.clock.Add(8 * 24 * time.Hour)
	if _, err := e.propose(e.admin[0], banID); err != nil {
		t.Fatalf("after expiry: %v", err)
	}
}

func TestProposal_RepeatLimit(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.repo.Cancel(context.Background(), e.group, p.ID, e.admin[0]); err != nil {
		t.Fatal(err)
	}
	var limited *RepeatLimitedError
	if _, err := e.propose(e.admin[0], banID); !errors.As(err, &limited) {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.propose(e.admin[1], banID); err != nil {
		t.Fatalf("another admin: %v", err)
	}
	if err := e.repo.Cancel(context.Background(), e.group, mustOpenID(t, e, banID), e.admin[1]); err != nil {
		t.Fatal(err)
	}
	e.clock.Add(7*24*time.Hour + time.Second)
	if _, err := e.propose(e.admin[0], banID); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

func mustOpenID(t *testing.T, e *propEnv, banID string) string {
	t.Helper()
	var id string
	if err := e.db.QueryRowContext(context.Background(),
		"SELECT id FROM group_proposals WHERE group_id = ? AND target_id = ? AND status = 'open'", e.group, banID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestProposal_CancelRules(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.repo.Cancel(context.Background(), e.group, p.ID, e.admin[1]); !errors.Is(err, ErrNotProposer) {
		t.Fatalf("err = %v", err)
	}
	if err := e.repo.Cancel(context.Background(), e.group, p.ID, e.admin[0]); err != nil {
		t.Fatal(err)
	}
	st, reason := e.status(t, p.ID)
	if st != models.GroupProposalCancelled || reason.String != models.GroupProposalReasonCancelledByProposer {
		t.Fatalf("status = %s/%s", st, reason.String)
	}
}

func TestProposal_VoteAfterExpiryCommitsExpiry(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Add(8 * 24 * time.Hour)
	if _, err := e.vote(e.admin[1], p.ID, true); !errors.Is(err, ErrProposalClosed) {
		t.Fatalf("err = %v", err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalExpired {
		t.Fatalf("status = %s", st)
	}
}

func TestProposal_ExpireJobAndPurge(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Add(8 * 24 * time.Hour)
	if n, err := e.repo.ExpireProposals(context.Background()); err != nil || n < 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalExpired {
		t.Fatalf("status = %s", st)
	}
	e.clock.Add(366 * 24 * time.Hour)
	if _, err := e.repo.PurgeClosedOlderThan(context.Background(), 365*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = e.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM group_proposals WHERE id = ?", p.ID).Scan(&n)
	if n != 0 {
		t.Fatal("closed proposal was not purged")
	}
}

func TestProposal_NotifiesOtherAdmins(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.db.QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", "proposal_vote:"+p.ID+":1").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("notices = %d, want 2", n)
	}
}

func TestProposal_ReopenContentChangedRounds(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, false); err != nil {
		t.Fatal(err)
	}
	err = e.db.TransactionWithRetry(context.Background(), func(tx *sql.Tx) error {
		ctx := context.Background()
		if err := LockGroupsTx(ctx, tx, e.group); err != nil {
			return err
		}
		if _, err := loadProposal(ctx, tx, p.ID, true); err != nil {
			return err
		}
		if err := LockUsersTx(ctx, tx, e.admin...); err != nil {
			return err
		}
		return e.repo.ReopenTx(ctx, tx, p.ID, ReopenContentChanged)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[2], p.ID, true); !errors.Is(err, ErrRoundMismatch) {
		t.Fatalf("err = %v", err)
	}
	var approvals, rejections int
	_ = e.db.QueryRowContext(context.Background(),
		"SELECT COALESCE(SUM(approve),0), COALESCE(SUM(NOT approve),0) FROM group_proposal_votes WHERE proposal_id = ?", p.ID).Scan(&approvals, &rejections)
	if approvals != 0 || rejections != 1 {
		t.Fatalf("approvals=%d rejections=%d", approvals, rejections)
	}
}

type stubLoss struct{ ids []string }

func (s *stubLoss) PredictLossTx(context.Context, *sql.Tx, *models.GroupProposal) ([]string, error) {
	return s.ids, nil
}
func (s *stubLoss) PredictLoss(context.Context, *models.GroupProposal) ([]string, error) {
	return s.ids, nil
}

func TestProposal_LossWarningRefusesUnacknowledgedApproval(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	e.repo.SetLostKeyCalculator(&stubLoss{ids: []string{"chat-a"}})
	_, err := e.propose(e.admin[0], banID)
	var warn *LossWarningChangedError
	if !errors.As(err, &warn) || len(warn.Predicted) != 1 {
		t.Fatalf("err = %v", err)
	}
	p, err := e.repo.Create(context.Background(), CreateInput{
		GroupID: e.group, Action: unbanActionName, TargetID: banID, ProposerID: e.admin[0], AcknowledgedLoss: []string{"chat-a"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, true); !errors.As(err, &warn) {
		t.Fatalf("err = %v", err)
	}
}

type stubFreeze struct{ frozen bool }

func (s *stubFreeze) IsFrozenTx(context.Context, *sql.Tx, string) (bool, error) { return s.frozen, nil }
func (s *stubFreeze) IsFrozen(context.Context, string) (bool, error)            { return s.frozen, nil }

func TestProposal_NothingPassesWhileFrozen(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	fz := &stubFreeze{}
	e.repo.SetGroupFreezeChecker(fz)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	fz.frozen = true
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s while frozen", st)
	}
	fz.frozen = false
	// admin[1]'s approval was given while frozen and does not count; reaffirming does.
	if _, err := e.vote(e.admin[2], p.ID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		// admin[0] (not frozen) + admin[2] reach the threshold of 2.
		t.Fatalf("status = %s", st)
	}
}

func TestProposal_LockSetChangeRetriesThenBusy(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	attempts := 0
	e.repo.afterLookup = func(attempt int) {
		attempts++
		if attempt == 1 {
			_, _ = e.db.ExecContext(context.Background(),
				"UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", e.group, e.admin[3])
		}
	}
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}

	// A set that changes on every attempt ends in ErrBusy.
	banID2, _ := e.ban(t)
	p2, err := e.propose(e.admin[0], banID2)
	if err != nil {
		t.Fatal(err)
	}
	flip := true
	e.repo.afterLookup = func(int) {
		_, _ = e.db.ExecContext(context.Background(),
			"UPDATE group_members SET is_admin = ? WHERE group_id = ? AND user_id = ?", flip, e.group, e.admin[3])
		flip = !flip
	}
	if _, err := e.vote(e.admin[1], p2.ID, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v", err)
	}
}

func TestProposal_ViewerReads(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, bannedUser := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	views, err := e.repo.ListForViewer(context.Background(), e.group, e.admin[1], false, 10)
	if err != nil || len(views) != 1 || views[0].Threshold != 2 || views[0].Approvals != 1 {
		t.Fatalf("views=%+v err=%v", views, err)
	}
	if views[0].SubjectName == deletedAccountName {
		t.Fatal("subject should show the username")
	}
	// A banned user that is soft-deleted reads as a deleted account.
	if _, err := e.db.ExecContext(context.Background(), "UPDATE users SET deleted_at = NOW() WHERE id = ?", bannedUser); err != nil {
		t.Fatal(err)
	}
	v, err := e.repo.GetForViewer(context.Background(), e.group, p.ID, e.admin[1])
	if err != nil || v.SubjectName != deletedAccountName {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	e.clock.Add(8 * 24 * time.Hour)
	if views, _ = e.repo.ListForViewer(context.Background(), e.group, e.admin[1], false, 10); len(views) != 0 {
		t.Fatal("expired proposal listed as open")
	}
	closed, err := e.repo.ListForViewer(context.Background(), e.group, e.admin[1], true, 10)
	if err != nil || len(closed) != 1 || closed[0].Proposal.Status != models.GroupProposalExpired {
		t.Fatalf("closed=%+v err=%v", closed, err)
	}
}

func TestProposal_SoftDeleteNullsReferences(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, false); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range softDeleteClearStmts {
		if stmt == "DELETE FROM group_proposal_votes WHERE admin_user_id = ?" {
			if _, err := e.db.ExecContext(context.Background(), stmt, e.admin[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, stmt := range softDeleteNullStmts {
		if len(stmt) > 25 && stmt[:25] == "UPDATE group_proposals SE" {
			if _, err := e.db.ExecContext(context.Background(), stmt, e.admin[0]); err != nil {
				t.Fatal(err)
			}
		}
	}
	var proposedBy sql.NullString
	var votes int
	_ = e.db.QueryRowContext(context.Background(), "SELECT proposed_by FROM group_proposals WHERE id = ?", p.ID).Scan(&proposedBy)
	_ = e.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ? AND admin_user_id = ?", p.ID, e.admin[1]).Scan(&votes)
	if proposedBy.Valid || votes != 0 {
		t.Fatalf("proposedBy=%v votes=%d", proposedBy, votes)
	}
}
