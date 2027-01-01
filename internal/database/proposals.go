package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// Proposal engine errors. Handlers map them with errors.Is / errors.As.
var (
	ErrUnknownAction        = errors.New("unknown proposal action")
	ErrInvalidProposal      = errors.New("invalid proposal")
	ErrGroupNotActive       = errors.New("group is not active")
	ErrNotEligibleAdmin     = errors.New("not an eligible admin of this group")
	ErrCannotReachThreshold = errors.New("not enough admins can vote to reach the threshold")
	ErrOpenProposalLimit    = errors.New("open proposal limit reached")
	ErrProposalNotFound     = errors.New("proposal not found")
	ErrRoundMismatch        = errors.New("proposal round has changed")
	ErrNotProposer          = errors.New("only the proposer may cancel a proposal")
	ErrProposalCallerGone   = errors.New("caller account no longer exists")
	ErrBusy                 = errors.New("the group is busy, please retry")
)

// errLockSetChanged is returned inside the lock sequence when the rows looked up
// before the transaction no longer match the rows locked in it. The engine reruns
// the whole function.
var errLockSetChanged = errors.New("lock set changed")

// ProposalPreconditionError is returned by an action's Prepare when the proposal
// cannot be made: for example, the ban it would lift does not exist.
type ProposalPreconditionError struct {
	Code    string
	Message string
}

func (e *ProposalPreconditionError) Error() string {
	return fmt.Sprintf("proposal precondition failed: %s: %s", e.Code, e.Message)
}

// RepeatLimitedError is returned when the same proposer repeats a proposal that was
// rejected or that they cancelled within the last 7 days.
type RepeatLimitedError struct {
	Until time.Time
}

func (e *RepeatLimitedError) Error() string {
	return fmt.Sprintf("proposal cannot be repeated until %s", e.Until.UTC().Format(time.RFC3339))
}

// LossWarningChangedError is returned when the chats that would lose their last
// usable key are not all acknowledged. Predicted is the current set, sorted.
type LossWarningChangedError struct {
	Predicted []string
}

func (e *LossWarningChangedError) Error() string {
	return fmt.Sprintf("proposal would lose keys for %d chat(s) that are not acknowledged", len(e.Predicted))
}

// ProposalExistsError is returned when an open proposal for the same action and
// target already exists in the group.
type ProposalExistsError struct {
	ID string
}

func (e *ProposalExistsError) Error() string {
	return "an open proposal for this target already exists: " + e.ID
}

// Durations and limits of the proposal engine.
const (
	proposalLifetime        = 7 * 24 * time.Hour
	proposalRepeatLimit     = 7 * 24 * time.Hour
	proposalOpenLimit       = 5
	proposalMaxReasonRunes  = 1000
	proposalLockAttempts    = 3
	proposalResourceType    = "group_proposal"
	proposalHistoryActorSys = "system"
	proposalHistoryActorAdm = "admin"
)

// ProposalInput is what an action's Prepare receives: the creation request with
// canonical IDs.
type ProposalInput struct {
	GroupID    string
	TargetID   string
	ProposerID string
	Reason     string
	Payload    json.RawMessage
}

// PreparedProposal is what an action's Prepare returns for the engine to store.
type PreparedProposal struct {
	TargetUserID      string // the person the proposal acts against; excluded from voting and from seeing it
	SubjectUserID     string // the person shown in the title; no effect on voting or visibility
	TargetFingerprint string
	OpenKeyTarget     string // defaults to the target ID
	Payload           json.RawMessage
	ExpectedValue     string
}

// ProposalOutcome is what an action's Execute returns: the proposal's new status,
// and for scheduled, when it may run.
type ProposalOutcome struct {
	Status       string
	ExecuteAfter *time.Time
}

// ActionOptions configures how the engine treats an action.
type ActionOptions struct {
	RequiresActiveGroup bool // refuse in a provisional group
	AllowUnwinnable     bool // skip the creation-time threshold refusal
	ExemptFromOpenLimit bool // stored as counts_toward_limit = false
	NoProposerApproval  bool // the proposer's approval is not recorded on create
	RepeatByTargetUser  bool // the repeat limit matches target_user_id, not target_id
}

