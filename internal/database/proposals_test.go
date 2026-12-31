package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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
	e.repo.clock = e.clock.Now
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

// testAction is a configurable ProposalAction for cases the unban action cannot show.
type testAction struct {
	name       string
	opts       ActionOptions
	targetUser *string
	subject    *string
	outcome    string // status Execute returns; "" means passed
	execAfter  *time.Time
	recheck    string
	execErr    error

	mu      sync.Mutex
	execCnt int
}

func (a *testAction) Name() string       { return a.name }
func (a *testAction) TargetType() string { return "test" }
func (a *testAction) Options() ActionOptions {
	return a.opts
}
func (a *testAction) LookupUsers(context.Context, string, string) ([]string, error) {
	var ids []string
	for _, id := range []*string{a.targetUser, a.subject} {
		if id != nil {
			ids = append(ids, *id)
		}
	}
	return ids, nil
}
func (a *testAction) Prepare(context.Context, *sql.Tx, ProposalInput) (PreparedProposal, error) {
	return PreparedProposal{TargetUserID: a.targetUser, SubjectUserID: a.subject}, nil
}
func (a *testAction) Recheck(context.Context, *sql.Tx, *models.GroupProposal) (string, error) {
	return a.recheck, nil
}
func (a *testAction) Execute(context.Context, *sql.Tx, *models.GroupProposal) (ProposalOutcome, error) {
	a.mu.Lock()
	a.execCnt++
	a.mu.Unlock()
	if a.execErr != nil {
		return ProposalOutcome{}, a.execErr
	}
	st := a.outcome
	if st == "" {
		st = models.GroupProposalPassed
	}
	return ProposalOutcome{Status: st, ExecuteAfter: a.execAfter}, nil
}
func (a *testAction) execs() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.execCnt
}

func (e *propEnv) register(a *testAction) *testAction {
	e.repo.Register(a)
	return a
}

// create proposes with a test action against a fresh random target ID.
func (e *propEnv) create(by string, a *testAction) (*models.GroupProposal, error) {
	return e.createIn(e.group, by, a, uuid.New().String())
}

func (e *propEnv) createIn(group, by string, a *testAction, target string) (*models.GroupProposal, error) {
	return e.repo.Create(context.Background(), CreateInput{
		GroupID: group, Action: a.name, TargetID: target, Reason: "secret reason", ProposerID: by,
	}, nil)
}

func (e *propEnv) voteAck(by, proposalID string, approve bool, ack ...string) (*models.GroupProposal, error) {
	return e.repo.Vote(context.Background(), VoteInput{
		GroupID: e.group, ProposalID: proposalID, VoterID: by, Approve: approve, Round: 1, AcknowledgedLoss: ack,
	}, nil)
}

func (e *propEnv) count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.db.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *propEnv) mustVote(t *testing.T, by, proposalID string, approve bool, ack ...string) {
	t.Helper()
	if _, err := e.voteAck(by, proposalID, approve, ack...); err != nil {
		t.Fatalf("vote: %v", err)
	}
}

func (e *propEnv) rounds(t *testing.T, id string) (round, noticeRound int, loss sql.NullString) {
	t.Helper()
	if err := e.db.QueryRowContext(context.Background(),
		"SELECT round, notice_round, predicted_loss_chat_ids FROM group_proposals WHERE id = ?", id).Scan(&round, &noticeRound, &loss); err != nil {
		t.Fatal(err)
	}
	return round, noticeRound, loss
}

func (e *propEnv) clearAdmin(t *testing.T, userID string) {
	t.Helper()
	if _, err := e.db.ExecContext(context.Background(),
		"UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", e.group, userID); err != nil {
		t.Fatal(err)
	}
}

