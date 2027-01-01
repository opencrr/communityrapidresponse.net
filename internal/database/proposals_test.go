package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

type propClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *propClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *propClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func (c *propClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

var propEpoch = time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)

func newPropRepo(db *DB) (*ProposalRepository, *propClock) {
	clock := &propClock{t: propEpoch}
	repo := NewProposalRepository(db, NewUserRepository(db), NewGroupHistoryRepository(db), NewAuditRepository(db))
	repo.now = clock.now
	return repo, clock
}

// propGroup inserts a group with the given status and registers cleanup of the
// group and of the history and audit rows the engine writes for it.
func propGroup(t *testing.T, db *DB, status string) string {
	t.Helper()
	ctx := context.Background()
	id := uuid.New().String()
	if _, err := db.ExecContext(ctx, "INSERT INTO `groups` (id, name, status) VALUES (?, ?, ?)", id, "prop_"+id[:8], status); err != nil {
		t.Fatalf("insert group: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, `DELETE FROM audit_log WHERE resource_type = 'group_proposal'
			AND resource_id IN (SELECT id FROM group_proposals WHERE group_id = ?)`, id)
		_, _ = db.ExecContext(ctx, `DELETE FROM audit_log WHERE resource_type = 'group' AND resource_id = ?`, id)
		_, _ = db.ExecContext(ctx, `DELETE FROM group_history WHERE group_id = ?`, id)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", id)
	})
	return id
}

func propAdmins(t *testing.T, db *DB, groupID string, n int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := govUser(t, db, fmt.Sprintf("padmin%d", i), "")
		govMember(t, db, groupID, id, true)
		ids = append(ids, id)
	}
	return ids
}

// propBan inserts a ban. A nil userID makes an orphaned ban.
func propBan(t *testing.T, db *DB, groupID string, userID *string) string {
	t.Helper()
	id := uuid.New().String()
	var err error
	if userID == nil {
		_, err = db.ExecContext(context.Background(),
			"INSERT INTO group_blocked_users (id, group_id, user_id, email_fingerprint, orphaned_at) VALUES (?, ?, NULL, ?, NOW())",
			id, groupID, "fp-"+id[:8])
	} else {
		_, err = db.ExecContext(context.Background(),
			"INSERT INTO group_blocked_users (id, group_id, user_id, reason) VALUES (?, ?, ?, 'test')", id, groupID, *userID)
	}
	if err != nil {
		t.Fatalf("insert ban: %v", err)
	}
	return id
}

func banExists(t *testing.T, db *DB, banID string) bool {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM group_blocked_users WHERE id = ?", banID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func countQ(t *testing.T, db *DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", query, err)
	}
	return n
}

func readProp(t *testing.T, db *DB, id string) *models.GroupProposal {
	t.Helper()
	p, err := getProposal(context.Background(), db, id, false)
	if err != nil {
		t.Fatalf("read proposal %s: %v", id, err)
	}
	return p
}

func mustCreate(t *testing.T, repo *ProposalRepository, in CreateInput) *models.GroupProposal {
	t.Helper()
	p, err := repo.Create(context.Background(), in, nil)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return p
}

func unbanInput(groupID, proposer, banID string) CreateInput {
	return CreateInput{GroupID: groupID, Action: unbanActionName, TargetID: banID, ProposerID: proposer, Reason: "please"}
}

func vote(repo *ProposalRepository, groupID, proposalID, voter string, approve bool, round int, ack ...string) (*models.GroupProposal, error) {
	return repo.Vote(context.Background(), VoteInput{
		GroupID: groupID, ProposalID: proposalID, VoterID: voter, Approve: approve, Round: round, AcknowledgedLoss: ack,
	}, nil)
}

func mustVote(t *testing.T, repo *ProposalRepository, groupID, proposalID, voter string, approve bool, round int, ack ...string) *models.GroupProposal {
	t.Helper()
	p, err := vote(repo, groupID, proposalID, voter, approve, round, ack...)
	if err != nil {
		t.Fatalf("Vote by %s: %v", voter, err)
	}
	return p
}

func setAdmin(t *testing.T, db *DB, groupID, userID string, admin bool) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(),
		"UPDATE group_members SET is_admin = ? WHERE group_id = ? AND user_id = ?", admin, groupID, userID); err != nil {
		t.Fatal(err)
	}
}

func setExpires(t *testing.T, db *DB, proposalID string, at time.Time) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), "UPDATE group_proposals SET expires_at = ? WHERE id = ?", at, proposalID); err != nil {
		t.Fatal(err)
	}
}

func noticeCount(t *testing.T, db *DB, key string) int {
	t.Helper()
	return countQ(t, db, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ?", key)
}

func voteRows(t *testing.T, db *DB, proposalID string) []models.GroupProposalVote {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		`SELECT `+voteColumns+` FROM group_proposal_votes WHERE proposal_id = ? ORDER BY admin_user_id`, proposalID)
	if err != nil {
		t.Fatal(err)
	}
	votes, err := scanVotes(rows)
	if err != nil {
		t.Fatal(err)
	}
	return votes
}

// withGroupLocks runs fn in a transaction holding the group lock, the open
// proposals' locks and the users locks of every admin, as the re-evaluation and
// reopen entry points require.
func withGroupLocks(t *testing.T, db *DB, groupID string, fn func(tx *sql.Tx, proposalIDs []string) error) {
	t.Helper()
	ctx := context.Background()
	repo, _ := newPropRepo(db)
	admins, err := NewGroupRepository(db).AdminMemberIDs(ctx, groupID)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Transaction(ctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(ctx, tx, groupID); err != nil {
			return err
		}
		ids, err := repo.LockOpenProposalsTx(ctx, tx, groupID)
		if err != nil {
			return err
		}
		if err := LockUsersTx(ctx, tx, admins...); err != nil {
			return err
		}
		return fn(tx, ids)
	})
	if err != nil {
		t.Fatalf("withGroupLocks: %v", err)
	}
}

// testAction is a configurable action for cases the unban action cannot show.
type testAction struct {
	name        string
	targetType  string
	opts        ActionOptions
	users       []string // returned by LookupUsers
	targetUser  string
	subjectUser string
	recheck     string
	execStatus  string
	execAfter   *time.Time
	execErr     error
	execCount   atomic.Int32
}

func newTestAction(opts ActionOptions) *testAction {
	a := &testAction{name: "test_" + uuid.New().String()[:8], targetType: "thing", opts: opts, execStatus: models.GroupProposalStatusPassed}
	Register(a)
	return a
}

func (a *testAction) Name() string           { return a.name }
func (a *testAction) TargetType() string     { return a.targetType }
func (a *testAction) Options() ActionOptions { return a.opts }
func (a *testAction) LookupUsers(context.Context, string, string) ([]string, error) {
	return append([]string(nil), a.users...), nil
}
func (a *testAction) Prepare(context.Context, *sql.Tx, ProposalInput) (PreparedProposal, error) {
	return PreparedProposal{TargetUserID: a.targetUser, SubjectUserID: a.subjectUser}, nil
}
func (a *testAction) Recheck(context.Context, *sql.Tx, *models.GroupProposal) (string, error) {
	return a.recheck, nil
}
func (a *testAction) Execute(context.Context, *sql.Tx, *models.GroupProposal) (ProposalOutcome, error) {
	a.execCount.Add(1)
	if a.execErr != nil {
		return ProposalOutcome{}, a.execErr
	}
	return ProposalOutcome{Status: a.execStatus, ExecuteAfter: a.execAfter}, nil
}

func testInput(groupID, proposer string, a *testAction) CreateInput {
	return CreateInput{GroupID: groupID, Action: a.name, TargetID: uuid.New().String(), ProposerID: proposer}
}

type stubLoss struct {
	mu    sync.Mutex
	ids   []string
	calls atomic.Int32 // PredictLossTx calls
}

func (s *stubLoss) set(ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = ids
}

func (s *stubLoss) get() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ids...)
}

func (s *stubLoss) PredictLossTx(context.Context, *sql.Tx, *models.GroupProposal) ([]string, error) {
	s.calls.Add(1)
	return s.get(), nil
}
func (s *stubLoss) PredictLoss(context.Context, *models.GroupProposal) ([]string, error) {
	return s.get(), nil
}

type stubFreeze struct{ frozen atomic.Bool }

func (s *stubFreeze) IsFrozenTx(context.Context, *sql.Tx, string) (bool, error) {
	return s.frozen.Load(), nil
}
func (s *stubFreeze) IsFrozen(context.Context, string) (bool, error) { return s.frozen.Load(), nil }

// ---------------------------------------------------------------------------
// Passing, threshold, failing
// ---------------------------------------------------------------------------

func TestProposal_UnbanPasses(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	banned := govUser(t, db, "banned", "")
	banID := propBan(t, db, group, &banned)

	p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
	if p.Status != models.GroupProposalStatusOpen || p.Round != 1 || p.NoticeRound != 1 {
		t.Fatalf("unexpected new proposal: %+v", p)
	}
	if p.SubjectUserID == nil || *p.SubjectUserID != banned || p.TargetUserID != nil {
		t.Fatalf("subject/target: %v %v", p.SubjectUserID, p.TargetUserID)
	}
	if p.OpenKey == nil || *p.OpenKey != group+":"+unbanActionName+":"+banID {
		t.Fatalf("open key: %v", p.OpenKey)
	}
	if p.ExpiresAt == nil || !p.ExpiresAt.Equal(propEpoch.Add(7*24*time.Hour)) {
		t.Fatalf("expires_at: %v", p.ExpiresAt)
	}
	if got := len(voteRows(t, db, p.ID)); got != 1 {
		t.Fatalf("expected the proposer's vote only, got %d", got)
	}
	// It needs one more approval.
	stored := readProp(t, db, p.ID)
	if stored.Status != models.GroupProposalStatusOpen || stored.Reason == nil || *stored.Reason != "please" {
		t.Fatalf("stored: %+v", stored)
	}

	after := mustVote(t, repo, group, p.ID, admins[1], true, 1)
	if after.Status != models.GroupProposalStatusPassed {
		t.Fatalf("status after second approval = %s", after.Status)
	}
	if banExists(t, db, banID) {
		t.Fatal("ban row should be gone")
	}
	closed := readProp(t, db, p.ID)
	if closed.Status != models.GroupProposalStatusPassed || closed.ResolvedAt == nil {
		t.Fatalf("closed: %+v", closed)
	}
	if closed.Reason != nil || closed.Payload != nil || closed.ExpectedValue != nil || closed.TargetFingerprint != nil ||
		closed.OpenKey != nil || closed.PredictedLossChatIDs != nil || closed.StatusReason != nil {
		t.Fatalf("closed proposal keeps data: %+v", closed)
	}
	if closed.Action != unbanActionName || closed.TargetID == nil || *closed.TargetID != banID || closed.SubjectUserID == nil {
		t.Fatalf("closed proposal lost its identity: %+v", closed)
	}
	// The action's own history entry names the admin whose vote ran it.
	var actor *string
	if err := db.QueryRowContext(context.Background(),
		`SELECT actor_user_id FROM group_history WHERE proposal_id = ? AND action = 'member_unbanned' AND actor_kind = 'admin'`, p.ID).
		Scan(&actor); err != nil || actor == nil || *actor != admins[1] {
		t.Fatalf("member_unbanned history: actor=%v err=%v", actor, err)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE action = ? AND resource_id = ?`, models.AuditActionGroupProposalPassed, p.ID); n != 1 {
		t.Fatalf("passed audit rows = %d", n)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE action = ? AND resource_id = ? AND user_id = ?`, models.AuditActionGroupMemberUnbanned, group, admins[1]); n != 1 {
		t.Fatalf("unban audit rows = %d", n)
	}
}

func TestProposal_Threshold(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)

	t.Run("four admins need three", func(t *testing.T) {
		group := propGroup(t, db, "active")
		admins := propAdmins(t, db, group, 4)
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		if got := mustVote(t, repo, group, p.ID, admins[1], true, 1); got.Status != models.GroupProposalStatusOpen {
			t.Fatalf("two approvals of four: %s", got.Status)
		}
		if got := mustVote(t, repo, group, p.ID, admins[2], true, 1); got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("three approvals of four: %s", got.Status)
		}
	})
	t.Run("two admins need both", func(t *testing.T) {
		group := propGroup(t, db, "active")
		admins := propAdmins(t, db, group, 2)
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		if readProp(t, db, p.ID).Status != models.GroupProposalStatusOpen {
			t.Fatal("one approval of two should not pass")
		}
		if got := mustVote(t, repo, group, p.ID, admins[1], true, 1); got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("two approvals of two: %s", got.Status)
		}
	})
}

func TestProposal_Failing(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)

	t.Run("two rejections fail", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		if got := mustVote(t, repo, group, p.ID, admins[1], false, 1); got.Status != models.GroupProposalStatusOpen {
			t.Fatalf("one rejection of three: %s", got.Status)
		}
		got := mustVote(t, repo, group, p.ID, admins[2], false, 1)
		if got.Status != models.GroupProposalStatusFailed || got.StatusReason == nil || *got.StatusReason != models.GroupProposalReasonRejected {
			t.Fatalf("two rejections: %s %v", got.Status, got.StatusReason)
		}
		if !banExists(t, db, banID) {
			t.Fatal("ban must remain")
		}
	})

	t.Run("shortage alone never fails", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		for _, id := range admins[1:] {
			if _, err := db.ExecContext(context.Background(), "UPDATE users SET is_blocked = TRUE WHERE id = ?", id); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			for _, id := range admins[1:] {
				_, _ = db.ExecContext(context.Background(), "UPDATE users SET is_blocked = FALSE WHERE id = ?", id)
			}
		})
		withGroupLocks(t, db, group, func(tx *sql.Tx, ids []string) error {
			return repo.ReevaluateGroupTx(context.Background(), tx, group, ids)
		})
		if got := readProp(t, db, p.ID); got.Status != models.GroupProposalStatusOpen {
			t.Fatalf("shortage should not fail the proposal: %s", got.Status)
		}
	})
}

func TestProposal_ReevaluateNeverPasses(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 4)
	banID := propBan(t, db, group, nil)
	p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
	mustVote(t, repo, group, p.ID, admins[1], true, 1)

	// Re-evaluation holds no lock on the proposal's own users rows, so it must not
	// call the lost-key calculator, whose contract assumes them.
	loss := &stubLoss{}
	repo.SetLostKeyCalculator(loss)
	before := loss.calls.Load()

	setAdmin(t, db, group, admins[3], false)
	withGroupLocks(t, db, group, func(tx *sql.Tx, ids []string) error {
		if !slices.Contains(ids, p.ID) {
			t.Fatalf("LockOpenProposalsTx returned %v", ids)
		}
		return repo.ReevaluateGroupTx(context.Background(), tx, group, ids)
	})
	if got := readProp(t, db, p.ID); got.Status != models.GroupProposalStatusOpen {
		t.Fatalf("re-evaluation must not pass: %s", got.Status)
	}
	if n := loss.calls.Load(); n != before {
		t.Fatalf("re-evaluation called PredictLossTx %d times", n-before)
	}
	if got := mustVote(t, repo, group, p.ID, admins[1], true, 1); got.Status != models.GroupProposalStatusPassed {
		t.Fatalf("reaffirmation with threshold 2: %s", got.Status)
	}
}

func TestProposal_RemovedAdminApprovalStopsCounting(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	banID := propBan(t, db, group, nil)
	p := mustCreate(t, repo, unbanInput(group, admins[0], banID))

	setAdmin(t, db, group, admins[0], false)
	if got := mustVote(t, repo, group, p.ID, admins[1], true, 1); got.Status != models.GroupProposalStatusOpen {
		t.Fatalf("removed proposer's approval must not count: %s", got.Status)
	}
	if got := mustVote(t, repo, group, p.ID, admins[2], true, 1); got.Status != models.GroupProposalStatusPassed {
		t.Fatalf("two remaining admins: %s", got.Status)
	}
}

func TestProposal_NoExecutionOutsideOpen(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 4)
	action := newTestAction(ActionOptions{})
	action.execStatus = models.GroupProposalStatusAwaitingAcceptance

	p := mustCreate(t, repo, testInput(group, admins[0], action))
	mustVote(t, repo, group, p.ID, admins[1], true, 1)
	got := mustVote(t, repo, group, p.ID, admins[2], true, 1)
	if got.Status != models.GroupProposalStatusAwaitingAcceptance || action.execCount.Load() != 1 {
		t.Fatalf("status %s, executions %d", got.Status, action.execCount.Load())
	}
	if got.OpenKey == nil {
		t.Fatal("open_key must be kept while awaiting acceptance")
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_status_changed'`, p.ID); n != 1 {
		t.Fatalf("status_changed history rows = %d", n)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ?`, p.ID, models.AuditActionGroupProposalStatusChanged); n != 1 {
		t.Fatalf("status_changed audit rows = %d", n)
	}

	got = mustVote(t, repo, group, p.ID, admins[3], true, 1)
	if got.Status != models.GroupProposalStatusAwaitingAcceptance || action.execCount.Load() != 1 {
		t.Fatalf("further approval: status %s, executions %d", got.Status, action.execCount.Load())
	}
	if len(voteRows(t, db, p.ID)) != 4 {
		t.Fatal("the further approval must be recorded")
	}

	// Rejections meeting the failure formula still fail it: V=4, T=3, so 2 rejections.
	mustVote(t, repo, group, p.ID, admins[3], false, 1)
	got = mustVote(t, repo, group, p.ID, admins[1], false, 1)
	if got.Status != models.GroupProposalStatusFailed || got.StatusReason == nil || *got.StatusReason != models.GroupProposalReasonRejected {
		t.Fatalf("rejections in awaiting_acceptance: %s %v", got.Status, got.StatusReason)
	}
}

func TestProposal_ProposeAgainstYourself(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	action := newTestAction(ActionOptions{})
	action.targetUser = admins[0]
	action.users = []string{admins[0]}

	_, err := repo.Create(context.Background(), testInput(group, admins[0], action), nil)
	if !errors.Is(err, ErrNotEligibleAdmin) {
		t.Fatalf("expected ErrNotEligibleAdmin, got %v", err)
	}
	if n := countQ(t, db, "SELECT COUNT(*) FROM group_proposals WHERE group_id = ?", group); n != 0 {
		t.Fatalf("recorded %d proposals", n)
	}
	if n := countQ(t, db, "SELECT COUNT(*) FROM group_history WHERE group_id = ?", group); n != 0 {
		t.Fatalf("recorded %d history rows", n)
	}
}

func TestProposal_ScheduledNeverExpires(t *testing.T) {
	db := testDB(t)
	repo, clock := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	action := newTestAction(ActionOptions{})
	action.execStatus = models.GroupProposalStatusScheduled
	after := propEpoch.Add(30 * 24 * time.Hour)
	action.execAfter = &after

	p := mustCreate(t, repo, testInput(group, admins[0], action))
	got := mustVote(t, repo, group, p.ID, admins[1], true, 1)
	if got.Status != models.GroupProposalStatusScheduled || got.ExecuteAfter == nil || !got.ExecuteAfter.Equal(after) {
		t.Fatalf("scheduled: %+v", got)
	}

	clock.add(8 * 24 * time.Hour)
	n, err := repo.ExpireDue(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("ExpireDue = %d, %v", n, err)
	}
	if readProp(t, db, p.ID).Status != models.GroupProposalStatusScheduled {
		t.Fatal("scheduled proposal must not expire")
	}
	open, err := repo.ListForViewer(context.Background(), group, admins[2], false, 0)
	if err != nil || len(open) != 1 || open[0].Proposal.Status != models.GroupProposalStatusScheduled {
		t.Fatalf("open list: %v %+v", err, open)
	}
	closed, err := repo.ListForViewer(context.Background(), group, admins[2], true, 0)
	if err != nil || len(closed) != 0 {
		t.Fatalf("closed list: %v %+v", err, closed)
	}
	view, err := repo.GetForViewer(context.Background(), group, p.ID, admins[2])
	if err != nil || view.Proposal.Status != models.GroupProposalStatusScheduled {
		t.Fatalf("get: %v", err)
	}
}

func TestProposal_UnwinnableRefusal(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 2)

	action := newTestAction(ActionOptions{})
	action.targetUser = admins[1]
	action.users = []string{admins[1]}
	_, err := repo.Create(context.Background(), testInput(group, admins[0], action), nil)
	if !errors.Is(err, ErrCannotReachThreshold) {
		t.Fatalf("expected ErrCannotReachThreshold, got %v", err)
	}

	lenient := newTestAction(ActionOptions{AllowUnwinnable: true})
	lenient.targetUser = admins[1]
	lenient.users = []string{admins[1]}
	p := mustCreate(t, repo, testInput(group, admins[0], lenient))
	if p.Status != models.GroupProposalStatusOpen || p.TargetUserID == nil || *p.TargetUserID != admins[1] {
		t.Fatalf("unwinnable proposal: %+v", p)
	}
}

func TestProposal_Provisional(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "provisional")
	admins := propAdmins(t, db, group, 3)
	banID := propBan(t, db, group, nil)
	_, err := repo.Create(context.Background(), unbanInput(group, admins[0], banID), nil)
	if !errors.Is(err, ErrGroupNotActive) {
		t.Fatalf("expected ErrGroupNotActive, got %v", err)
	}
}

func TestProposal_InputErrors(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	banID := propBan(t, db, group, nil)
	ctx := context.Background()

	if _, err := repo.Create(ctx, CreateInput{GroupID: group, Action: "nope", TargetID: banID, ProposerID: admins[0]}, nil); !errors.Is(err, ErrUnknownAction) {
		t.Fatalf("unknown action: %v", err)
	}
	in := unbanInput(group, admins[0], banID)
	in.Reason = strings.Repeat("é", 1001)
	if _, err := repo.Create(ctx, in, nil); !errors.Is(err, ErrInvalidProposal) {
		t.Fatalf("long reason: %v", err)
	}
	var pre *ProposalPreconditionError
	if _, err := repo.Create(ctx, unbanInput(group, admins[0], uuid.New().String()), nil); !errors.As(err, &pre) || pre.Code != "ban_not_found" {
		t.Fatalf("missing ban: %v", err)
	}
	outsider := govUser(t, db, "outsider", "")
	if _, err := repo.Create(ctx, unbanInput(group, outsider, banID), nil); !errors.Is(err, ErrNotEligibleAdmin) {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := repo.Create(ctx, unbanInput(uuid.New().String(), admins[0], banID), nil); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("missing group: %v", err)
	}
	confirmErr := errors.New("bad password")
	if _, err := repo.Create(ctx, unbanInput(group, admins[0], banID), func(*LockedUserAuth) error { return confirmErr }); !errors.Is(err, confirmErr) {
		t.Fatalf("confirm error: %v", err)
	}
	if _, err := vote(repo, group, "", admins[0], true, 1); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("empty proposal id on vote: %v", err)
	}
	if err := repo.Cancel(ctx, group, "", admins[0]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("empty proposal id on cancel: %v", err)
	}
	if n := countQ(t, db, "SELECT COUNT(*) FROM group_proposals WHERE group_id = ?", group); n != 0 {
		t.Fatalf("recorded %d proposals", n)
	}
}

func TestProposal_CanonicalIDs(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	banID := propBan(t, db, group, nil)

	p := mustCreate(t, repo, unbanInput(strings.ToUpper(group), strings.ToUpper(admins[0]), strings.ToUpper(banID)))
	if p.GroupID != group || p.ProposedBy == nil || *p.ProposedBy != admins[0] || *p.TargetID != banID {
		t.Fatalf("stored IDs not canonical: %+v", p)
	}
	if _, err := repo.GetForViewer(context.Background(), group, strings.ToUpper(p.ID), admins[1]); err != nil {
		t.Fatalf("get with upper-case id: %v", err)
	}
	got := mustVote(t, repo, group, p.ID, strings.ToUpper(admins[1]), true, 1)
	if got.Status != models.GroupProposalStatusPassed {
		t.Fatalf("vote with upper-case voter: %s", got.Status)
	}

	// A target whose ID differs only in case is still excluded from voting and reading.
	action := newTestAction(ActionOptions{})
	action.targetUser = strings.ToUpper(admins[2])
	action.users = []string{admins[2]}
	tp := mustCreate(t, repo, testInput(group, admins[0], action))
	if tp.TargetUserID == nil || *tp.TargetUserID != admins[2] {
		t.Fatalf("target not canonical: %v", tp.TargetUserID)
	}
	if _, err := vote(repo, group, tp.ID, admins[2], true, 1); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("target voting: %v", err)
	}
	if _, err := repo.GetForViewer(context.Background(), group, tp.ID, admins[2]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("target reading: %v", err)
	}
	if n := noticeCount(t, db, "proposal_vote:"+tp.ID+":1"); n != 1 {
		t.Fatalf("vote_needed notices = %d, want 1 (the non-target other admin)", n)
	}
}

// ---------------------------------------------------------------------------
// Limits
// ---------------------------------------------------------------------------

func TestProposal_OpenLimit(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	// One open proposal in another group counts toward the same proposer's limit.
	other := propGroup(t, db, "active")
	govMember(t, db, other, admins[0], true)
	propAdmins(t, db, other, 2)
	op := mustCreate(t, repo, unbanInput(other, admins[0], propBan(t, db, other, nil)))

	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil))).ID)
	}
	sixthBan := propBan(t, db, group, nil)
	if _, err := repo.Create(ctx, unbanInput(group, admins[0], sixthBan), nil); !errors.Is(err, ErrOpenProposalLimit) {
		t.Fatalf("sixth proposal: %v", err)
	}
	// Another admin is not limited by the first one's proposals.
	mustCreate(t, repo, unbanInput(group, admins[1], propBan(t, db, group, nil)))

	// An exempt action is not refused and does not count.
	exempt := newTestAction(ActionOptions{ExemptFromOpenLimit: true})
	ep := mustCreate(t, repo, testInput(group, admins[0], exempt))
	if ep.CountsTowardLimit {
		t.Fatal("exempt proposal must have counts_toward_limit = false")
	}
	if _, err := repo.Create(ctx, unbanInput(group, admins[0], sixthBan), nil); !errors.Is(err, ErrOpenProposalLimit) {
		t.Fatalf("still five counting: %v", err)
	}

	// A proposal past expires_at but not yet closed does not count, including one in another group.
	setExpires(t, db, op.ID, propEpoch.Add(-time.Second))
	created := mustCreate(t, repo, unbanInput(group, admins[0], sixthBan))
	if created.Status != models.GroupProposalStatusOpen {
		t.Fatalf("after the other group's expiry: %s", created.Status)
	}
	if got := readProp(t, db, op.ID); got.Status != models.GroupProposalStatusOpen {
		t.Fatalf("the other group's proposal is left alone: %s", got.Status)
	}
	// Five counting again. Expiring one in this group frees a slot and closes it in that transaction.
	seventhBan := propBan(t, db, group, nil)
	if _, err := repo.Create(ctx, unbanInput(group, admins[0], seventhBan), nil); !errors.Is(err, ErrOpenProposalLimit) {
		t.Fatalf("seventh: %v", err)
	}
	setExpires(t, db, ids[0], propEpoch.Add(-time.Second))
	mustCreate(t, repo, unbanInput(group, admins[0], seventhBan))
	if got := readProp(t, db, ids[0]); got.Status != models.GroupProposalStatusExpired {
		t.Fatalf("the expired proposal of this group should have been closed in that transaction: %s", got.Status)
	}
}

func TestProposal_DuplicateTarget(t *testing.T) {
	db := testDB(t)
	repo, clock := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	banID := propBan(t, db, group, nil)

	first := mustCreate(t, repo, unbanInput(group, admins[0], banID))
	var exists *ProposalExistsError
	_, err := repo.Create(context.Background(), unbanInput(group, admins[1], banID), nil)
	if !errors.As(err, &exists) || exists.ID != first.ID {
		t.Fatalf("second proposal for the same ban: %v", err)
	}

	clock.add(7*24*time.Hour + time.Second)
	second := mustCreate(t, repo, unbanInput(group, admins[1], banID))
	if second.ID == first.ID || second.Status != models.GroupProposalStatusOpen {
		t.Fatalf("second: %+v", second)
	}
	got := readProp(t, db, first.ID)
	if got.Status != models.GroupProposalStatusExpired || got.OpenKey != nil || got.ResolvedAt == nil {
		t.Fatalf("first should be expired: %+v", got)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_expired' AND actor_kind = 'system'`, first.ID); n != 1 {
		t.Fatalf("expired history rows = %d", n)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ? AND user_id IS NULL`, first.ID, models.AuditActionGroupProposalExpired); n != 1 {
		t.Fatalf("expired audit rows = %d", n)
	}
}

func TestProposal_RepeatLimit(t *testing.T) {
	db := testDB(t)
	repo, clock := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	expectLimited := func(t *testing.T, in CreateInput, until time.Time) {
		t.Helper()
		var rl *RepeatLimitedError
		_, err := repo.Create(ctx, in, nil)
		if !errors.As(err, &rl) {
			t.Fatalf("expected RepeatLimitedError, got %v", err)
		}
		if !rl.Until.Equal(until) {
			t.Fatalf("until = %v, want %v", rl.Until, until)
		}
	}

	t.Run("rejected by votes", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		mustVote(t, repo, group, p.ID, admins[1], false, 1)
		mustVote(t, repo, group, p.ID, admins[2], false, 1)
		resolved := *readProp(t, db, p.ID).ResolvedAt
		expectLimited(t, unbanInput(group, admins[0], banID), resolved.Add(7*24*time.Hour))
		// Another admin can propose it at once.
		other := mustCreate(t, repo, unbanInput(group, admins[1], banID))
		if err := repo.Cancel(ctx, group, other.ID, admins[1]); err != nil {
			t.Fatal(err)
		}
		clock.set(resolved.Add(7*24*time.Hour - time.Second))
		expectLimited(t, unbanInput(group, admins[0], banID), resolved.Add(7*24*time.Hour))
		clock.set(resolved.Add(7*24*time.Hour + time.Second))
		mustCreate(t, repo, unbanInput(group, admins[0], banID))
		clock.set(propEpoch)
	})

	t.Run("cancelled by proposer", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		if err := repo.Cancel(ctx, group, p.ID, admins[0]); err != nil {
			t.Fatal(err)
		}
		expectLimited(t, unbanInput(group, admins[0], banID), propEpoch.Add(7*24*time.Hour))
		mustCreate(t, repo, unbanInput(group, admins[1], banID))
	})

	t.Run("precondition failed repeats at once", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		if _, err := db.ExecContext(ctx, "DELETE FROM group_blocked_users WHERE id = ?", banID); err != nil {
			t.Fatal(err)
		}
		got := mustVote(t, repo, group, p.ID, admins[1], true, 1)
		if got.Status != models.GroupProposalStatusFailed || got.StatusReason == nil || *got.StatusReason != models.GroupProposalReasonPreconditionFailed {
			t.Fatalf("recheck failure: %s %v", got.Status, got.StatusReason)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO group_blocked_users (id, group_id, user_id, email_fingerprint, orphaned_at) VALUES (?, ?, NULL, 'fp', NOW())", banID, group); err != nil {
			t.Fatal(err)
		}
		mustCreate(t, repo, unbanInput(group, admins[0], banID))
	})

	t.Run("expected value changed repeats at once", func(t *testing.T) {
		action := newTestAction(ActionOptions{})
		action.recheck = models.GroupProposalReasonExpectedValueChanged
		in := testInput(group, admins[0], action)
		p := mustCreate(t, repo, in)
		got := mustVote(t, repo, group, p.ID, admins[1], true, 1)
		if got.Status != models.GroupProposalStatusFailed || *got.StatusReason != models.GroupProposalReasonExpectedValueChanged {
			t.Fatalf("recheck failure: %s %v", got.Status, got.StatusReason)
		}
		mustCreate(t, repo, in)
	})

	t.Run("expired repeats at once", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		setExpires(t, db, p.ID, propEpoch.Add(-time.Second))
		if _, err := repo.ExpireDue(ctx); err != nil {
			t.Fatal(err)
		}
		if readProp(t, db, p.ID).Status != models.GroupProposalStatusExpired {
			t.Fatal("job should have expired it")
		}
		mustCreate(t, repo, unbanInput(group, admins[0], banID))
	})

	t.Run("cancel past expiry closes as expired, no limit", func(t *testing.T) {
		banID := propBan(t, db, group, nil)
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		setExpires(t, db, p.ID, propEpoch.Add(-time.Second))
		if err := repo.Cancel(ctx, group, p.ID, admins[0]); !errors.Is(err, ErrProposalClosed) {
			t.Fatalf("cancel past expiry: %v", err)
		}
		if got := readProp(t, db, p.ID); got.Status != models.GroupProposalStatusExpired || got.StatusReason != nil {
			t.Fatalf("should be expired: %s %v", got.Status, got.StatusReason)
		}
		mustCreate(t, repo, unbanInput(group, admins[0], banID))
	})
}

// ---------------------------------------------------------------------------
// Lock set
// ---------------------------------------------------------------------------

func TestProposal_LockSetRetry(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	ctx := context.Background()

	t.Run("admin flag cleared on first attempt", func(t *testing.T) {
		admins := propAdmins(t, db, group, 4)
		defer func() {
			for _, id := range admins {
				_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group, id)
			}
		}()
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		var attempts atomic.Int32
		repo.testAfterLookup = func(attempt int) {
			attempts.Add(1)
			if attempt == 1 {
				setAdmin(t, db, group, admins[3], false)
			}
		}
		defer func() { repo.testAfterLookup = nil }()
		got := mustVote(t, repo, group, p.ID, admins[1], true, 1)
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		// Threshold is now 2 of 3, so the proposal passed with the new set.
		if got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("status = %s", got.Status)
		}
	})

	t.Run("admin hard-deleted on first attempt", func(t *testing.T) {
		admins := propAdmins(t, db, group, 4)
		defer func() {
			for _, id := range admins {
				_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group, id)
			}
		}()
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		var attempts atomic.Int32
		repo.testAfterLookup = func(attempt int) {
			attempts.Add(1)
			if attempt == 1 {
				if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", admins[3]); err != nil {
					t.Error(err)
				}
			}
		}
		defer func() { repo.testAfterLookup = nil }()
		got := mustVote(t, repo, group, p.ID, admins[1], true, 1)
		if attempts.Load() != 2 || got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("attempts = %d, status = %s", attempts.Load(), got.Status)
		}
	})

	t.Run("set changes on every attempt", func(t *testing.T) {
		admins := propAdmins(t, db, group, 4)
		defer func() {
			for _, id := range admins {
				_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group, id)
			}
		}()
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		var attempts atomic.Int32
		repo.testAfterLookup = func(attempt int) {
			attempts.Add(1)
			setAdmin(t, db, group, admins[3], attempt%2 == 0)
		}
		defer func() { repo.testAfterLookup = nil }()
		_, err := vote(repo, group, p.ID, admins[1], true, 1)
		if !errors.Is(err, ErrBusy) || attempts.Load() != 3 {
			t.Fatalf("err = %v, attempts = %d", err, attempts.Load())
		}
		if len(voteRows(t, db, p.ID)) != 1 {
			t.Fatal("no vote may be recorded")
		}
	})

	t.Run("create re-runs the lookup when the subject is hard-deleted", func(t *testing.T) {
		admins := propAdmins(t, db, group, 3)
		defer func() {
			for _, id := range admins {
				_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group, id)
			}
		}()
		banned := govUser(t, db, "banned", "")
		banID := propBan(t, db, group, &banned)
		var attempts atomic.Int32
		repo.testAfterLookup = func(attempt int) {
			attempts.Add(1)
			if attempt == 1 {
				if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", banned); err != nil {
					t.Error(err)
				}
			}
		}
		defer func() { repo.testAfterLookup = nil }()
		p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
		if attempts.Load() != 2 || p.SubjectUserID != nil {
			t.Fatalf("attempts = %d, subject = %v", attempts.Load(), p.SubjectUserID)
		}
	})

	t.Run("caller hard-deleted", func(t *testing.T) {
		admins := propAdmins(t, db, group, 3)
		defer func() {
			for _, id := range admins {
				_, _ = db.ExecContext(ctx, "DELETE FROM group_members WHERE group_id = ? AND user_id = ?", group, id)
			}
		}()
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		repo.testAfterLookup = func(attempt int) {
			if attempt == 1 {
				if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", admins[1]); err != nil {
					t.Error(err)
				}
			}
		}
		defer func() { repo.testAfterLookup = nil }()
		if _, err := vote(repo, group, p.ID, admins[1], true, 1); !errors.Is(err, ErrProposalCallerGone) {
			t.Fatalf("err = %v", err)
		}
	})
}

// ---------------------------------------------------------------------------
// Rounds
// ---------------------------------------------------------------------------

func TestProposal_Rounds(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 5)
	ctx := context.Background()
	banID := propBan(t, db, group, nil)
	p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
	mustVote(t, repo, group, p.ID, admins[1], true, 1)
	mustVote(t, repo, group, p.ID, admins[2], false, 1)

	reopen := func(reason ReopenReason) {
		t.Helper()
		withGroupLocks(t, db, group, func(tx *sql.Tx, _ []string) error {
			return repo.ReopenTx(ctx, tx, p.ID, reason)
		})
	}

	reopen(ReopenContentChanged)
	got := readProp(t, db, p.ID)
	if got.Round != 2 || got.NoticeRound != 2 {
		t.Fatalf("round %d notice %d", got.Round, got.NoticeRound)
	}
	votes := voteRows(t, db, p.ID)
	if len(votes) != 1 || votes[0].Approve || votes[0].AdminUserID != admins[2] {
		t.Fatalf("after content change: %+v", votes)
	}
	if n := noticeCount(t, db, "proposal_vote:"+p.ID+":2"); n != 5 {
		t.Fatalf("round-2 notices = %d", n)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_reopened'`, p.ID); n != 1 {
		t.Fatalf("reopened history rows = %d", n)
	}
	if _, err := vote(repo, group, p.ID, admins[3], true, 1); !errors.Is(err, ErrRoundMismatch) {
		t.Fatalf("old round: %v", err)
	}
	mustVote(t, repo, group, p.ID, admins[3], true, 2)

	reopen(ReopenFreezeOrAdminChange)
	got = readProp(t, db, p.ID)
	if got.Round != 2 || got.NoticeRound != 3 {
		t.Fatalf("round %d notice %d", got.Round, got.NoticeRound)
	}
	if votes = voteRows(t, db, p.ID); len(votes) != 2 {
		t.Fatalf("approvals must be kept: %+v", votes)
	}

	// Reopening a closed proposal is refused and changes nothing.
	mustVote(t, repo, group, p.ID, admins[4], true, 2)
	if got = mustVote(t, repo, group, p.ID, admins[0], true, 2); got.Status != models.GroupProposalStatusPassed {
		t.Fatalf("status %s", got.Status)
	}
	withGroupLocks(t, db, group, func(tx *sql.Tx, _ []string) error {
		if err := repo.ReopenTx(ctx, tx, p.ID, ReopenContentChanged); !errors.Is(err, ErrProposalClosed) {
			t.Errorf("reopen closed: %v", err)
		}
		return nil
	})
	if len(voteRows(t, db, p.ID)) != 4 {
		t.Fatal("votes of a passed proposal must survive")
	}
}

// TestProposal_ReopenLocksOnlyVotingSet: ReopenTx finds the voting set itself but
// takes no users locks, so it neither waits on nor holds an ineligible admin's
// row, and it sees an admin who became eligible before the caller took its locks.
func TestProposal_ReopenLocksOnlyVotingSet(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	blocked := govUser(t, db, "blockedadmin", ", is_blocked")
	govMember(t, db, group, blocked, true)
	ctx := context.Background()
	p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))

	// Another transaction holds the ineligible admin's row throughout the reopen.
	holder, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if err := LockUsersTx(ctx, holder, blocked); err != nil {
		t.Fatal(err)
	}

	tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = db.Transaction(tctx, func(tx *sql.Tx) error {
		if err := LockGroupsTx(tctx, tx, group); err != nil {
			return err
		}
		if _, err := repo.LockOpenProposalsTx(tctx, tx, group); err != nil {
			return err
		}
		if err := LockUsersTx(tctx, tx, admins...); err != nil {
			return err
		}
		if err := repo.ReopenTx(tctx, tx, p.ID, ReopenFreezeOrAdminChange); err != nil {
			return err
		}
		// While the reopen transaction is still open, a third transaction can take
		// the ineligible admin's row: the reopen holds no lock on it.
		_ = holder.Rollback()
		third, err := db.BeginTx(tctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = third.Rollback() }()
		return LockUsersTx(tctx, third, blocked)
	})
	if err != nil {
		t.Fatalf("reopen with an ineligible admin's row held elsewhere: %v", err)
	}
	key := "proposal_vote:" + p.ID + ":2"
	if n := noticeCount(t, db, key); n != 3 {
		t.Fatalf("round-2 notices = %d, want the 3 eligible admins", n)
	}
	if n := countQ(t, db, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ? AND user_id = ?", key, blocked); n != 0 {
		t.Fatal("the ineligible admin must get no notice")
	}

	// An admin unblocked before the caller takes its locks is in the voting set
	// the reopen notifies.
	if _, err := db.ExecContext(ctx, "UPDATE users SET is_blocked = FALSE WHERE id = ?", blocked); err != nil {
		t.Fatal(err)
	}
	withGroupLocks(t, db, group, func(tx *sql.Tx, _ []string) error {
		return repo.ReopenTx(ctx, tx, p.ID, ReopenFreezeOrAdminChange)
	})
	key = "proposal_vote:" + p.ID + ":3"
	if n := noticeCount(t, db, key); n != 4 {
		t.Fatalf("round-3 notices = %d, want all 4 eligible admins", n)
	}
	if n := countQ(t, db, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ? AND user_id = ?", key, blocked); n != 1 {
		t.Fatal("the newly eligible admin must be notified")
	}
}