// ProposalAction is one consensus action the proposal engine can carry out.
type ProposalAction interface {
	Name() string       // stored in group_proposals.action
	TargetType() string // stored in target_type
	// LookupUsers runs before the transaction, without locks. It returns the IDs of
	// users rows the action will reference: its target and subject users and any
	// others. The engine locks them.
	LookupUsers(ctx context.Context, groupID, targetID string) ([]string, error)
	// Prepare runs in the creation transaction after the engine's locks. It checks
	// the action's preconditions with locking reads and returns what to store.
	Prepare(ctx context.Context, tx *sql.Tx, in ProposalInput) (PreparedProposal, error)
	// Recheck runs under the execution locks. It returns "" if the action can run,
	// or a status reason (precondition_failed or expected_value_changed).
	Recheck(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (string, error)
	// Execute performs the action and returns the new status: passed, or one of
	// awaiting_acceptance, awaiting_groups or scheduled (with ExecuteAfter).
	Execute(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (ProposalOutcome, error)
	Options() ActionOptions
}

var (
	proposalActionsMu sync.RWMutex
	proposalActions   = map[string]ProposalAction{}
)

// Register adds an action to the engine's registry. It panics on a duplicate name.
func Register(action ProposalAction) {
	proposalActionsMu.Lock()
	defer proposalActionsMu.Unlock()
	name := action.Name()
	if name == "" {
		panic("proposal action has an empty name")
	}
	if _, dup := proposalActions[name]; dup {
		panic("proposal action already registered: " + name)
	}
	proposalActions[name] = action
}

// registerIfAbsent registers the action unless one with its name already is.
func registerIfAbsent(action ProposalAction) {
	proposalActionsMu.Lock()
	defer proposalActionsMu.Unlock()
	if _, ok := proposalActions[action.Name()]; !ok {
		proposalActions[action.Name()] = action
	}
}

// Action returns the registered action with that name, or false.
func Action(name string) (ProposalAction, bool) {
	proposalActionsMu.RLock()
	defer proposalActionsMu.RUnlock()
	a, ok := proposalActions[name]
	return a, ok
}

// LostKeyCalculator predicts which chats would lose their last usable key if a
// proposal ran. A later task implements the calculation; the default predicts none.
type LostKeyCalculator interface {
	// PredictLossTx returns the sorted IDs of the chats that would lose their last
	// usable key if p ran. It runs under the engine's locks: the group, the
	// proposal and the users rows of the group's admins and the proposal's users.
	// It may take further locks only below users in docs/LOCKING.md.
	PredictLossTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) ([]string, error)
	// PredictLoss is PredictLossTx without a transaction or lock, for reads.
	PredictLoss(ctx context.Context, p *models.GroupProposal) ([]string, error)
}

// GroupFreezeChecker reports whether a group is frozen. A later task implements
// it; the default reports no group frozen.
type GroupFreezeChecker interface {
	// IsFrozenTx runs under the engine's locks: the group row and the users rows of
	// its admins. It may take further locks only below users in docs/LOCKING.md.
	IsFrozenTx(ctx context.Context, tx *sql.Tx, groupID string) (bool, error)
	// IsFrozen is IsFrozenTx without a transaction or lock, for reads.
	IsFrozen(ctx context.Context, groupID string) (bool, error)
}

type noLostKeys struct{}

func (noLostKeys) PredictLossTx(context.Context, *sql.Tx, *models.GroupProposal) ([]string, error) {
	return nil, nil
}

func (noLostKeys) PredictLoss(context.Context, *models.GroupProposal) ([]string, error) {
	return nil, nil
}

type neverFrozen struct{}

func (neverFrozen) IsFrozenTx(context.Context, *sql.Tx, string) (bool, error) { return false, nil }
func (neverFrozen) IsFrozen(context.Context, string) (bool, error)            { return false, nil }

// ProposalRepository is the group proposal engine: it creates, votes on, cancels,
// evaluates, executes, expires and records proposals.
type ProposalRepository struct {
	db      *DB
	users   *UserRepository
	history *GroupHistoryRepository
	audit   *AuditRepository
	loss    LostKeyCalculator
	freeze  GroupFreezeChecker

	// now is the engine's clock; tests inject a fixed one.
	now func() time.Time
	// testAfterLookup, when set, runs after the pre-transaction lookups of each
	// lock-sequence attempt. Tests use it to change the admin set under the engine.
	testAfterLookup func(attempt int)
}

// NewProposalRepository creates a ProposalRepository and registers the built-in actions.
func NewProposalRepository(db *DB, users *UserRepository, history *GroupHistoryRepository, audit *AuditRepository) *ProposalRepository {
	r := &ProposalRepository{
		db:      db,
		users:   users,
		history: history,
		audit:   audit,
		loss:    noLostKeys{},
		freeze:  neverFrozen{},
		now:     func() time.Time { return time.Now().UTC() },
	}
	registerIfAbsent(&unbanMemberAction{history: history, audit: audit})
	return r
}

// SetLostKeyCalculator replaces the default calculator, which predicts no loss.
func (r *ProposalRepository) SetLostKeyCalculator(c LostKeyCalculator) {
	if c == nil {
		c = noLostKeys{}
	}
	r.loss = c
}

// SetGroupFreezeChecker replaces the default checker, which reports no group frozen.
func (r *ProposalRepository) SetGroupFreezeChecker(c GroupFreezeChecker) {
	if c == nil {
		c = neverFrozen{}
	}
	r.freeze = c
}

// clock returns the engine's current time at the precision of TIMESTAMP(6), so
// comparisons in Go and in SQL agree.
func (r *ProposalRepository) clock() time.Time {
	return r.now().UTC().Truncate(time.Microsecond)
}

// proposalActor is who an entry in history or audit is attributed to.
type proposalActor struct {
	userID string
	kind   string
}

var systemActor = proposalActor{kind: proposalHistoryActorSys}

func adminActor(userID string) proposalActor {
	return proposalActor{userID: userID, kind: proposalHistoryActorAdm}
}

func (a proposalActor) userIDPtr() *string {
	if a.userID == "" {
		return nil
	}
	id := a.userID
	return &id
}

type proposalActorContextKey struct{}

func withProposalActor(ctx context.Context, actor proposalActor) context.Context {
	return context.WithValue(ctx, proposalActorContextKey{}, actor)
}

// ProposalActorFromContext returns the user whose vote triggered the action's
// Execute, if an admin's vote did. Actions use it to attribute their own history
// and audit entries. It returns false when the engine ran on its own.
func ProposalActorFromContext(ctx context.Context) (userID string, ok bool) {
	actor, isActor := ctx.Value(proposalActorContextKey{}).(proposalActor)
	if !isActor || actor.userID == "" {
		return "", false
	}
	return actor.userID, true
}

type proposalDBContextKey struct{}

// withProposalDB attaches the engine's database handle for the action's
// pre-transaction lookup, which runs without a transaction.
func withProposalDB(ctx context.Context, db *DB) context.Context {
	return context.WithValue(ctx, proposalDBContextKey{}, db)
}

// proposalDBFromContext returns the database handle the engine attached for
// LookupUsers, if any.
func proposalDBFromContext(ctx context.Context) (*DB, bool) {
	db, ok := ctx.Value(proposalDBContextKey{}).(*DB)
	return db, ok && db != nil
}

// canonicalID is the comparable form of an ID: trimmed and lower-cased. MariaDB
// compares CHAR columns case-insensitively, so Go must too.
func canonicalID(id string) string {
	return strings.ToLower(strings.TrimSpace(id))
}

func canonicalIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if c := canonicalID(id); c != "" {
			out = append(out, c)
		}
	}
	return out
}

