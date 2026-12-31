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
	e := newPropEnv(t, 3)
	a := e.register(&testAction{name: "t_target", targetUser: &e.admin[2]})
	p, err := e.create(e.admin[0], a)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := e.repo.Cancel(ctx, e.group, p.ID, e.admin[2]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("cancel err = %v", err)
	}
	if _, err := e.voteAck(e.admin[2], p.ID, true); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("vote err = %v", err)
	}
	if views, err := e.repo.ListForViewer(ctx, e.group, e.admin[2], false, 10); err != nil || len(views) != 0 {
		t.Fatalf("views=%+v err=%v", views, err)
	}
	if _, err := e.repo.GetForViewer(ctx, e.group, p.ID, e.admin[2]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("get err = %v", err)
	}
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
	if err := e.repo.Cancel(ctx, e.group, old.ID, e.admin[0]); err != nil {
		t.Fatal(err)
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
		t.Fatal("366-day-old proposal kept")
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

// waitForLockWaits polls until at least n transactions other than the blocker are in LOCK WAIT.
func waitForLockWaits(t *testing.T, db *DB, blockerConn int64, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got int
		if err := db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM information_schema.INNODB_TRX WHERE trx_state = 'LOCK WAIT' AND trx_mysql_thread_id <> ?",
			blockerConn).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d transactions reached LOCK WAIT, want %d", got, n)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// holdProposalLock locks the proposal row in a transaction and returns its connection ID and a release function.
func holdProposalLock(t *testing.T, db *DB, proposalID string) (int64, func()) {
	t.Helper()
	ctx := context.Background()
	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var cid int64
	if err := blocker.QueryRowContext(ctx, "SELECT CONNECTION_ID()").Scan(&cid); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := blocker.QueryRowContext(ctx, "SELECT id FROM group_proposals WHERE id = ? FOR UPDATE", proposalID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = blocker.Rollback() }) }
	t.Cleanup(release)
	return cid, release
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
		voterClock := *p.ExpiresAt
		e.repo.now = func() time.Time { return voterClock.Add(-time.Second) }
		db2 := testDB(t)
		jobRepo := NewProposalRepository(db2, NewUserRepository(db2), NewGroupHistoryRepository(db2), NewAuditRepository(db2))
		jobRepo.now = func() time.Time { return voterClock.Add(time.Second) }

		cid, release := holdProposalLock(t, e.db, p.ID)
		voteDone := make(chan error, 1)
		jobDone := make(chan error, 1)
		startVote := func() {
			go func() { _, err := e.vote(e.admin[1], p.ID, true); voteDone <- err }()
		}
		startJob := func() {
			go func() { _, err := jobRepo.ExpireProposals(context.Background()); jobDone <- err }()
		}
		if voteFirst {
			startVote()
			waitForLockWaits(t, e.db, cid, 1)
			startJob()
			waitForLockWaits(t, e.db, cid, 2)
		} else {
			startJob()
			waitForLockWaits(t, e.db, cid, 1)
			startVote()
			waitForLockWaits(t, e.db, cid, 2)
		}
		release()
		verr, jerr := <-voteDone, <-jobDone
		if jerr != nil {
			t.Fatalf("job: %v", jerr)
		}
		st, _ := e.status(t, p.ID)
		if voteFirst {
			if verr != nil || st != models.GroupProposalPassed {
				t.Fatalf("vote first: err=%v status=%s", verr, st)
			}
		} else if !errors.Is(verr, ErrProposalClosed) || st != models.GroupProposalExpired {
			t.Fatalf("job first: err=%v status=%s", verr, st)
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
	cid, release := holdProposalLock(t, e.db, p.ID)
	results := make(chan error, 2)
	for _, voter := range e.admin[1:] {
		go func() { _, err := e.vote(voter, p.ID, true); results <- err }()
	}
	waitForLockWaits(t, e.db, cid, 2)
	release()
	var ok, closed int
	for i := 0; i < 2; i++ {
		switch err := <-results; {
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
}