// ---------------------------------------------------------------------------
// Lost keys and freezes
// ---------------------------------------------------------------------------

func TestProposal_LostKeys(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	loss := &stubLoss{}
	repo.SetLostKeyCalculator(loss)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	t.Run("unacknowledged loss is refused", func(t *testing.T) {
		loss.set("chat-a")
		in := unbanInput(group, admins[0], propBan(t, db, group, nil))
		var lw *LossWarningChangedError
		if _, err := repo.Create(ctx, in, nil); !errors.As(err, &lw) || !slices.Equal(lw.Predicted, []string{"chat-a"}) {
			t.Fatalf("create without acknowledgement: %v", err)
		}
		if n := countQ(t, db, "SELECT COUNT(*) FROM group_proposals WHERE group_id = ?", group); n != 0 {
			t.Fatalf("recorded %d proposals", n)
		}
		in.AcknowledgedLoss = []string{"chat-a"}
		p := mustCreate(t, repo, in)
		if !slices.Equal(p.PredictedLossChatIDs, []string{"chat-a"}) {
			t.Fatalf("predicted: %v", p.PredictedLossChatIDs)
		}
		if _, err := vote(repo, group, p.ID, admins[1], true, 1); !errors.As(err, &lw) {
			t.Fatalf("approve without acknowledgement: %v", err)
		}
		if len(voteRows(t, db, p.ID)) != 1 {
			t.Fatal("refused approval must write nothing")
		}
		if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_approved'`, p.ID); n != 0 {
			t.Fatalf("refused approval wrote %d history rows", n)
		}
		_ = repo.Cancel(ctx, group, p.ID, admins[0])
	})

	t.Run("set grows", func(t *testing.T) {
		loss.set("chat-a")
		in := unbanInput(group, admins[1], propBan(t, db, group, nil))
		in.AcknowledgedLoss = []string{"chat-a"}
		p := mustCreate(t, repo, in)

		loss.set("chat-a", "chat-b")
		got := mustVote(t, repo, group, p.ID, admins[2], true, 1, "chat-b", "chat-a")
		if got.Status != models.GroupProposalStatusOpen {
			t.Fatalf("final vote must not pass while the earlier approval no longer counts: %s", got.Status)
		}
		if got.NoticeRound != 2 || got.Round != 1 {
			t.Fatalf("notice round %d, round %d", got.NoticeRound, got.Round)
		}
		if !slices.Equal(got.PredictedLossChatIDs, []string{"chat-a", "chat-b"}) {
			t.Fatalf("predicted: %v", got.PredictedLossChatIDs)
		}
		if n := noticeCount(t, db, "proposal_vote:"+p.ID+":2"); n != 3 {
			t.Fatalf("new vote_needed rows = %d", n)
		}
		view, err := repo.GetForViewer(ctx, group, p.ID, admins[0])
		if err != nil || view.Approvals != 1 {
			t.Fatalf("counting approvals = %d (%v)", view.Approvals, err)
		}
		got = mustVote(t, repo, group, p.ID, admins[1], true, 1, "chat-a", "chat-b")
		if got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("after reaffirmation: %s", got.Status)
		}
	})

	t.Run("set shrinks", func(t *testing.T) {
		loss.set("chat-a", "chat-b")
		in := unbanInput(group, admins[0], propBan(t, db, group, nil))
		in.AcknowledgedLoss = []string{"chat-a", "chat-b"}
		p := mustCreate(t, repo, in)
		loss.set("chat-a")
		got := mustVote(t, repo, group, p.ID, admins[1], true, 1, "chat-a")
		if got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("status %s", got.Status)
		}
		if n := noticeCount(t, db, "proposal_vote:"+p.ID+":2"); n != 0 {
			t.Fatalf("no new vote_needed rows expected, got %d", n)
		}
		var predicted *string
		if err := db.QueryRowContext(ctx, "SELECT predicted_loss_chat_ids FROM group_proposals WHERE id = ?", p.ID).Scan(&predicted); err != nil {
			t.Fatal(err)
		}
		if predicted != nil {
			t.Fatalf("predicted_loss_chat_ids should be NULL after closing, got %s", *predicted)
		}
	})

	t.Run("rejection leaves an unchanged prediction", func(t *testing.T) {
		loss.set("chat-a")
		in := unbanInput(group, admins[0], propBan(t, db, group, nil))
		in.AcknowledgedLoss = []string{"chat-a"}
		p := mustCreate(t, repo, in)
		got := mustVote(t, repo, group, p.ID, admins[1], false, 1)
		if got.Status != models.GroupProposalStatusOpen || !slices.Equal(got.PredictedLossChatIDs, []string{"chat-a"}) || got.NoticeRound != 1 {
			t.Fatalf("after rejection: %+v", got)
		}
	})

	t.Run("no reopen when nothing stopped counting", func(t *testing.T) {
		loss.set("chat-a")
		in := unbanInput(group, admins[0], propBan(t, db, group, nil))
		in.AcknowledgedLoss = []string{"chat-a"}
		p := mustCreate(t, repo, in)
		loss.set("chat-a", "chat-b")
		mustVote(t, repo, group, p.ID, admins[1], false, 1) // the proposer's approval stops counting: notice round 2
		if got := readProp(t, db, p.ID); got.NoticeRound != 2 {
			t.Fatalf("notice round %d", got.NoticeRound)
		}
		loss.set("chat-b")
		mustVote(t, repo, group, p.ID, admins[2], false, 1) // the approval was already not counting: no reopen
		if got := readProp(t, db, p.ID); got.NoticeRound != 2 {
			t.Fatalf("notice round %d, want 2", got.NoticeRound)
		}
	})
}