func canonicalPtr(id *string) *string {
	if id == nil {
		return nil
	}
	c := canonicalID(*id)
	if c == "" {
		return nil
	}
	return &c
}

func optionalID(id string) *string {
	return optionalString(canonicalID(id))
}

// sortedUnique returns a sorted copy of ids without duplicates or blanks.
func sortedUnique(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// covers reports whether every ID in needed is in acknowledged.
func covers(acknowledged, needed []string) bool {
	for _, id := range needed {
		if !slices.Contains(acknowledged, id) {
			return false
		}
	}
	return true
}

func marshalIDs(ids []string) (*string, error) {
	if ids == nil {
		ids = []string{}
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	s := string(b)
	return &s, nil
}

func unmarshalIDs(raw []byte) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil, fmt.Errorf("decoding chat IDs: %w", err)
	}
	return ids, nil
}

// proposalExpired reports whether p is past expires_at at now. Only open and
// awaiting_acceptance proposals expire.
func proposalExpired(p *models.GroupProposal, now time.Time) bool {
	if p.Status != models.GroupProposalStatusOpen && p.Status != models.GroupProposalStatusAwaitingAcceptance {
		return false
	}
	return p.ExpiresAt != nil && !p.ExpiresAt.After(now)
}

const proposalColumns = `id, group_id, action, target_type, target_id, target_user_id, subject_user_id,
	target_fingerprint, payload, reason, expected_value, predicted_loss_chat_ids, proposed_by,
	counts_toward_limit, status, status_reason, open_key, connection_action_id, round, notice_round,
	created_at, expires_at, execute_after, resolved_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProposal(row rowScanner) (*models.GroupProposal, error) {
	p := &models.GroupProposal{}
	var payload, predicted []byte
	if err := row.Scan(&p.ID, &p.GroupID, &p.Action, &p.TargetType, &p.TargetID, &p.TargetUserID, &p.SubjectUserID,
		&p.TargetFingerprint, &payload, &p.Reason, &p.ExpectedValue, &predicted, &p.ProposedBy,
		&p.CountsTowardLimit, &p.Status, &p.StatusReason, &p.OpenKey, &p.ConnectionActionID, &p.Round, &p.NoticeRound,
		&p.CreatedAt, &p.ExpiresAt, &p.ExecuteAfter, &p.ResolvedAt); err != nil {
		return nil, err
	}
	if len(payload) > 0 {
		p.Payload = json.RawMessage(payload)
	}
	ids, err := unmarshalIDs(predicted)
	if err != nil {
		return nil, err
	}
	p.PredictedLossChatIDs = ids
	p.ID = canonicalID(p.ID)
	p.GroupID = canonicalID(p.GroupID)
	p.TargetID = canonicalPtr(p.TargetID)
	p.TargetUserID = canonicalPtr(p.TargetUserID)
	p.SubjectUserID = canonicalPtr(p.SubjectUserID)
	p.ProposedBy = canonicalPtr(p.ProposedBy)
	return p, nil
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// getProposal reads one proposal. With forUpdate it is a locking read; q must then be a transaction.
func getProposal(ctx context.Context, q rowQueryer, id string, forUpdate bool) (*models.GroupProposal, error) {
	query := `SELECT ` + proposalColumns + ` FROM group_proposals WHERE id = ?`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	p, err := scanProposal(q.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrProposalNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading proposal: %w", err)
	}
	return p, nil
}

func scanVotes(rows *sql.Rows) ([]models.GroupProposalVote, error) {
	defer func() { _ = rows.Close() }()
	votes := []models.GroupProposalVote{}
	for rows.Next() {
		var v models.GroupProposalVote
		var ack []byte
		if err := rows.Scan(&v.ID, &v.ProposalID, &v.AdminUserID, &v.Approve, &v.Round, &ack, &v.GivenWhileFrozen,
			&v.CreatedAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		ids, err := unmarshalIDs(ack)
		if err != nil {
			return nil, err
		}
		v.AcknowledgedLossChatIDs = ids
		v.ProposalID = canonicalID(v.ProposalID)
		v.AdminUserID = canonicalID(v.AdminUserID)
		votes = append(votes, v)
	}
	return votes, rows.Err()
}

const voteColumns = `id, proposal_id, admin_user_id, approve, round, acknowledged_loss_chat_ids, given_while_frozen, created_at, updated_at`

// votesTx reads the proposal's votes with a locking read.
func votesTx(ctx context.Context, tx *sql.Tx, proposalID string) ([]models.GroupProposalVote, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT `+voteColumns+` FROM group_proposal_votes WHERE proposal_id = ? ORDER BY admin_user_id FOR UPDATE`, proposalID)
	if err != nil {
		return nil, fmt.Errorf("reading votes: %w", err)
	}
	return scanVotes(rows)
}

