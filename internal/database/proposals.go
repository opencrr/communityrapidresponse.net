package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// Errors returned by the group proposal engine.
var (
	ErrProposalNotFound     = errors.New("proposal not found")
	ErrNotProposer          = errors.New("only the proposer can do this")
	ErrNotEligibleAdmin     = errors.New("not an eligible admin of this group")
	ErrGroupNotActive       = errors.New("group is not active")
	ErrUnknownAction        = errors.New("unknown proposal action")
	ErrInvalidProposal      = errors.New("invalid proposal")
	ErrOpenProposalLimit    = errors.New("too many open proposals")
	ErrCannotReachThreshold = errors.New("not enough eligible admins can vote to reach the threshold")
	ErrRoundMismatch        = errors.New("proposal changed since you read it")
	ErrBusy                 = errors.New("the group changed while the request ran, please retry")
	ErrProposalCallerGone   = errors.New("caller no longer exists")
	ErrBanNotFound          = errors.New("ban not found")

	errLockSetChanged = errors.New("proposal lock set changed")
)

const (
	proposalLifetime        = 7 * 24 * time.Hour
	proposalRepeatWindow    = 7 * 24 * time.Hour
	proposalOpenLimit       = 5
	proposalMaxReasonRunes  = 1000
	proposalLockAttempts    = 3
	proposalResourceType    = "group_proposal"
	proposalNoticeKeyFormat = "proposal_vote:%s:%d"
)

// ProposalPreconditionError reports that an action's precondition does not hold.
type ProposalPreconditionError struct {
	Code    string
	Message string
}

func (e *ProposalPreconditionError) Error() string { return e.Message }

// RepeatLimitedError reports that the proposer cannot repeat a proposal until Until.
type RepeatLimitedError struct{ Until time.Time }

func (e *RepeatLimitedError) Error() string { return "this proposal cannot be repeated yet" }

// LossWarningChangedError reports that the chats that would lose their last key
// differ from what the caller acknowledged. Predicted is the current set.
type LossWarningChangedError struct{ Predicted []string }

func (e *LossWarningChangedError) Error() string {
	return "the chats that would lose access have changed"
}

// ProposalExistsError reports that an open proposal already exists for the same target.
type ProposalExistsError struct{ ID string }

func (e *ProposalExistsError) Error() string { return "an open proposal already exists" }

// ProposalInput is what an action's Prepare receives.
type ProposalInput struct {
	GroupID    string
	TargetID   string
	ProposerID string
	Reason     string
	Payload    json.RawMessage
}

// PreparedProposal is what an action's Prepare returns for the engine to store.
type PreparedProposal struct {
	TargetUserID      *string
	SubjectUserID     *string
	TargetFingerprint string
	OpenKeyTarget     string // defaults to the target ID
	Payload           json.RawMessage
	ExpectedValue     string
}

// ProposalOutcome is what an action's Execute returns.
type ProposalOutcome struct {
	Status       string // passed, awaiting_acceptance, awaiting_groups or scheduled
	ExecuteAfter *time.Time
}

// ActionOptions tunes how the engine treats an action.
type ActionOptions struct {
	RequiresActiveGroup bool // refuse in a provisional group
	AllowUnwinnable     bool // skip the creation-time threshold refusal
	ExemptFromOpenLimit bool // stored as counts_toward_limit = false
	NoProposerApproval  bool // the proposer's approval is not recorded on create
	RepeatByTargetUser  bool // the repeat limit matches target_user_id, not target_id
}