func TestProposal_Freeze(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	freeze := &stubFreeze{}
	repo.SetGroupFreezeChecker(freeze)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)

	p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
	freeze.frozen.Store(true)
	got := mustVote(t, repo, group, p.ID, admins[1], true, 1)
	if got.Status != models.GroupProposalStatusOpen {
		t.Fatalf("nothing passes while frozen: %s", got.Status)
	}
	votes := voteRows(t, db, p.ID)
	if len(votes) != 2 || !votes[slices.IndexFunc(votes, func(v models.GroupProposalVote) bool { return v.AdminUserID == admins[1] })].GivenWhileFrozen {
		t.Fatalf("votes: %+v", votes)
	}
	freeze.frozen.Store(false)
	// The frozen approval does not count after the freeze ends: 1 counting approval.
	view, err := repo.GetForViewer(context.Background(), group, p.ID, admins[2])
	if err != nil || view.Approvals != 1 {
		t.Fatalf("approvals = %d (%v)", view.Approvals, err)
	}
	got = mustVote(t, repo, group, p.ID, admins[2], false, 1)
	if got.Status != models.GroupProposalStatusOpen {
		t.Fatalf("one rejection of three: %s", got.Status)
	}
	// A reaffirmation after the freeze counts and passes the proposal.
	got = mustVote(t, repo, group, p.ID, admins[1], true, 1)
	if got.Status != models.GroupProposalStatusPassed {
		t.Fatalf("after reaffirmation: %s", got.Status)
	}
}