// proposalLocks is what the common lock sequence hands to the operation it protects.
type proposalLocks struct {
	tx          *sql.Tx
	now         time.Time // read after every lock step, so expiry checks see the time at which the locks are held
	groupID     string    // canonical, from the groups row
	groupStatus string
	proposal    *models.GroupProposal // nil when creating
	lockedUsers map[string]struct{}
	eligible    []string  // C, the counted set
	sets        AdminSets // C and V for the locked proposal's target; recomputed by Create after Prepare
	caller      *LockedUserAuth
}

func (lc *proposalLocks) locked(userID string) bool {
	_, ok := lc.lockedUsers[userID]
	return ok
}

// lockRequest describes one run of the common lock sequence.
type lockRequest struct {
	groupID    string
	proposalID string // empty when creating
	callerID   string
	creating   bool
	// lookup returns the action's users (LookupUsers) before each attempt's transaction.
	lookup  func(ctx context.Context) ([]string, error)
	confirm func(locked *LockedUserAuth) error
}

func (r *ProposalRepository) adminMemberIDs(ctx context.Context, q rowQuerier, groupID string, lock bool) ([]string, error) {
	query := `SELECT user_id FROM group_members WHERE group_id = ? AND is_admin = TRUE ORDER BY user_id`
	if lock {
		query += ` LOCK IN SHARE MODE`
	}
	ids, err := queryIDs(ctx, q, query, groupID)
	if err != nil {
		return nil, fmt.Errorf("reading admin members: %w", err)
	}
	return sortedUnique(canonicalIDs(ids)), nil
}