func (e *propEnv) inLockedTx(t *testing.T, fn func(ctx context.Context, tx *sql.Tx, ids []string) error) {
	t.Helper()
	ctx := context.Background()
	err := e.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(ctx, tx, e.group); err != nil {
			return err
		}
		ids, err := e.repo.LockOpenProposalsTx(ctx, tx, e.group)
		if err != nil {
			return err
		}
		if err := LockUsersTx(ctx, tx, e.admin...); err != nil {
			return err
		}
		return fn(ctx, tx, ids)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (e *propEnv) reevaluate(t *testing.T) {
	t.Helper()
	e.inLockedTx(t, func(ctx context.Context, tx *sql.Tx, ids []string) error {
		return e.repo.ReevaluateGroupTx(ctx, tx, e.group, ids)
	})
}

func (e *propEnv) reopen(t *testing.T, id string, reason ReopenReason) {
	t.Helper()
	e.inLockedTx(t, func(ctx context.Context, tx *sql.Tx, _ []string) error {
		return e.repo.ReopenTx(ctx, tx, id, reason)
	})
}

func TestProposal_NoExecutionOutsideOpen(t *testing.T) {
	e := newPropEnv(t, 3)
	a := e.register(&testAction{name: "t_await", outcome: models.GroupProposalAwaitingAcceptance})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalAwaitingAcceptance || a.execs() != 1 {
		t.Fatalf("status=%s execs=%d", st, a.execs())
	}
	if n := e.count(t, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?",
		p.ID, models.AuditActionGroupProposalStatusChanged); n != 1 {
		t.Fatalf("status-change audit rows = %d, want 1", n)
	}
	e.mustVote(t, e.admin[2], p.ID, true)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalAwaitingAcceptance || a.execs() != 1 {
		t.Fatalf("after further approval: status=%s execs=%d", st, a.execs())
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ? AND approve", p.ID); n != 3 {
		t.Fatalf("approvals = %d, want 3", n)
	}
	// Rejections that meet the failure formula still fail it.
	e.mustVote(t, e.admin[1], p.ID, false)
	e.mustVote(t, e.admin[2], p.ID, false)
	st, reason := e.status(t, p.ID)
	if st != models.GroupProposalFailed || reason.String != models.GroupProposalReasonRejected {
		t.Fatalf("status = %s/%s", st, reason.String)
	}
}

func TestProposal_CannotProposeAgainstYourself(t *testing.T) {
	e := newPropEnv(t, 3)
	a := e.register(&testAction{name: "t_self", targetUser: &e.admin[0]})
	if _, err := e.create(e.admin[0], a); !errors.Is(err, ErrNotEligibleAdmin) {
		t.Fatalf("err = %v", err)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposals WHERE group_id = ?", e.group); n != 0 {
		t.Fatalf("proposals = %d", n)
	}
}

func TestProposal_ScheduledNeverExpires(t *testing.T) {
	e := newPropEnv(t, 3)
	after := e.clock.Now().Add(24 * time.Hour)
	a := e.register(&testAction{name: "t_sched", outcome: models.GroupProposalScheduled, execAfter: &after})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	e.clock.Add(8 * 24 * time.Hour)
	if _, err := e.repo.ExpireProposals(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalScheduled {
		t.Fatalf("status = %s", st)
	}
	open, err := e.repo.ListForViewer(context.Background(), e.group, e.admin[2], false, 10)
	if err != nil || len(open) != 1 || open[0].Proposal.Status != models.GroupProposalScheduled {
		t.Fatalf("open=%+v err=%v", open, err)
	}
	closed, err := e.repo.ListForViewer(context.Background(), e.group, e.admin[2], true, 10)
	if err != nil || len(closed) != 0 {
		t.Fatalf("closed=%+v err=%v", closed, err)
	}
	v, err := e.repo.GetForViewer(context.Background(), e.group, p.ID, e.admin[2])
	if err != nil || v.Proposal.Status != models.GroupProposalScheduled {
		t.Fatalf("v=%+v err=%v", v, err)
	}
}

func TestProposal_UnwinnableRefusal(t *testing.T) {
	e := newPropEnv(t, 2)
	strict := e.register(&testAction{name: "t_strict", targetUser: &e.admin[1]})
	if _, err := e.create(e.admin[0], strict); !errors.Is(err, ErrCannotReachThreshold) {
		t.Fatalf("err = %v", err)
	}
	loose := e.register(&testAction{name: "t_loose", targetUser: &e.admin[1], opts: ActionOptions{AllowUnwinnable: true}})
	p, err := e.create(e.admin[0], loose)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s", st)
	}
}

func TestProposal_TargetUserCannotSeeVoteOrCancel(t *testing.T) {
	// The database compares IDs without regard to case, so an action or caller that writes a
	// UUID in another case must still name the same person.
	for _, tc := range []struct {
		name   string
		recase func(string) string
	}{
		{"canonical", func(id string) string { return id }},
		{"uppercase", strings.ToUpper},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPropEnv(t, 3)
			target := tc.recase(e.admin[2])
			a := e.register(&testAction{name: "t_target", targetUser: &target})
			p, err := e.create(e.admin[0], a)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			var stored string
			if err := e.db.QueryRowContext(ctx, "SELECT BINARY target_user_id FROM group_proposals WHERE id = ?", p.ID).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != e.admin[2] {
				t.Fatalf("stored target_user_id = %q, want %q", stored, e.admin[2])
			}
			if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ? AND user_id = ?",
				"proposal_vote:"+p.ID+":1", e.admin[2]); n != 0 {
				t.Fatalf("target got %d vote_needed notices", n)
			}
			for _, caller := range []string{e.admin[2], tc.recase(e.admin[2])} {
				if err := e.repo.Cancel(ctx, e.group, p.ID, caller); !errors.Is(err, ErrProposalNotFound) {
					t.Fatalf("cancel by %s: err = %v", caller, err)
				}
				if _, err := e.voteAck(caller, p.ID, true); !errors.Is(err, ErrProposalNotFound) {
					t.Fatalf("vote by %s: err = %v", caller, err)
				}
				if views, err := e.repo.ListForViewer(ctx, e.group, caller, false, 10); err != nil || len(views) != 0 {
					t.Fatalf("list for %s: views=%+v err=%v", caller, views, err)
				}
				if _, err := e.repo.GetForViewer(ctx, e.group, p.ID, caller); !errors.Is(err, ErrProposalNotFound) {
					t.Fatalf("get for %s: err = %v", caller, err)
				}
			}
			// The admins other than the target are V; the target's exclusion leaves the proposal open.
			if _, err := e.voteAck(strings.ToUpper(e.admin[1]), p.ID, true); err != nil {
				t.Fatal(err)
			}
			if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
				t.Fatalf("status = %s after both voters approved", st)
			}
			if a.execs() != 1 {
				t.Fatalf("execs = %d", a.execs())
			}
		})
	}
}