// ---------------------------------------------------------------------------
// Expiry and cancel
// ---------------------------------------------------------------------------

func TestProposal_Expiry(t *testing.T) {
	db := testDB(t)
	repo, clock := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	t.Run("vote after expires_at", func(t *testing.T) {
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		clock.set(propEpoch.Add(7 * 24 * time.Hour)) // exactly at expires_at: expired
		_, err := vote(repo, group, p.ID, admins[1], true, 1)
		if !errors.Is(err, ErrProposalClosed) {
			t.Fatalf("err = %v", err)
		}
		got := readProp(t, db, p.ID)
		if got.Status != models.GroupProposalStatusExpired || got.ResolvedAt == nil || got.OpenKey != nil {
			t.Fatalf("expiry must commit: %+v", got)
		}
		if len(voteRows(t, db, p.ID)) != 1 {
			t.Fatal("the late vote must not be recorded")
		}
		clock.set(propEpoch)
	})

	t.Run("job", func(t *testing.T) {
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		clock.set(propEpoch.Add(7*24*time.Hour - time.Second))
		if n, err := repo.ExpireDue(ctx); err != nil || n != 0 {
			t.Fatalf("too early: %d %v", n, err)
		}
		clock.set(propEpoch.Add(7*24*time.Hour + time.Second))
		if n, err := repo.ExpireDue(ctx); err != nil || n != 1 {
			t.Fatalf("ExpireDue = %d %v", n, err)
		}
		got := readProp(t, db, p.ID)
		if got.Status != models.GroupProposalStatusExpired || got.StatusReason != nil {
			t.Fatalf("job: %+v", got)
		}
		if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_expired' AND actor_kind = 'system' AND actor_user_id IS NULL`, p.ID); n != 1 {
			t.Fatalf("history rows = %d", n)
		}
		if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ? AND user_id IS NULL`, p.ID, models.AuditActionGroupProposalExpired); n != 1 {
			t.Fatalf("audit rows = %d", n)
		}
		clock.set(propEpoch)
	})

	t.Run("listed as closed at microsecond boundary", func(t *testing.T) {
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		clock.set(propEpoch.Add(7*24*time.Hour - time.Microsecond))
		open, err := repo.ListForViewer(ctx, group, admins[1], false, 0)
		if err != nil || len(open) != 1 {
			t.Fatalf("still open: %v %d", err, len(open))
		}
		clock.set(propEpoch.Add(7*24*time.Hour + 500*time.Nanosecond))
		open, err = repo.ListForViewer(ctx, group, admins[1], false, 0)
		if err != nil || len(open) != 0 {
			t.Fatalf("open list past expiry: %v %+v", err, open)
		}
		closed, err := repo.ListForViewer(ctx, group, admins[1], true, 0)
		if err != nil {
			t.Fatal(err)
		}
		idx := slices.IndexFunc(closed, func(v ProposalView) bool { return v.Proposal.ID == p.ID })
		if idx < 0 || closed[idx].Proposal.Status != models.GroupProposalStatusExpired {
			t.Fatalf("closed list: %+v", closed)
		}
		if readProp(t, db, p.ID).Status != models.GroupProposalStatusOpen {
			t.Fatal("reads must not write")
		}
		clock.set(propEpoch)
	})
}

func TestProposal_Cancel(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	banID := propBan(t, db, group, nil)
	p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
	if err := repo.Cancel(ctx, group, p.ID, admins[1]); !errors.Is(err, ErrNotProposer) {
		t.Fatalf("another admin: %v", err)
	}
	// A proposer who is no longer an eligible admin is refused with the same error.
	setAdmin(t, db, group, admins[0], false)
	if err := repo.Cancel(ctx, group, p.ID, admins[0]); !errors.Is(err, ErrNotProposer) {
		t.Fatalf("demoted proposer: %v", err)
	}
	setAdmin(t, db, group, admins[0], true)
	if got := readProp(t, db, p.ID); got.Status != models.GroupProposalStatusOpen {
		t.Fatalf("refused cancel must leave the proposal open: %s", got.Status)
	}
	if err := repo.Cancel(ctx, group, p.ID, admins[0]); err != nil {
		t.Fatalf("proposer: %v", err)
	}
	got := readProp(t, db, p.ID)
	if got.Status != models.GroupProposalStatusCancelled || got.StatusReason == nil || *got.StatusReason != models.GroupProposalReasonCancelledByProposer || got.Reason != nil {
		t.Fatalf("cancelled: %+v", got)
	}
	if err := repo.Cancel(ctx, group, p.ID, admins[0]); !errors.Is(err, ErrProposalClosed) {
		t.Fatalf("cancel again: %v", err)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ? AND user_id = ?`, p.ID, models.AuditActionGroupProposalCancelled, admins[0]); n != 1 {
		t.Fatalf("cancel audit rows = %d", n)
	}

	action := newTestAction(ActionOptions{})
	action.targetUser = admins[2]
	action.users = []string{admins[2]}
	tp := mustCreate(t, repo, testInput(group, admins[0], action))
	if err := repo.Cancel(ctx, group, tp.ID, admins[2]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("target cancelling: %v", err)
	}
	other := propGroup(t, db, "active")
	if err := repo.Cancel(ctx, other, tp.ID, admins[0]); !errors.Is(err, ErrProposalNotFound) {
		t.Fatalf("wrong group: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Races
// ---------------------------------------------------------------------------

// singleConnDB opens a handle with one connection, so its CONNECTION_ID identifies
// every statement a worker runs on it.
func singleConnDB(t *testing.T) (*DB, int64) {
	t.Helper()
	db := testDB(t)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	var cid int64
	if err := db.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&cid); err != nil {
		t.Fatal(err)
	}
	return db, cid
}

// waitForLockWait polls INNODB_TRX every 250 ms until the connection is in LOCK WAIT, failing after 5 s.
func waitForLockWait(t *testing.T, db *DB, cid int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := db.QueryRowContext(context.Background(),
			"SELECT COUNT(*) FROM information_schema.INNODB_TRX WHERE trx_mysql_thread_id = ? AND trx_state = 'LOCK WAIT'", cid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("connection %d never reached LOCK WAIT", cid)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func TestProposal_RaceVoteAgainstExpiry(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for _, voteFirst := range []bool{true, false} {
		name := "job first"
		if voteFirst {
			name = "vote first"
		}
		t.Run(name, func(t *testing.T) {
			repo, _ := newPropRepo(db)
			group := propGroup(t, db, "active")
			admins := propAdmins(t, db, group, 3)
			banID := propBan(t, db, group, nil)
			p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
			expires := *p.ExpiresAt

			dbV, cidV := singleConnDB(t)
			repoV, clockV := newPropRepo(dbV)
			clockV.set(expires.Add(-time.Second))
			dbJ, cidJ := singleConnDB(t)
			repoJ, clockJ := newPropRepo(dbJ)
			clockJ.set(expires.Add(time.Second))

			blocker, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := LockGroupsTx(ctx, blocker, group); err != nil {
				t.Fatal(err)
			}
			voteDone := make(chan error, 1)
			jobDone := make(chan error, 1)
			startVote := func() {
				go func() {
					_, err := vote(repoV, group, p.ID, admins[1], true, 1)
					voteDone <- err
				}()
			}
			startJob := func() {
				go func() {
					_, err := repoJ.ExpireDue(ctx)
					jobDone <- err
				}()
			}
			if voteFirst {
				startVote()
				waitForLockWait(t, db, cidV)
				startJob()
				waitForLockWait(t, db, cidJ)
			} else {
				startJob()
				waitForLockWait(t, db, cidJ)
				startVote()
				waitForLockWait(t, db, cidV)
			}
			_ = blocker.Rollback()
			var verr, jerr error
			select {
			case verr = <-voteDone:
			case <-time.After(15 * time.Second):
				t.Fatal("vote did not finish")
			}
			select {
			case jerr = <-jobDone:
			case <-time.After(15 * time.Second):
				t.Fatal("job did not finish")
			}
			if jerr != nil {
				t.Fatalf("job: %v", jerr)
			}
			got := readProp(t, db, p.ID)
			if voteFirst {
				if verr != nil || got.Status != models.GroupProposalStatusPassed || banExists(t, db, banID) {
					t.Fatalf("vote first: err=%v status=%s ban=%v", verr, got.Status, banExists(t, db, banID))
				}
			} else {
				if !errors.Is(verr, ErrProposalClosed) || got.Status != models.GroupProposalStatusExpired || !banExists(t, db, banID) {
					t.Fatalf("job first: err=%v status=%s ban=%v", verr, got.Status, banExists(t, db, banID))
				}
			}
		})
	}
}

// TestProposal_LateOperationAcrossExpiry: a vote or a cancellation starts before
// expires_at but waits on a lock (the group row, or a users row taken later in the
// sequence) until after it. The engine reads its clock only once it holds every
// lock, so the operation commits the proposal as expired, returns
// ErrProposalClosed, and leaves the ban in place.
func TestProposal_LateOperationAcrossExpiry(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		cancel   bool
		usersRow bool
	}{
		{"vote waits on the group", false, false},
		{"vote waits on a users row", false, true},
		{"cancel waits on the group", true, false},
		{"cancel waits on a users row", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newPropRepo(db)
			group := propGroup(t, db, "active")
			admins := propAdmins(t, db, group, 3)
			banID := propBan(t, db, group, nil)
			p := mustCreate(t, repo, unbanInput(group, admins[0], banID))
			expires := *p.ExpiresAt

			dbW, cidW := singleConnDB(t)
			repoW, clockW := newPropRepo(dbW)
			clockW.set(expires.Add(-time.Second))

			blocker, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback() }()
			if tc.usersRow {
				// A row the operation locks in its users step, after the group and the proposal.
				if err := LockUsersTx(ctx, blocker, admins[2]); err != nil {
					t.Fatal(err)
				}
			} else if err := LockGroupsTx(ctx, blocker, group); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if tc.cancel {
					done <- repoW.Cancel(ctx, group, p.ID, admins[0])
					return
				}
				_, err := vote(repoW, group, p.ID, admins[1], true, 1)
				done <- err
			}()
			waitForLockWait(t, db, cidW)
			// The operation is waiting on the blocker's lock. Expiry passes while it waits.
			clockW.set(expires.Add(time.Second))
			_ = blocker.Rollback()

			var oerr error
			select {
			case oerr = <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("operation did not finish")
			}
			if !errors.Is(oerr, ErrProposalClosed) {
				t.Fatalf("late operation: want ErrProposalClosed, got %v", oerr)
			}
			got := readProp(t, db, p.ID)
			if got.Status != models.GroupProposalStatusExpired || got.StatusReason != nil || got.ResolvedAt == nil || got.OpenKey != nil {
				t.Fatalf("late operation must expire the proposal: %+v", got)
			}
			if !banExists(t, db, banID) {
				t.Fatal("ban must remain after an expired proposal")
			}
			if n := len(voteRows(t, db, p.ID)); n != 1 {
				t.Fatalf("the late vote must not be recorded; votes = %d", n)
			}
			if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_expired'`, p.ID); n != 1 {
				t.Fatalf("proposal_expired history rows = %d", n)
			}
			if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ?
				AND action IN ('proposal_approved', 'proposal_passed', 'proposal_cancelled')`, p.ID); n != 0 {
				t.Fatalf("a late operation records nothing but the expiry; rows = %d", n)
			}
			if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND action = ? AND user_id IS NULL`,
				p.ID, models.AuditActionGroupProposalExpired); n != 1 {
				t.Fatalf("expiry audit rows with a NULL user = %d", n)
			}
		})
	}
}