// withLocks runs fn under the common lock sequence of the proposal engine (see the
// task design): pre-transaction lookups, then the group, the proposal, expired
// proposals (when creating), the users rows, the caller, a recheck of the lookups,
// and the admin sets. It reruns everything when the looked-up rows changed, at most
// proposalLockAttempts times, and returns ErrBusy after that or when the
// transaction keeps deadlocking.
func (r *ProposalRepository) withLocks(ctx context.Context, req lockRequest, fn func(lc *proposalLocks) error) error {
	groupID := canonicalID(req.groupID)
	proposalID := canonicalID(req.proposalID)
	callerID := canonicalID(req.callerID)
	if groupID == "" {
		return ErrGroupNotFound
	}
	if callerID == "" {
		return ErrProposalCallerGone
	}
	for attempt := 1; attempt <= proposalLockAttempts; attempt++ {
		// Step 1: look up, without locks, the rows the transaction will lock.
		adminIDs, err := r.adminMemberIDs(ctx, r.db, groupID, false)
		if err != nil {
			return err
		}
		var pre *models.GroupProposal
		if !req.creating {
			if proposalID == "" {
				return ErrProposalNotFound
			}
			pre, err = getProposal(ctx, r.db, proposalID, false)
			if err != nil {
				return err
			}
			if pre.GroupID != groupID {
				return ErrProposalNotFound
			}
		}
		var extra []string
		if req.lookup != nil {
			extra, err = req.lookup(withProposalDB(ctx, r.db))
			if err != nil {
				return err
			}
		}
		if r.testAfterLookup != nil {
			r.testAfterLookup(attempt)
		}

		err = r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
			return r.lockAndRun(ctx, tx, req, groupID, proposalID, callerID, adminIDs, pre, extra, fn)
		})
		if err == nil {
			return nil
		}
		if errors.Is(err, errLockSetChanged) {
			continue
		}
		if errors.Is(err, ErrDeadlock) {
			return ErrBusy
		}
		return err
	}
	return ErrBusy
}