func TestProposal_TargetHistoryHiddenUntilClosed(t *testing.T) {
	e := newPropEnv(t, 3)
	a := e.register(&testAction{name: "t_target_hist", targetUser: &e.admin[2]})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	hist := NewGroupHistoryRepository(e.db)
	forTarget := func() int {
		entries, err := hist.ListForGroup(ctx, e.group, e.admin[2], "", nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, h := range entries {
			if h.ProposalID != nil && *h.ProposalID == p.ID {
				n++
			}
		}
		return n
	}
	if n := forTarget(); n != 0 {
		t.Fatalf("target sees %d proposal history entries while open", n)
	}
	if err := e.repo.Cancel(ctx, e.group, p.ID, e.admin[0]); err != nil {
		t.Fatal(err)
	}
	if n := forTarget(); n == 0 {
		t.Fatal("history stays hidden from the target after the proposal closed")
	}
}

func TestProposal_ShortageAloneNeverFails(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.clearAdmin(t, e.admin[1])
	e.clearAdmin(t, e.admin[2])
	e.reevaluate(t)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s", st)
	}
}

func TestProposal_RemovedAdminsApprovalStopsCounting(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.clearAdmin(t, e.admin[0])
	e.mustVote(t, e.admin[1], p.ID, true)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s, want open", st)
	}
	e.mustVote(t, e.admin[2], p.ID, true)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		t.Fatalf("status = %s, want passed", st)
	}
}

func TestProposal_RepeatLimitByOutcome(t *testing.T) {
	// Rejected by votes: the proposer is limited for 7 days, another admin is not.
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, false)
	e.mustVote(t, e.admin[2], p.ID, false)
	if st, reason := e.status(t, p.ID); st != models.GroupProposalFailed || reason.String != models.GroupProposalReasonRejected {
		t.Fatalf("status = %s/%s", st, reason.String)
	}
	var limited *RepeatLimitedError
	if _, err := e.propose(e.admin[0], banID); !errors.As(err, &limited) {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.propose(e.admin[1], banID); err != nil {
		t.Fatalf("another admin: %v", err)
	}
	e.clock.Add(7*24*time.Hour - time.Second)
	if _, err := e.propose(e.admin[0], banID); !errors.As(err, &limited) {
		t.Fatalf("proposer repeated before 7 days: %v", err)
	}
}