func TestProposal_RaceTwoFinalApprovals(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	banID := propBan(t, db, group, nil)
	p := mustCreate(t, repo, unbanInput(group, admins[0], banID))

	blocker, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var held string
	if err := blocker.QueryRowContext(ctx, "SELECT id FROM group_proposals WHERE id = ? FOR UPDATE", p.ID).Scan(&held); err != nil {
		t.Fatal(err)
	}

	dbA, cidA := singleConnDB(t)
	repoA, _ := newPropRepo(dbA)
	dbB, cidB := singleConnDB(t)
	repoB, _ := newPropRepo(dbB)
	type result struct {
		p   *models.GroupProposal
		err error
	}
	doneA, doneB := make(chan result, 1), make(chan result, 1)
	go func() {
		got, err := vote(repoA, group, p.ID, admins[1], true, 1)
		doneA <- result{got, err}
	}()
	waitForLockWait(t, db, cidA)
	go func() {
		got, err := vote(repoB, group, p.ID, admins[2], true, 1)
		doneB <- result{got, err}
	}()
	waitForLockWait(t, db, cidB)
	_ = blocker.Rollback()

	var ra, rb result
	select {
	case ra = <-doneA:
	case <-time.After(15 * time.Second):
		t.Fatal("vote A did not finish")
	}
	select {
	case rb = <-doneB:
	case <-time.After(15 * time.Second):
		t.Fatal("vote B did not finish")
	}
	var passed, closed int
	for _, r := range []result{ra, rb} {
		switch {
		case r.err == nil && r.p.Status == models.GroupProposalStatusPassed:
			passed++
		case errors.Is(r.err, ErrProposalClosed):
			closed++
		default:
			t.Fatalf("unexpected result: %+v %v", r.p, r.err)
		}
	}
	if passed != 1 || closed != 1 {
		t.Fatalf("passed=%d closed=%d", passed, closed)
	}
	if banExists(t, db, banID) {
		t.Fatal("ban should be gone")
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'member_unbanned'`, p.ID); n != 1 {
		t.Fatalf("unban ran %d times", n)
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND action = 'proposal_passed'`, p.ID); n != 1 {
		t.Fatalf("passed %d times", n)
	}
}