// ProposalAction is one kind of action a group can take by consensus.
type ProposalAction interface {
	Name() string       // stored in group_proposals.action
	TargetType() string // stored in target_type
	// LookupUsers runs before the transaction, without locks. It returns the IDs of
	// users rows the action will reference: its target and subject users and any
	// others. The engine locks them.
	LookupUsers(ctx context.Context, groupID, targetID string) ([]string, error)
	// Prepare runs in the creation transaction after the engine's locks (group,
	// expired proposals of the group, users). It checks the action's preconditions
	// with locking reads and returns what to store.
	Prepare(ctx context.Context, tx *sql.Tx, in ProposalInput) (PreparedProposal, error)
	// Recheck runs under the execution locks (group, proposal, users). It returns "" if
	// the action can run, or a status reason (precondition_failed or expected_value_changed).
	Recheck(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (string, error)
	// Execute runs under the same locks as Recheck. It performs the action and returns
	// the new status: passed, or one of awaiting_acceptance, awaiting_groups or
	// scheduled (with ExecuteAfter).
	Execute(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) (ProposalOutcome, error)
	Options() ActionOptions
}

// LostKeyCalculator predicts which chats would lose their last usable key if a proposal ran.
type LostKeyCalculator interface {
	// PredictLossTx runs under the engine's locks (group, proposal, users). It returns
	// the sorted IDs of the chats that would lose their last usable key.
	PredictLossTx(ctx context.Context, tx *sql.Tx, p *models.GroupProposal) ([]string, error)
	// PredictLoss takes no locks, for reads. The result is advisory.
	PredictLoss(ctx context.Context, p *models.GroupProposal) ([]string, error)
}

// GroupFreezeChecker reports whether a group is frozen.
type GroupFreezeChecker interface {
	// IsFrozenTx runs under the engine's locks (group, proposal, users).
	IsFrozenTx(ctx context.Context, tx *sql.Tx, groupID string) (bool, error)
	// IsFrozen takes no locks, for reads. The result is advisory.
	IsFrozen(ctx context.Context, groupID string) (bool, error)
}

type noLossCalculator struct{}

func (noLossCalculator) PredictLossTx(context.Context, *sql.Tx, *models.GroupProposal) ([]string, error) {
	return nil, nil
}
func (noLossCalculator) PredictLoss(context.Context, *models.GroupProposal) ([]string, error) {
	return nil, nil
}

type neverFrozen struct{}

func (neverFrozen) IsFrozenTx(context.Context, *sql.Tx, string) (bool, error) { return false, nil }
func (neverFrozen) IsFrozen(context.Context, string) (bool, error)            { return false, nil }

// ProposalRepository runs group consensus proposals.
type ProposalRepository struct {
	db      *DB
	users   *UserRepository
	groups  *GroupRepository
	history *GroupHistoryRepository
	audit   *AuditRepository

	mu      sync.RWMutex
	actions map[string]ProposalAction
	loss    LostKeyCalculator
	freeze  GroupFreezeChecker

	// clock is injected by tests; read it through now.
	clock func() time.Time
	// afterLookup is a test hook the engine calls after its unlocked reads, before the transaction.
	afterLookup func(attempt int)
}

// NewProposalRepository creates a ProposalRepository with the unban action registered.
func NewProposalRepository(db *DB, users *UserRepository, history *GroupHistoryRepository, audit *AuditRepository) *ProposalRepository {
	r := &ProposalRepository{
		db: db, users: users, history: history, audit: audit,
		groups:  NewGroupRepository(db),
		actions: map[string]ProposalAction{},
		loss:    noLossCalculator{},
		freeze:  neverFrozen{},
		clock:   func() time.Time { return time.Now().UTC() },
	}
	r.Register(&unbanMemberAction{r: r})
	return r
}

// Register adds an action. It panics when the name is already registered.
func (r *ProposalRepository) Register(action ProposalAction) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.actions[action.Name()]; dup {
		panic("duplicate proposal action: " + action.Name())
	}
	r.actions[action.Name()] = action
}

// Action returns the registered action with the name.
func (r *ProposalRepository) Action(name string) (ProposalAction, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.actions[name]
	return a, ok
}

// SetLostKeyCalculator replaces the lost-key calculator.
func (r *ProposalRepository) SetLostKeyCalculator(c LostKeyCalculator) { r.loss = c }