func (r *ProposalRepository) lockAndRun(ctx context.Context, tx *sql.Tx, req lockRequest,
	groupID, proposalID, callerID string, adminIDs []string, pre *models.GroupProposal, extra []string,
	fn func(lc *proposalLocks) error) error {
	lc := &proposalLocks{tx: tx}

	// Step 2: the group.
	if err := LockGroupsTx(ctx, tx, groupID); err != nil {
		if errors.Is(err, ErrLockTargetMissing) {
			return ErrGroupNotFound
		}
		return err
	}
	var storedGroupID string
	if err := tx.QueryRowContext(ctx, "SELECT id, status FROM `groups` WHERE id = ? FOR UPDATE", groupID).
		Scan(&storedGroupID, &lc.groupStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrGroupNotFound
		}
		return fmt.Errorf("reading group: %w", err)
	}
	lc.groupID = canonicalID(storedGroupID)

	// Step 3: the proposal.
	if !req.creating {
		p, err := getProposal(ctx, tx, proposalID, true)
		if err != nil {
			return err
		}
		if p.GroupID != lc.groupID {
			return ErrProposalNotFound
		}
		lc.proposal = p
	}

	// Step 4: when creating, close the group's expired proposals, which frees their
	// open_key. The sweep locks proposals, which come before users in
	// docs/LOCKING.md, so it cannot wait for lc.now, which is read only once every
	// lock is held. It uses the time at which the group lock is held instead; a
	// proposal that expires while this transaction waits on a users row is left
	// for the next sweep or the expiry job.
	if req.creating {
		if err := r.expireInGroupTx(ctx, tx, lc.groupID, r.clock()); err != nil {
			return err
		}
	}

	// Step 5: the users rows.
	userIDs := append([]string{}, adminIDs...)
	userIDs = append(userIDs, callerID)
	userIDs = append(userIDs, canonicalIDs(extra)...)
	if pre != nil {
		for _, id := range []*string{pre.ProposedBy, pre.TargetUserID, pre.SubjectUserID} {
			if id != nil {
				userIDs = append(userIDs, *id)
			}
		}
	}
	userIDs = sortedUnique(userIDs)
	lc.lockedUsers = make(map[string]struct{}, len(userIDs))
	for _, id := range userIDs {
		lc.lockedUsers[id] = struct{}{}
	}
	if err := LockUsersTx(ctx, tx, userIDs...); err != nil {
		if errors.Is(err, ErrLockTargetMissing) {
			// Someone was hard-deleted after step 1. If it is the caller, say so.
			var got string
			probe := tx.QueryRowContext(ctx, lockUsersQuery, callerID).Scan(&got)
			if errors.Is(probe, sql.ErrNoRows) {
				return ErrProposalCallerGone
			}
			if probe != nil {
				return fmt.Errorf("locking caller: %w", probe)
			}
			return errLockSetChanged
		}
		return err
	}

	// Step 6: the caller.
	locked, err := r.users.LockForUpdateTx(ctx, tx, callerID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return ErrProposalCallerGone
		}
		return err
	}
	lc.caller = locked
	if req.confirm != nil {
		if err := req.confirm(locked); err != nil {
			return err
		}
	}

	// Step 7: recheck the lock set.
	current, err := r.adminMemberIDs(ctx, tx, lc.groupID, true)
	if err != nil {
		return err
	}
	if !slices.Equal(current, adminIDs) {
		return errLockSetChanged
	}
	if lc.proposal != nil {
		for _, id := range []*string{lc.proposal.ProposedBy, lc.proposal.TargetUserID, lc.proposal.SubjectUserID} {
			if id != nil && !lc.locked(*id) {
				return errLockSetChanged
			}
		}
	}

	// Step 8: the admin sets.
	eligible, err := EligibleAdminsTx(ctx, tx, lc.groupID)
	if err != nil {
		return fmt.Errorf("reading eligible admins: %w", err)
	}
	lc.eligible = sortedUnique(canonicalIDs(eligible))
	target := ""
	if lc.proposal != nil && lc.proposal.TargetUserID != nil {
		target = *lc.proposal.TargetUserID
	}
	lc.sets = NewAdminSets(lc.eligible, target)

	// The clock is read only now, after every lock step: the group, the proposal,
	// the users rows, the caller and the admin sets. An operation that waited on
	// any of those locks across expires_at must see the time at which it holds
	// them, so a late vote or cancellation expires the proposal instead of passing
	// or cancelling it.
	lc.now = r.clock()

	return fn(lc)
}