// ---------------------------------------------------------------------------
// Reads
// ---------------------------------------------------------------------------

func TestProposal_Reads(t *testing.T) {
	db := testDB(t)
	repo, clock := newPropRepo(db)
	history := NewGroupHistoryRepository(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	t.Run("target exclusion and hidden history", func(t *testing.T) {
		action := newTestAction(ActionOptions{})
		action.targetUser = admins[2]
		action.users = []string{admins[2]}
		p := mustCreate(t, repo, testInput(group, admins[0], action))

		if _, err := repo.GetForViewer(ctx, group, p.ID, admins[2]); !errors.Is(err, ErrProposalNotFound) {
			t.Fatalf("target get: %v", err)
		}
		list, err := repo.ListForViewer(ctx, group, admins[2], false, 0)
		if err != nil || slices.ContainsFunc(list, func(v ProposalView) bool { return v.Proposal.ID == p.ID }) {
			t.Fatalf("target list: %v %+v", err, list)
		}
		view, err := repo.GetForViewer(ctx, group, p.ID, admins[1])
		if err != nil {
			t.Fatal(err)
		}
		if view.Threshold != 2 || view.EligibleAdminCount != 3 || view.Approvals != 1 || view.Rejections != 0 || view.ViewerVote != nil {
			t.Fatalf("view: %+v", view)
		}
		if len(view.Votes) != 1 || view.Votes[0].AdminUserID != admins[0] || !view.Votes[0].Counts || view.Votes[0].Username == deletedAccountName {
			t.Fatalf("votes: %+v", view.Votes)
		}
		if view.ProposerDisplayName == "" || view.ProposerDisplayName == deletedAccountName || view.SubjectDisplayName != deletedAccountName {
			t.Fatalf("names: %q %q", view.ProposerDisplayName, view.SubjectDisplayName)
		}
		own, err := repo.GetForViewer(ctx, group, p.ID, admins[0])
		if err != nil || own.ViewerVote == nil || !own.ViewerVote.Approve {
			t.Fatalf("viewer vote: %v %+v", err, own.ViewerVote)
		}
		if _, err := repo.GetForViewer(ctx, propGroup(t, db, "active"), p.ID, admins[1]); !errors.Is(err, ErrProposalNotFound) {
			t.Fatalf("other group: %v", err)
		}

		hidden, err := history.ListForGroup(ctx, group, admins[2], "", nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(hidden, func(e models.GroupHistoryEntry) bool { return e.ProposalID != nil && *e.ProposalID == p.ID }) {
			t.Fatal("history must be hidden from the target")
		}
		visible, err := history.ListForGroup(ctx, group, admins[1], "", nil, 100)
		if err != nil || !slices.ContainsFunc(visible, func(e models.GroupHistoryEntry) bool {
			return e.ProposalID != nil && *e.ProposalID == p.ID && e.Action == "proposal_created"
		}) {
			t.Fatalf("history for another admin: %v %+v", err, visible)
		}
		if err := repo.Cancel(ctx, group, p.ID, admins[0]); err != nil {
			t.Fatal(err)
		}
		shown, err := history.ListForGroup(ctx, group, admins[2], "", nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		var mine []string
		for _, e := range shown {
			if e.ProposalID != nil && *e.ProposalID == p.ID {
				mine = append(mine, e.Action)
			}
		}
		slices.Sort(mine)
		if !slices.Equal(mine, []string{"proposal_cancelled", "proposal_created"}) {
			t.Fatalf("history after close: %v", mine)
		}
		// The proposal itself stays hidden from its target; only the history is unhidden.
		closed, err := repo.ListForViewer(ctx, group, admins[2], true, 0)
		if err != nil || slices.ContainsFunc(closed, func(v ProposalView) bool { return v.Proposal.ID == p.ID }) {
			t.Fatalf("the target must not see the proposal: %v", err)
		}
		if _, err := repo.GetForViewer(ctx, group, p.ID, admins[2]); !errors.Is(err, ErrProposalNotFound) {
			t.Fatalf("target get after close: %v", err)
		}
	})

	t.Run("deleted account names", func(t *testing.T) {
		gone := govUser(t, db, "gone", "")
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, &gone)))
		if _, err := db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", gone); err != nil {
			t.Fatal(err)
		}
		view, err := repo.GetForViewer(ctx, group, p.ID, admins[1])
		if err != nil || view.SubjectDisplayName != deletedAccountName || view.Proposal.SubjectUserID != nil {
			t.Fatalf("hard-deleted subject: %v %+v", err, view)
		}

		soft := govUser(t, db, "soft", "")
		banID := propBan(t, db, group, &soft)
		if err := NewUserRepository(db).SoftDelete(ctx, soft, uuid.New().String(), "fp-soft-"+soft[:8]); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
		clock.add(time.Minute)
		defer clock.set(propEpoch)
		p2 := mustCreate(t, repo, unbanInput(group, admins[1], banID))
		if p2.SubjectUserID == nil || *p2.SubjectUserID != soft {
			t.Fatalf("the ban keeps the user id: %v", p2.SubjectUserID)
		}
		view, err = repo.GetForViewer(ctx, group, p2.ID, admins[0])
		if err != nil || view.SubjectDisplayName != deletedAccountName {
			t.Fatalf("soft-deleted subject: %v %q", err, view.SubjectDisplayName)
		}
		list, err := repo.ListForViewer(ctx, group, admins[0], false, 0)
		if err != nil || len(list) < 2 {
			t.Fatalf("list: %v %d", err, len(list))
		}
		if list[0].Proposal.ID != p2.ID {
			t.Fatalf("newest first: got %s", list[0].Proposal.ID)
		}
	})
}