// SetGroupFreezeChecker replaces the freeze checker.
func (r *ProposalRepository) SetGroupFreezeChecker(c GroupFreezeChecker) { r.freeze = c }

// ---------------------------------------------------------------------------
// Rows

const proposalColumns = `id, group_id, action, target_type, target_id, target_user_id, subject_user_id,
	target_fingerprint, payload, reason, expected_value, predicted_loss_chat_ids, proposed_by,
	counts_toward_limit, status, status_reason, open_key, connection_action_id, round, notice_round,
	created_at, expires_at, execute_after, resolved_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanProposal(row rowScanner) (*models.GroupProposal, error) {
	p := &models.GroupProposal{}
	var loss *string
	err := row.Scan(&p.ID, &p.GroupID, &p.Action, &p.TargetType, &p.TargetID, &p.TargetUserID, &p.SubjectUserID,
		&p.TargetFingerprint, &p.Payload, &p.Reason, &p.ExpectedValue, &loss, &p.ProposedBy,
		&p.CountsTowardLimit, &p.Status, &p.StatusReason, &p.OpenKey, &p.ConnectionActionID, &p.Round, &p.NoticeRound,
		&p.CreatedAt, &p.ExpiresAt, &p.ExecuteAfter, &p.ResolvedAt)
	if err != nil {
		return nil, err
	}
	p.TargetUserID, p.SubjectUserID, p.ProposedBy = canonicalIDPtr(p.TargetUserID), canonicalIDPtr(p.SubjectUserID), canonicalIDPtr(p.ProposedBy)
	if loss != nil {
		if err := json.Unmarshal([]byte(*loss), &p.PredictedLossChatIDs); err != nil {
			return nil, fmt.Errorf("decoding predicted loss: %w", err)
		}
	}
	return p, nil
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func loadProposal(ctx context.Context, q rowQueryer, id string, forUpdate bool) (*models.GroupProposal, error) {
	query := `SELECT ` + proposalColumns + ` FROM group_proposals WHERE id = ?`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	p, err := scanProposal(q.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrProposalNotFound
	}
	return p, err
}

type proposalVote struct {
	AdminUserID      string
	Approve          bool
	Round            int
	Acknowledged     []string
	GivenWhileFrozen bool
	UpdatedAt        time.Time
}

func loadVotes(ctx context.Context, q rowQuerier, proposalID string, forUpdate bool) ([]proposalVote, error) {
	query := `SELECT admin_user_id, approve, round, acknowledged_loss_chat_ids, given_while_frozen, updated_at
		FROM group_proposal_votes WHERE proposal_id = ? ORDER BY admin_user_id`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	rows, err := q.QueryContext(ctx, query, proposalID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var votes []proposalVote
	for rows.Next() {
		var v proposalVote
		var ack *string
		if err := rows.Scan(&v.AdminUserID, &v.Approve, &v.Round, &ack, &v.GivenWhileFrozen, &v.UpdatedAt); err != nil {
			return nil, err
		}
		v.AdminUserID = canonicalID(v.AdminUserID)
		if ack != nil {
			if err := json.Unmarshal([]byte(*ack), &v.Acknowledged); err != nil {
				return nil, fmt.Errorf("decoding acknowledged loss: %w", err)
			}
		}
		votes = append(votes, v)
	}
	return votes, rows.Err()
}

// ---------------------------------------------------------------------------
// Small helpers

// canonicalID returns a user ID in the form users.id stores it: lowercase, as uuid.New writes
// it. The database compares IDs without regard to case and Go compares them exactly, so every
// user ID that enters the engine, from a caller, an action or a row, is canonicalised before
// it is compared, locked or stored.
func canonicalID(id string) string { return strings.ToLower(id) }

func canonicalIDPtr(id *string) *string {
	if id == nil {
		return nil
	}
	c := canonicalID(*id)
	return &c
}

func canonicalIDs(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = canonicalID(id)
	}
	return out
}

func normalizeIDs(ids []string) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func encodeIDs(ids []string) *string {
	if len(ids) == 0 {
		return nil
	}
	b, _ := json.Marshal(ids)
	s := string(b)
	return &s
}

// covers reports whether ack contains every ID in loss.
func covers(ack, loss []string) bool {
	if len(loss) == 0 {
		return true
	}
	have := make(map[string]struct{}, len(ack))
	for _, id := range ack {
		have[id] = struct{}{}
	}
	for _, id := range loss {
		if _, ok := have[id]; !ok {
			return false
		}
	}
	return true
}

func sameIDList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsID(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func optStr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// now returns the clock truncated to microseconds, the precision of the TIMESTAMP(6) columns,
// so a SQL comparison and an in-memory one with the same instant always agree.
func (r *ProposalRepository) now() time.Time {
	return r.clock().Truncate(time.Microsecond)
}

func (r *ProposalRepository) expired(p *models.GroupProposal) bool {
	return expiredAt(p, r.now())
}

// expiredAt reports whether an open or awaiting_acceptance proposal is past expires_at at now.
func expiredAt(p *models.GroupProposal, now time.Time) bool {
	return (p.Status == models.GroupProposalOpen || p.Status == models.GroupProposalAwaitingAcceptance) &&
		p.ExpiresAt != nil && now.After(*p.ExpiresAt)
}

// ---------------------------------------------------------------------------
// Locking

type lockParams struct {
	groupID    string
	proposalID string // empty only when creating
	callerID   string
	lookup     func() ([]string, error) // the action's LookupUsers when creating; rerun on every attempt
	creating   bool
	confirm    func(*LockedUserAuth) error
}

type lockedState struct {
	proposal *models.GroupProposal // nil when creating
	eligible []string
	locked   map[string]struct{}
}

// withLocks runs body under the engine's common lock sequence (steps 1-8). body
// returns a post-commit error (returned after the commit) and an error that rolls back.
func (r *ProposalRepository) withLocks(ctx context.Context, lp lockParams,
	body func(tx *sql.Tx, st *lockedState) (post error, err error)) error {
	// Voting and cancelling act on an existing proposal; without an ID there is none.
	if !lp.creating && lp.proposalID == "" {
		return ErrProposalNotFound
	}
	lp.callerID = canonicalID(lp.callerID)
	for attempt := 1; attempt <= proposalLockAttempts; attempt++ {
		adminIDs, err := r.groups.AdminMemberIDs(ctx, lp.groupID)
		if err != nil {
			return err
		}
		adminIDs = canonicalIDs(adminIDs)
		userIDs := append([]string{}, adminIDs...)
		userIDs = append(userIDs, lp.callerID)
		if lp.lookup != nil {
			extra, err := lp.lookup()
			if err != nil {
				return err
			}
			userIDs = append(userIDs, canonicalIDs(extra)...)
		}
		if lp.proposalID != "" {
			pre, err := loadProposal(ctx, r.db, lp.proposalID, false)
			if err != nil {
				return err
			}
			for _, id := range []*string{pre.ProposedBy, pre.TargetUserID, pre.SubjectUserID} {
				if id != nil {
					userIDs = append(userIDs, *id)
				}
			}
		}
		if r.afterLookup != nil {
			r.afterLookup(attempt)
		}

		var post error
		err = r.db.TransactionWithRetry(ctx, func(tx *sql.Tx) error {
			post = nil
			st, err := r.lockSequence(ctx, tx, lp, adminIDs, userIDs)
			if err != nil {
				return err
			}
			post, err = body(tx, st)
			return err
		})
		switch {
		case err == nil:
			return post
		case errors.Is(err, errLockSetChanged):
			continue
		case errors.Is(err, ErrDeadlock):
			return ErrBusy
		default:
			return err
		}
	}
	return ErrBusy
}

func (r *ProposalRepository) lockSequence(ctx context.Context, tx *sql.Tx, lp lockParams,
	adminIDs, userIDs []string) (*lockedState, error) {
	st := &lockedState{}
	// 2. Group.
	if err := LockGroupsTx(ctx, tx, lp.groupID); err != nil {
		if errors.Is(err, ErrLockTargetMissing) {
			return nil, ErrGroupNotFound
		}
		return nil, err
	}
	// 3. Proposal.
	if lp.proposalID != "" {
		p, err := loadProposal(ctx, tx, lp.proposalID, true)
		if err != nil {
			return nil, err
		}
		if p.GroupID != lp.groupID {
			return nil, ErrProposalNotFound
		}
		st.proposal = p
	}
	// 4. Expired proposals of the group, when creating.
	if lp.creating {
		if err := r.expireDueTx(ctx, tx, lp.groupID); err != nil {
			return nil, err
		}
	}
	// 5. Users.
	if err := LockUsersTx(ctx, tx, userIDs...); err != nil {
		if errors.Is(err, ErrLockTargetMissing) {
			if strings.Contains(err.Error(), "users "+lp.callerID) {
				return nil, ErrProposalCallerGone
			}
			return nil, errLockSetChanged
		}
		return nil, err
	}
	st.locked = make(map[string]struct{}, len(userIDs))
	for _, id := range userIDs {
		st.locked[id] = struct{}{}
	}
	// 6. Caller.
	locked, err := r.users.LockForUpdateTx(ctx, tx, lp.callerID)
	if errors.Is(err, ErrUserNotFound) {
		return nil, ErrProposalCallerGone
	}
	if err != nil {
		return nil, err
	}
	if lp.confirm != nil {
		if err := lp.confirm(locked); err != nil {
			return nil, err
		}
	}
	// 7. Recheck the lock set.
	again, err := queryIDs(ctx, tx,
		`SELECT user_id FROM group_members WHERE group_id = ? AND is_admin = TRUE ORDER BY user_id LOCK IN SHARE MODE`, lp.groupID)
	if err != nil {
		return nil, err
	}
	if !sameIDList(canonicalIDs(again), adminIDs) {
		return nil, errLockSetChanged
	}
	if st.proposal != nil {
		for _, id := range []*string{st.proposal.ProposedBy, st.proposal.TargetUserID, st.proposal.SubjectUserID} {
			if id != nil {
				if _, ok := st.locked[*id]; !ok {
					return nil, errLockSetChanged
				}
			}
		}
	}
	// 8. Admin sets.
	eligible, err := EligibleAdminsTx(ctx, tx, lp.groupID)
	if err != nil {
		return nil, err
	}
	st.eligible = canonicalIDs(eligible)
	return st, nil
}

// expireDueTx locks, in ID order, and closes as expired every open or
// awaiting_acceptance proposal of the group whose expires_at has passed.
// The caller holds the group lock.
func (r *ProposalRepository) expireDueTx(ctx context.Context, tx *sql.Tx, groupID string) error {
	ids, err := queryIDs(ctx, tx, `SELECT id FROM group_proposals
		WHERE group_id = ? AND status IN ('open', 'awaiting_acceptance') AND expires_at IS NOT NULL AND expires_at < ?
		ORDER BY id FOR UPDATE`, groupID, r.now())
	if err != nil {
		return err
	}
	for _, id := range ids {
		p, err := loadProposal(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if err := r.closeTx(ctx, tx, p, models.GroupProposalExpired, "", nil); err != nil {
			return err
		}
	}
	return nil
}

// LockOpenProposalsTx locks the group's proposals in open states, in ID order, and
// returns their IDs. The caller must have just taken the group lock with LockGroupsTx,
// before any users lock (docs/LOCKING.md).
func (r *ProposalRepository) LockOpenProposalsTx(ctx context.Context, tx *sql.Tx, groupID string) ([]string, error) {
	return queryIDs(ctx, tx, `SELECT id FROM group_proposals
		WHERE group_id = ? AND status IN ('open', 'awaiting_acceptance', 'awaiting_groups', 'scheduled')
		ORDER BY id FOR UPDATE`, groupID)
}