func TestProposal_RepeatLimitExemptOutcomes(t *testing.T) {
	for _, reason := range []string{models.GroupProposalReasonPreconditionFailed, models.GroupProposalReasonExpectedValueChanged} {
		e := newPropEnv(t, 3)
		a := e.register(&testAction{name: "t_recheck", recheck: reason})
		target := uuid.New().String()
		p, err := e.createIn(e.group, e.admin[0], a, target)
		if err != nil {
			t.Fatal(err)
		}
		e.mustVote(t, e.admin[1], p.ID, true)
		if st, r := e.status(t, p.ID); st != models.GroupProposalFailed || r.String != reason {
			t.Fatalf("status = %s/%s", st, r.String)
		}
		if _, err := e.createIn(e.group, e.admin[0], a, target); err != nil {
			t.Fatalf("repeat after %s: %v", reason, err)
		}
	}

	// Expired, including cancelling past expiry.
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Add(8 * 24 * time.Hour)
	if err := e.repo.Cancel(context.Background(), e.group, p.ID, e.admin[0]); !errors.Is(err, ErrProposalClosed) {
		t.Fatalf("cancel err = %v", err)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalExpired {
		t.Fatalf("status = %s", st)
	}
	if _, err := e.propose(e.admin[0], banID); err != nil {
		t.Fatalf("repeat after expiry: %v", err)
	}
}

func TestProposal_OpenLimitExemptAndOtherGroup(t *testing.T) {
	e := newPropEnv(t, 3)
	plain := e.register(&testAction{name: "t_plain"})
	exempt := e.register(&testAction{name: "t_exempt", opts: ActionOptions{ExemptFromOpenLimit: true}})

	// Five proposals in another group that pass expires_at do not count.
	other := govGroup(t, e.db)
	for _, id := range e.admin[:2] {
		govMember(t, e.db, other, id, true)
	}
	for i := 0; i < proposalOpenLimit; i++ {
		if _, err := e.createIn(other, e.admin[0], plain, uuid.New().String()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.create(e.admin[0], plain); !errors.Is(err, ErrOpenProposalLimit) {
		t.Fatalf("err = %v, want the limit", err)
	}
	e.clock.Add(8 * 24 * time.Hour)
	for i := 0; i < proposalOpenLimit; i++ {
		if _, err := e.create(e.admin[0], plain); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	if _, err := e.create(e.admin[0], plain); !errors.Is(err, ErrOpenProposalLimit) {
		t.Fatalf("err = %v, want the limit", err)
	}
	if _, err := e.create(e.admin[0], exempt); err != nil {
		t.Fatalf("exempt: %v", err)
	}
}

func TestProposal_LockSetHardDeleteRetries(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.repo.afterLookup = func(attempt int) {
		if attempt == 1 {
			_, _ = e.db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", e.admin[3])
		}
	}
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestProposal_CreateRelooksUpUsersOnRetry(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, bannedUser := e.ban(t)
	e.repo.afterLookup = func(attempt int) {
		if attempt == 1 {
			_, _ = e.db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", bannedUser)
		}
	}
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if p.SubjectUserID != nil {
		t.Fatalf("subject = %v, want none for an orphaned ban", *p.SubjectUserID)
	}
}

func TestProposal_ReopenFreezeOrAdminChangeKeepsApprovals(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	e.reopen(t, p.ID, ReopenFreezeOrAdminChange)
	round, notice, _ := e.rounds(t, p.ID)
	if round != 1 || notice != 2 {
		t.Fatalf("round=%d notice=%d", round, notice)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ? AND approve", p.ID); n != 2 {
		t.Fatalf("approvals = %d, want 2", n)
	}
}

func TestProposal_LossSetGrows(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	loss := &stubLoss{}
	e.repo.SetLostKeyCalculator(loss)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	loss.ids = []string{"chat-a"}
	e.mustVote(t, e.admin[2], p.ID, true, "chat-a")
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s", st)
	}
	_, notice, stored := e.rounds(t, p.ID)
	if notice != 2 || stored.String != `["chat-a"]` {
		t.Fatalf("notice=%d stored=%q", notice, stored.String)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", "proposal_vote:"+p.ID+":2"); n != 4 {
		t.Fatalf("second-round notices = %d, want 4", n)
	}
	e.mustVote(t, e.admin[1], p.ID, true, "chat-a")
	if st, _ := e.status(t, p.ID); st != models.GroupProposalOpen {
		t.Fatalf("status = %s after one reaffirmation", st)
	}
	e.mustVote(t, e.admin[0], p.ID, true, "chat-a")
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		t.Fatalf("status = %s, want passed", st)
	}
}

func TestProposal_LossSetShrinks(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	loss := &stubLoss{ids: []string{"chat-a"}}
	e.repo.SetLostKeyCalculator(loss)
	p, err := e.repo.Create(context.Background(), CreateInput{
		GroupID: e.group, Action: unbanActionName, TargetID: banID, ProposerID: e.admin[0], AcknowledgedLoss: []string{"chat-a"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true, "chat-a")
	loss.ids = nil
	e.mustVote(t, e.admin[2], p.ID, true)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		t.Fatalf("status = %s", st)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", "proposal_vote:"+p.ID+":2"); n != 0 {
		t.Fatalf("new notices = %d", n)
	}
	if _, _, stored := e.rounds(t, p.ID); stored.Valid {
		t.Fatalf("predicted loss = %q, want NULL", stored.String)
	}
}

func TestProposal_RejectionKeepsUnchangedPrediction(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	e.repo.SetLostKeyCalculator(&stubLoss{ids: []string{"chat-a"}})
	p, err := e.repo.Create(context.Background(), CreateInput{
		GroupID: e.group, Action: unbanActionName, TargetID: banID, ProposerID: e.admin[0], AcknowledgedLoss: []string{"chat-a"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, false)
	_, notice, stored := e.rounds(t, p.ID)
	if notice != 1 || stored.String != `["chat-a"]` {
		t.Fatalf("notice=%d stored=%q", notice, stored.String)
	}
}

func TestProposal_LossChangeWithoutNewlyInvalidApprovalsDoesNotReopen(t *testing.T) {
	e := newPropEnv(t, 4)
	banID, _ := e.ban(t)
	loss := &stubLoss{}
	e.repo.SetLostKeyCalculator(loss)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	loss.ids = []string{"chat-a", "chat-b"}
	e.mustVote(t, e.admin[2], p.ID, false)
	if _, notice, _ := e.rounds(t, p.ID); notice != 2 {
		t.Fatalf("notice = %d, want 2", notice)
	}
	// The earlier approvals already stopped counting; a smaller set that still
	// does not cover them invalidates nothing new.
	loss.ids = []string{"chat-a"}
	e.mustVote(t, e.admin[2], p.ID, false)
	if _, notice, _ := e.rounds(t, p.ID); notice != 2 {
		t.Fatalf("notice = %d, want 2", notice)
	}
}

func TestProposal_ReaffirmationAfterFreezeCounts(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	fz := &stubFreeze{}
	e.repo.SetGroupFreezeChecker(fz)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	fz.frozen = true
	e.mustVote(t, e.admin[1], p.ID, true)
	fz.frozen = false
	// admin[0] counts, admin[1]'s frozen approval does not: one counting approval.
	e.mustVote(t, e.admin[1], p.ID, true)
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed {
		t.Fatalf("status = %s", st)
	}
}

func TestProposal_RecordHistoryAuditAndRollback(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	for _, h := range []string{"proposal_created", "proposal_approved", "proposal_passed"} {
		if n := e.count(t, "SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = ?", p.ID, h); n != 1 {
			t.Fatalf("history %s = %d", h, n)
		}
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_history WHERE group_id = ? AND action = 'member_unbanned'", e.group); n != 1 {
		t.Fatalf("member_unbanned history = %d", n)
	}
	for _, a := range []string{models.AuditActionGroupProposalCreated, models.AuditActionGroupProposalVoted, models.AuditActionGroupProposalPassed} {
		if n := e.count(t, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?", p.ID, a); n != 1 {
			t.Fatalf("audit %s = %d", a, n)
		}
	}
	// The vote audit records a proposal status, not a history action.
	if n := e.count(t, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?
		AND JSON_UNQUOTE(JSON_EXTRACT(details, '$.status')) = 'open'`, p.ID, models.AuditActionGroupProposalVoted); n != 1 {
		t.Fatalf("vote audit with status open = %d", n)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND details LIKE '%secret reason%'", p.ID); n != 0 {
		t.Fatal("audit holds the reason text")
	}

	// A vote whose execution fails rolls back with neither history nor audit.
	boom := e.register(&testAction{name: "t_boom", execErr: errors.New("boom")})
	p2, err := e.create(e.admin[0], boom)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.voteAck(e.admin[1], p2.ID, true); err == nil {
		t.Fatal("expected the execution error")
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ? AND admin_user_id = ?", p2.ID, e.admin[1]); n != 0 {
		t.Fatalf("rolled-back vote rows = %d", n)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_approved'", p2.ID); n != 0 {
		t.Fatalf("rolled-back history rows = %d", n)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?", p2.ID, models.AuditActionGroupProposalVoted); n != 0 {
		t.Fatalf("rolled-back audit rows = %d", n)
	}
}

func TestProposal_TwoProposalsInOneDayBothNotify(t *testing.T) {
	e := newPropEnv(t, 3)
	ban1, _ := e.ban(t)
	ban2, _ := e.ban(t)
	p1, err := e.propose(e.admin[0], ban1)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := e.propose(e.admin[0], ban2)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*models.GroupProposal{p1, p2} {
		if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", "proposal_vote:"+p.ID+":1"); n != 2 {
			t.Fatalf("notices for %s = %d, want 2", p.ID, n)
		}
	}
}

func TestProposal_ReopenQueuesSecondSet(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	e.reopen(t, p.ID, ReopenFreezeOrAdminChange)
	if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", "proposal_vote:"+p.ID+":2"); n != 3 {
		t.Fatalf("second-set notices = %d, want 3", n)
	}
}

func TestProposal_PurgeBoundaries(t *testing.T) {
	e := newPropEnv(t, 3)
	ctx := context.Background()
	ban1, _ := e.ban(t)
	ban2, _ := e.ban(t)
	ban3, _ := e.ban(t)
	old, err := e.propose(e.admin[0], ban1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], old.ID, true); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.status(t, old.ID); st != models.GroupProposalPassed {
		t.Fatalf("old proposal status = %s", st)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ?", old.ID); n != 2 {
		t.Fatalf("votes before purge = %d", n)
	}
	e.clock.Add(2 * 24 * time.Hour)
	recent, err := e.propose(e.admin[1], ban2)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.repo.Cancel(ctx, e.group, recent.ID, e.admin[1]); err != nil {
		t.Fatal(err)
	}
	open, err := e.propose(e.admin[1], ban3)
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Add(364 * 24 * time.Hour) // old resolved 366 days ago, recent 364
	if _, err := e.repo.PurgeClosedOlderThan(ctx, 365*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	exists := func(id string) bool {
		return e.count(t, "SELECT COUNT(*) FROM group_proposals WHERE id = ?", id) == 1
	}
	if exists(old.ID) {
		t.Fatal("passed proposal resolved 366 days ago kept")
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ?", old.ID); n != 0 {
		t.Fatalf("votes kept: %d", n)
	}
	if !exists(recent.ID) || !exists(open.ID) {
		t.Fatal("a 364-day-old or open proposal was purged")
	}
}

func TestProposal_HardDeletedSubjectIsDeletedAccount(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, bannedUser := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.ExecContext(context.Background(), "DELETE FROM users WHERE id = ?", bannedUser); err != nil {
		t.Fatal(err)
	}
	v, err := e.repo.GetForViewer(context.Background(), e.group, p.ID, e.admin[1])
	if err != nil || v.SubjectName != deletedAccountName {
		t.Fatalf("v=%+v err=%v", v, err)
	}
}

func TestProposal_SubjectSoftDeletedBeforeProposalIsDeletedAccount(t *testing.T) {
	e := newPropEnv(t, 3)
	ctx := context.Background()
	banID, bannedUser := e.ban(t)
	if err := NewUserRepository(e.db).SoftDelete(ctx, bannedUser, uuid.New().String(), "fp-"+bannedUser); err != nil {
		t.Fatal(err)
	}
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if p.SubjectUserID == nil || *p.SubjectUserID != bannedUser {
		t.Fatalf("subject = %v, want the banned user", p.SubjectUserID)
	}
	v, err := e.repo.GetForViewer(ctx, e.group, p.ID, e.admin[1])
	if err != nil || v.SubjectName != deletedAccountName {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	views, err := e.repo.ListForViewer(ctx, e.group, e.admin[1], false, 10)
	if err != nil || len(views) != 1 || views[0].SubjectName != deletedAccountName {
		t.Fatalf("views=%+v err=%v", views, err)
	}
}

func TestProposal_DisplayNameOfMissingUserIsDeletedAccount(t *testing.T) {
	e := newPropEnv(t, 1)
	// A user hard-deleted after the proposal or vote row was read has no users row.
	missing := uuid.New().String()
	name, err := e.repo.displayName(context.Background(), &missing)
	if err != nil || name != deletedAccountName {
		t.Fatalf("name=%q err=%v", name, err)
	}
}

func TestProposal_SoftDeleteClearsVotesAndReferences(t *testing.T) {
	e := newPropEnv(t, 3)
	ctx := context.Background()
	a := e.register(&testAction{name: "t_refs", targetUser: &e.admin[2], subject: &e.admin[1], outcome: models.GroupProposalAwaitingAcceptance})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}
	e.mustVote(t, e.admin[1], p.ID, true)
	users := NewUserRepository(e.db)
	for _, id := range []string{e.admin[0], e.admin[1], e.admin[2]} {
		if err := users.SoftDelete(ctx, id, uuid.New().String(), "fp-"+id); err != nil {
			t.Fatal(err)
		}
	}
	var proposedBy, target, subject sql.NullString
	if err := e.db.QueryRowContext(ctx, "SELECT proposed_by, target_user_id, subject_user_id FROM group_proposals WHERE id = ?",
		p.ID).Scan(&proposedBy, &target, &subject); err != nil {
		t.Fatal(err)
	}
	if proposedBy.Valid || target.Valid || subject.Valid {
		t.Fatalf("references kept: %v %v %v", proposedBy, target, subject)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ?", p.ID); n != 0 {
		t.Fatalf("votes kept: %d", n)
	}
}

// propWorker returns a proposal repository on its own one-connection handle, with the clock,
// and that connection's thread ID, so a test can wait for exactly this worker's lock wait.
func propWorker(t *testing.T, now func() time.Time) (*ProposalRepository, int64) {
	t.Helper()
	db, threadID := ciSecondHandle(t)
	repo := NewProposalRepository(db, NewUserRepository(db), NewGroupHistoryRepository(db), NewAuditRepository(db))
	repo.clock = now
	return repo, threadID
}

// holdProposalLock locks the proposal row in a transaction and returns a release function.
func holdProposalLock(t *testing.T, db *DB, proposalID string) func() {
	t.Helper()
	ctx := context.Background()
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := blocker.QueryRowContext(ctx, "SELECT id FROM group_proposals WHERE id = ? FOR UPDATE", proposalID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = blocker.Rollback() }) }
	t.Cleanup(release)
	return release
}

// startProposalCall runs fn in a goroutine. done closes when it returns; the error is then in *err.
func startProposalCall(fn func() error) (done chan struct{}, err *error) {
	done = make(chan struct{})
	err = new(error)
	go func() {
		defer close(done)
		*err = fn()
	}()
	return done, err
}

func TestProposal_RaceVoteAgainstExpiry(t *testing.T) {
	for _, voteFirst := range []bool{true, false} {
		e := newPropEnv(t, 3)
		banID, _ := e.ban(t)
		p, err := e.propose(e.admin[0], banID)
		if err != nil {
			t.Fatal(err)
		}
		// The voter's clock is just before expires_at, the job's just after.
		expires := *p.ExpiresAt
		voter, voterThread := propWorker(t, func() time.Time { return expires.Add(-time.Second) })
		job, jobThread := propWorker(t, func() time.Time { return expires.Add(time.Second) })
		vote := func() error {
			_, err := voter.Vote(context.Background(), VoteInput{
				GroupID: e.group, ProposalID: p.ID, VoterID: e.admin[1], Approve: true, Round: 1,
			}, nil)
			return err
		}
		expire := func() error { _, err := job.ExpireProposals(context.Background()); return err }

		release := holdProposalLock(t, e.db, p.ID)
		var voteDone, jobDone chan struct{}
		var verr, jerr *error
		if voteFirst {
			// The vote takes the group lock and waits for the proposal; the job then waits for the group.
			voteDone, verr = startProposalCall(vote)
			ciWaitLockWait(t, e.db, voterThread, voteDone)
			jobDone, jerr = startProposalCall(expire)
			ciWaitLockWait(t, e.db, jobThread, jobDone)
		} else {
			jobDone, jerr = startProposalCall(expire)
			ciWaitLockWait(t, e.db, jobThread, jobDone)
			voteDone, verr = startProposalCall(vote)
			ciWaitLockWait(t, e.db, voterThread, voteDone)
		}
		release()
		<-voteDone
		<-jobDone
		if *jerr != nil {
			t.Fatalf("job: %v", *jerr)
		}
		st, _ := e.status(t, p.ID)
		if voteFirst {
			if *verr != nil || st != models.GroupProposalPassed || e.banExists(t, banID) {
				t.Fatalf("vote first: err=%v status=%s", *verr, st)
			}
		} else if !errors.Is(*verr, ErrProposalClosed) || st != models.GroupProposalExpired || !e.banExists(t, banID) {
			t.Fatalf("job first: err=%v status=%s", *verr, st)
		}
	}
}

func TestProposal_RaceTwoFinalApprovals(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	release := holdProposalLock(t, e.db, p.ID)
	var dones []chan struct{}
	var errs []*error
	for _, voterID := range e.admin[1:] {
		repo, thread := propWorker(t, e.clock.Now)
		done, verr := startProposalCall(func() error {
			_, err := repo.Vote(context.Background(), VoteInput{
				GroupID: e.group, ProposalID: p.ID, VoterID: voterID, Approve: true, Round: 1,
			}, nil)
			return err
		})
		ciWaitLockWait(t, e.db, thread, done)
		dones, errs = append(dones, done), append(errs, verr)
	}
	release()
	var ok, closed int
	for i := range dones {
		<-dones[i]
		switch err := *errs[i]; {
		case err == nil:
			ok++
		case errors.Is(err, ErrProposalClosed):
			closed++
		default:
			t.Fatalf("vote: %v", err)
		}
	}
	if ok != 1 || closed != 1 {
		t.Fatalf("ok=%d closed=%d", ok, closed)
	}
	if st, _ := e.status(t, p.ID); st != models.GroupProposalPassed || e.banExists(t, banID) {
		t.Fatalf("status = %s", st)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'member_unbanned'", p.ID); n != 1 {
		t.Fatalf("unban ran %d times", n)
	}
}

func TestProposal_EmptyProposalIDIsNotFound(t *testing.T) {
	e := newPropEnv(t, 3)
	if _, err := e.vote(e.admin[0], "", true); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("vote: %v", err)
	}
	if err := e.repo.Cancel(context.Background(), e.group, "", e.admin[0]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestProposal_OpenListUsesOneTimestamp(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	// The first reading of the clock is before expires_at; every later one is after it.
	var mu sync.Mutex
	calls := 0
	e.repo.clock = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls == 1 {
			return p.ExpiresAt.Add(-time.Second)
		}
		return p.ExpiresAt.Add(time.Second)
	}
	views, err := e.repo.ListForViewer(context.Background(), e.group, e.admin[1], false, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Proposal.Status != models.GroupProposalOpen {
		t.Fatalf("open list = %+v", views)
	}
}

func TestProposal_OpenListAtSubMicrosecondBoundary(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	// 500 ns after expires_at is the same microsecond, so the proposal has not expired.
	e.repo.clock = func() time.Time { return p.ExpiresAt.Add(500 * time.Nanosecond) }
	ctx := context.Background()
	open, err := e.repo.ListForViewer(ctx, e.group, e.admin[1], false, 10)
	if err != nil || len(open) != 1 || open[0].Proposal.Status != models.GroupProposalOpen {
		t.Fatalf("open list = %+v err=%v", open, err)
	}
	closed, err := e.repo.ListForViewer(ctx, e.group, e.admin[1], true, 10)
	if err != nil || len(closed) != 0 {
		t.Fatalf("closed list = %+v err=%v", closed, err)
	}
	v, err := e.repo.GetForViewer(ctx, e.group, p.ID, e.admin[1])
	if err != nil || v.Proposal.Status != models.GroupProposalOpen {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	// One microsecond later it has.
	e.repo.clock = func() time.Time { return p.ExpiresAt.Add(time.Microsecond + 500*time.Nanosecond) }
	if open, err = e.repo.ListForViewer(ctx, e.group, e.admin[1], false, 10); err != nil || len(open) != 0 {
		t.Fatalf("open list after expiry = %+v err=%v", open, err)
	}
	closed, err = e.repo.ListForViewer(ctx, e.group, e.admin[1], true, 10)
	if err != nil || len(closed) != 1 || closed[0].Proposal.Status != models.GroupProposalExpired {
		t.Fatalf("closed list after expiry = %+v err=%v", closed, err)
	}
}

func TestProposal_ReopenDoesNotLockTheTargetOrIneligibleAdmins(t *testing.T) {
	e := newPropEnv(t, 4)
	target := e.admin[2]
	blocked := e.admin[3]
	if _, err := e.db.ExecContext(context.Background(), "UPDATE users SET is_blocked = TRUE WHERE id = ?", blocked); err != nil {
		t.Fatal(err)
	}
	a := e.register(&testAction{name: "test_reopen_target", targetUser: &target})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	holder, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if err := LockUsersTx(ctx, holder, target, blocked); err != nil {
		t.Fatal(err)
	}

	// The caller holds the group, the proposal and V's users locks; the target's row and the
	// platform-blocked admin's row are held elsewhere.
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = e.db.TransactionWithRetry(tctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(tctx, tx, e.group); err != nil {
			return err
		}
		if _, err := e.repo.LockOpenProposalsTx(tctx, tx, e.group); err != nil {
			return err
		}
		if err := LockUsersTx(tctx, tx, e.admin[0], e.admin[1]); err != nil {
			return err
		}
		return e.repo.ReopenTx(tctx, tx, p.ID, ReopenFreezeOrAdminChange)
	})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	key := "proposal_vote:" + p.ID + ":2"
	for i, id := range e.admin {
		want := 1
		if id == target || id == blocked {
			want = 0
		}
		if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ? AND user_id = ?", key, id); n != want {
			t.Fatalf("admin %d: %d notices, want %d", i, n, want)
		}
	}
}

// A free row is not enough: a locking read can lock a row it then filters out. While a reopen
// transaction is still open, another transaction must be able to lock the target's and an
// ineligible admin's users rows at once.
func TestProposal_ReopenLeavesRowsOutsideVFree(t *testing.T) {
	e := newPropEnv(t, 4)
	target := e.admin[2]
	blocked := e.admin[3]
	ctx := context.Background()
	if _, err := e.db.ExecContext(ctx, "UPDATE users SET is_blocked = TRUE WHERE id = ?", blocked); err != nil {
		t.Fatal(err)
	}
	a := e.register(&testAction{name: "test_reopen_free", targetUser: &target})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}

	tx, err := e.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := LockGroupsTx(ctx, tx, e.group); err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.LockOpenProposalsTx(ctx, tx, e.group); err != nil {
		t.Fatal(err)
	}
	if err := LockUsersTx(ctx, tx, e.admin[0], e.admin[1]); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.ReopenTx(ctx, tx, p.ID, ReopenFreezeOrAdminChange); err != nil {
		t.Fatalf("reopen: %v", err)
	}

	conn, err := e.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "SET SESSION innodb_lock_wait_timeout = 2"); err != nil {
		t.Fatal(err)
	}
	other, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback() }()
	for _, id := range []string{target, blocked} {
		var got string
		if err := other.QueryRowContext(ctx, "SELECT id FROM users WHERE id = ? FOR UPDATE", id).Scan(&got); err != nil {
			t.Fatalf("locking %s while the reopen is open: %v", id, err)
		}
	}
	if err := other.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	key := "proposal_vote:" + p.ID + ":2"
	for i, id := range e.admin {
		want := 1
		if id == target || id == blocked {
			want = 0
		}
		if n := e.count(t, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ? AND user_id = ?", key, id); n != want {
			t.Fatalf("admin %d: %d notices, want %d", i, n, want)
		}
	}
}

func TestProposal_UnbanRecordsTheExecutingAdmin(t *testing.T) {
	e := newPropEnv(t, 3)
	banID, _ := e.ban(t)
	p, err := e.propose(e.admin[0], banID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.vote(e.admin[1], p.ID, true); err != nil {
		t.Fatal(err)
	}
	var actor sql.NullString
	var kind string
	if err := e.db.QueryRowContext(context.Background(),
		"SELECT actor_user_id, actor_kind FROM group_history WHERE proposal_id = ? AND action = 'member_unbanned'",
		p.ID).Scan(&actor, &kind); err != nil {
		t.Fatal(err)
	}
	if actor.String != e.admin[1] || kind != "admin" {
		t.Fatalf("unban history actor = %v %s", actor, kind)
	}
	if n := e.count(t, "SELECT COUNT(*) FROM audit_log WHERE action = ? AND user_id = ? AND resource_id = ?",
		models.AuditActionGroupProposalUnbanExecuted, e.admin[1], p.ID); n != 1 {
		t.Fatalf("unban audit rows by the voter = %d", n)
	}
}