// ---------------------------------------------------------------------------
// Record, emails, purge, account deletion
// ---------------------------------------------------------------------------

func TestProposal_Record(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 4)
	ctx := context.Background()

	secret := "SECRET-REASON-" + uuid.New().String()
	in := unbanInput(group, admins[0], propBan(t, db, group, nil))
	in.Reason = secret
	p := mustCreate(t, repo, in)
	mustVote(t, repo, group, p.ID, admins[1], true, 1)
	mustVote(t, repo, group, p.ID, admins[2], false, 1)
	if got := mustVote(t, repo, group, p.ID, admins[3], true, 1); got.Status != models.GroupProposalStatusPassed {
		t.Fatalf("status %s", got.Status)
	}

	histCounts := map[string]int{}
	rows, err := db.QueryContext(ctx, `SELECT action, actor_kind, actor_user_id FROM group_history WHERE proposal_id = ?`, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var action, kind string
		var actor *string
		if err := rows.Scan(&action, &kind, &actor); err != nil {
			t.Fatal(err)
		}
		histCounts[action]++
		if kind != "admin" || actor == nil {
			t.Errorf("%s: actor kind %s actor %v", action, kind, actor)
		}
	}
	_ = rows.Close()
	want := map[string]int{"proposal_created": 1, "proposal_approved": 2, "proposal_rejected": 1, "proposal_passed": 1, "member_unbanned": 1}
	for k, v := range want {
		if histCounts[k] != v {
			t.Errorf("history %s = %d, want %d", k, histCounts[k], v)
		}
	}
	auditWant := map[string]int{
		models.AuditActionGroupProposalCreated:      1,
		models.AuditActionGroupProposalVoteApproved: 2,
		models.AuditActionGroupProposalVoteRejected: 1,
		models.AuditActionGroupProposalPassed:       1,
	}
	for action, n := range auditWant {
		if got := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_type = 'group_proposal' AND resource_id = ? AND action = ? AND user_id IS NOT NULL`, p.ID, action); got != n {
			t.Errorf("audit %s = %d, want %d", action, got, n)
		}
	}
	if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE details LIKE ?`, "%"+secret+"%"); n != 0 {
		t.Fatalf("%d audit rows contain the reason text", n)
	}
	var details string
	if err := db.QueryRowContext(ctx, `SELECT details FROM audit_log WHERE resource_id = ? AND action = ?`, p.ID, models.AuditActionGroupProposalVoteRejected).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(details, `"status":"open"`) || !strings.Contains(details, `"action":"unban_member"`) || !strings.Contains(details, `"target_type":"ban"`) {
		t.Fatalf("vote audit details: %s", details)
	}

	t.Run("rolled-back vote leaves nothing", func(t *testing.T) {
		action := newTestAction(ActionOptions{})
		action.execErr = errors.New("boom")
		p := mustCreate(t, repo, testInput(group, admins[0], action))
		mustVote(t, repo, group, p.ID, admins[1], true, 1)
		if _, err := vote(repo, group, p.ID, admins[2], true, 1); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("expected the action's error, got %v", err)
		}
		if n := countQ(t, db, `SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ? AND admin_user_id = ?`, p.ID, admins[2]); n != 0 {
			t.Fatal("the vote must be rolled back")
		}
		if n := countQ(t, db, `SELECT COUNT(*) FROM group_history WHERE proposal_id = ? AND actor_user_id = ?`, p.ID, admins[2]); n != 0 {
			t.Fatal("no history for a rolled-back vote")
		}
		if n := countQ(t, db, `SELECT COUNT(*) FROM audit_log WHERE resource_id = ? AND user_id = ?`, p.ID, admins[2]); n != 0 {
			t.Fatal("no audit for a rolled-back vote")
		}
		if readProp(t, db, p.ID).Status != models.GroupProposalStatusOpen {
			t.Fatal("status unchanged")
		}
	})
}

func TestProposal_Emails(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	p1 := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
	key := "proposal_vote:" + p1.ID + ":1"
	if n := noticeCount(t, db, key); n != 2 {
		t.Fatalf("notices = %d", n)
	}
	for _, id := range admins[1:] {
		var kind, rtype, rid, ntype string
		if err := db.QueryRowContext(ctx, `SELECT notice_kind, resource_type, resource_id, notification_type FROM email_notifications WHERE dedupe_key = ? AND user_id = ?`, key, id).
			Scan(&kind, &rtype, &rid, &ntype); err != nil {
			t.Fatalf("notice for %s: %v", id, err)
		}
		if kind != "vote_needed" || rtype != "group_proposal" || rid != p1.ID || ntype != "governance_notice" {
			t.Fatalf("notice fields: %s %s %s %s", kind, rtype, rid, ntype)
		}
	}
	if n := noticeCount(t, db, key); countQ(t, db, "SELECT COUNT(*) FROM email_notifications WHERE dedupe_key = ? AND user_id = ?", key, admins[0]) != 0 || n != 2 {
		t.Fatal("the proposer gets no notice")
	}

	p2 := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
	if n := noticeCount(t, db, "proposal_vote:"+p2.ID+":1"); n != 2 {
		t.Fatalf("second proposal the same day: %d notices", n)
	}

	withGroupLocks(t, db, group, func(tx *sql.Tx, _ []string) error {
		return repo.ReopenTx(ctx, tx, p1.ID, ReopenContentChanged)
	})
	if n := noticeCount(t, db, "proposal_vote:"+p1.ID+":2"); n != 3 {
		t.Fatalf("reopen notices = %d", n)
	}
}

func TestProposal_Purge(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 3)
	ctx := context.Background()

	pass := func() string {
		p := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
		if got := mustVote(t, repo, group, p.ID, admins[1], true, 1); got.Status != models.GroupProposalStatusPassed {
			t.Fatalf("status %s", got.Status)
		}
		return p.ID
	}
	old := pass()
	recent := pass()
	open := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil))).ID
	for id, age := range map[string]time.Duration{old: 366 * 24 * time.Hour, recent: 364 * 24 * time.Hour} {
		if _, err := db.ExecContext(ctx, "UPDATE group_proposals SET resolved_at = ? WHERE id = ?", propEpoch.Add(-age), id); err != nil {
			t.Fatal(err)
		}
	}
	// A stale resolved_at on an open row must not matter either.
	if _, err := db.ExecContext(ctx, "UPDATE group_proposals SET resolved_at = ? WHERE id = ?", propEpoch.Add(-400*24*time.Hour), open); err != nil {
		t.Fatal(err)
	}

	n, err := repo.PurgeClosedOlderThan(ctx, 365*24*time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("purged %d (%v)", n, err)
	}
	if countQ(t, db, "SELECT COUNT(*) FROM group_proposals WHERE id = ?", old) != 0 || countQ(t, db, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ?", old) != 0 {
		t.Fatal("old proposal and its votes should be gone")
	}
	if countQ(t, db, "SELECT COUNT(*) FROM group_proposals WHERE id IN (?, ?)", recent, open) != 2 {
		t.Fatal("recent and open proposals must be kept")
	}
	if countQ(t, db, "SELECT COUNT(*) FROM group_proposal_votes WHERE proposal_id = ?", recent) != 2 {
		t.Fatal("recent proposal's votes must be kept")
	}
}

func TestProposal_AccountDeletion(t *testing.T) {
	db := testDB(t)
	repo, _ := newPropRepo(db)
	group := propGroup(t, db, "active")
	admins := propAdmins(t, db, group, 4)
	victim := admins[3]
	ctx := context.Background()

	voted := mustCreate(t, repo, unbanInput(group, admins[0], propBan(t, db, group, nil)))
	mustVote(t, repo, group, voted.ID, victim, true, 1)
	proposed := mustCreate(t, repo, unbanInput(group, victim, propBan(t, db, group, nil)))
	action := newTestAction(ActionOptions{})
	action.targetUser, action.subjectUser, action.users = victim, victim, []string{victim}
	targeted := mustCreate(t, repo, testInput(group, admins[0], action))

	if err := NewUserRepository(db).SoftDelete(ctx, victim, uuid.New().String(), "fp-"+victim[:8]); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if n := countQ(t, db, "SELECT COUNT(*) FROM group_proposal_votes WHERE admin_user_id = ?", victim); n != 0 {
		t.Fatalf("victim's votes remain: %d", n)
	}
	if len(voteRows(t, db, voted.ID)) != 1 {
		t.Fatal("only the proposer's vote should remain")
	}
	if got := readProp(t, db, proposed.ID); got.ProposedBy != nil {
		t.Fatalf("proposed_by not nulled: %v", got.ProposedBy)
	}
	if got := readProp(t, db, targeted.ID); got.TargetUserID != nil || got.SubjectUserID != nil {
		t.Fatalf("target/subject not nulled: %v %v", got.TargetUserID, got.SubjectUserID)
	}
	if got := readProp(t, db, voted.ID); got.ProposedBy == nil || *got.ProposedBy != admins[0] {
		t.Fatal("other proposer untouched")
	}
}
