package services

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

type govNoticeEnv struct {
	queue  *ackTrackingQueue
	email  *mockEmailService
	users  *mockUserLookup
	worker *NotificationWorker
}

func newGovNoticeEnv() *govNoticeEnv {
	e := &govNoticeEnv{queue: newAckTrackingQueue(), email: newMockEmailService(), users: newMockUserLookup()}
	cfg := &config.NotificationConfig{WorkerInterval: time.Minute, BatchSize: 50, RateLimitDuration: 24 * time.Hour}
	e.worker = NewNotificationWorker(e.queue, e.email, NewEmailTemplates("Test App", "http://localhost/login"),
		e.users, newMockRegionLookup(), nil, cfg)
	e.users.users["u1"] = &models.User{ID: "u1", Email: "u1@example.com"}
	return e
}

func govNotice(id, userID, key, kind, resourceID string) *models.EmailNotification {
	rt := "group"
	return &models.EmailNotification{
		ID: id, UserID: userID, NotificationType: models.NotificationTypeGovernanceNotice,
		ResourceType: &rt, ResourceID: &resourceID, Status: models.NotificationStatusQueued,
		QueuedAt: time.Now().UTC(), DedupeKey: &key, NoticeKind: &kind,
	}
}

func TestGovernanceNotice_SameKeySentOnce(t *testing.T) {
	e := newGovNoticeEnv()
	_ = e.queue.Enqueue(context.Background(), govNotice("a", "u1", "k:1", "vote_needed", "g1"))
	_ = e.queue.Enqueue(context.Background(), govNotice("b", "u1", "k:1", "vote_needed", "g1"))
	if err := e.worker.processQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.email.sentEmails) != 1 {
		t.Errorf("emails sent = %d, want 1", len(e.email.sentEmails))
	}
	if len(e.queue.acks) != 2 {
		t.Errorf("acks = %d, want 2", len(e.queue.acks))
	}
}

func TestGovernanceNotice_DifferentKeysSkipContentCheck(t *testing.T) {
	e := newGovNoticeEnv()
	_ = e.queue.Enqueue(context.Background(), govNotice("a", "u1", "k:1", "vote_needed", "g1"))
	_ = e.queue.Enqueue(context.Background(), govNotice("b", "u1", "k:2", "vote_needed", "g1"))
	if err := e.worker.processQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.email.sentEmails) != 2 {
		t.Errorf("emails sent = %d, want 2", len(e.email.sentEmails))
	}
}

func TestGovernanceNotice_BypassesOldRateLimit(t *testing.T) {
	e := newGovNoticeEnv()
	e.queue.sentRecently["u1:governance_notice:g1"] = true
	_ = e.queue.Enqueue(context.Background(), govNotice("a", "u1", "k:new", "vote_needed", "g1"))
	if err := e.worker.processQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.email.sentEmails) != 1 {
		t.Errorf("emails sent = %d, want 1", len(e.email.sentEmails))
	}
}

func TestGovernanceNotice_KeylessRowStillRateLimited(t *testing.T) {
	e := newGovNoticeEnv()
	e.queue.sentRecently["u1:governance_notice:g1"] = true
	n := govNotice("a", "u1", "", "vote_needed", "g1")
	n.DedupeKey = nil
	_ = e.queue.Enqueue(context.Background(), n)
	if err := e.worker.processQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.email.sentEmails) != 0 {
		t.Errorf("emails sent = %d, want 0", len(e.email.sentEmails))
	}
}

func TestGovernanceNotice_KeylessRowStillContentChecked(t *testing.T) {
	e := newGovNoticeEnv()
	for _, id := range []string{"a", "b"} {
		n := govNotice(id, "u1", "", "vote_needed", "g1")
		n.DedupeKey = nil
		_ = e.queue.Enqueue(context.Background(), n)
	}
	if err := e.worker.processQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(e.email.sentEmails) != 1 {
		t.Errorf("emails sent = %d, want 1", len(e.email.sentEmails))
	}
}

func TestGovernanceNotice_Text(t *testing.T) {
	tpl := NewEmailTemplates("Test App", "http://localhost/login")
	secret := "SECRET-RESOURCE-ID"
	cases := map[string]string{
		"vote_needed":  "A proposal in one of your groups needs your vote.",
		"group_update": "There is an update in one of your groups.",
		"made_up_kind": "There is an update in one of your groups.",
	}
	for kind, want := range cases {
		msg := tpl.Build(govNotice("a", "u1", "k", kind, secret), &TemplateData{UserEmail: "u1@example.com"})
		if msg.Subject != "Update in one of your groups - Test App" {
			t.Errorf("%s: subject = %q", kind, msg.Subject)
		}
		for _, body := range []string{msg.TextContent, msg.HTMLContent} {
			if !strings.Contains(body, want) || !strings.Contains(body, "http://localhost/login") {
				t.Errorf("%s: body missing sentence or login URL: %s", kind, body)
			}
			if strings.Contains(body, secret) {
				t.Errorf("%s: body contains the resource ID", kind)
			}
		}
	}
	n := govNotice("a", "u1", "k", "vote_needed", "g")
	n.NoticeKind = nil
	if msg := tpl.Build(n, &TemplateData{}); !strings.Contains(msg.TextContent, "There is an update") {
		t.Error("missing kind should use the group_update sentence")
	}
}

type fakeNoticeLookup struct {
	ids []string
	err error
}

func (f *fakeNoticeLookup) NoticeRecipientIDs(ctx context.Context, groupID string) ([]string, error) {
	return f.ids, f.err
}

func groupMembersEvent() *models.EmailNotification {
	n := govNotice("evt", "", "ev:1", "group_update", "g1")
	n.NotificationType = models.NotificationTypeGroupMembersNotice
	return n
}

func TestGroupMembersNotice_FanOut(t *testing.T) {
	ctx := context.Background()
	q := newNackTrackingQueue()
	e := newGovNoticeEnv()
	e.worker.queue = q
	e.worker.SetGroupNoticeMemberLookup(&fakeNoticeLookup{ids: []string{"a", "b", "c"}})
	_ = q.Enqueue(ctx, groupMembersEvent())
	if err := e.worker.processQueue(ctx); err != nil {
		t.Fatal(err)
	}
	if len(q.notifications) != 3 {
		t.Fatalf("queued = %d, want 3", len(q.notifications))
	}
	got := map[string]int{}
	for _, n := range q.notifications {
		got[n.UserID]++
		if n.NotificationType != models.NotificationTypeGovernanceNotice || *n.DedupeKey != "ev:1" || *n.NoticeKind != "group_update" {
			t.Errorf("bad fan-out row: %+v", n)
		}
	}
	for _, u := range []string{"a", "b", "c"} {
		if got[u] != 1 {
			t.Errorf("rows for %s = %d, want 1", u, got[u])
		}
	}
	if len(q.acks) != 1 || q.acks[0] != "evt" {
		t.Errorf("acks = %v, want [evt]", q.acks)
	}
	if len(q.nacks) != 0 {
		t.Errorf("unexpected nacks: %v", q.nacks)
	}
}

func TestGroupMembersNotice_NoLookupNacks(t *testing.T) {
	ctx := context.Background()
	q := newNackTrackingQueue()
	e := newGovNoticeEnv()
	e.worker.queue = q
	_ = q.Enqueue(ctx, groupMembersEvent())
	_ = e.worker.processQueue(ctx)
	if len(q.nacks) != 1 || q.nacks[0].errorMsg != "group notice lookup not configured" {
		t.Errorf("nacks = %v", q.nacks)
	}
}

func TestGroupMembersNotice_EnqueueFailureNacks(t *testing.T) {
	ctx := context.Background()
	q := newNackTrackingQueue()
	e := newGovNoticeEnv()
	e.worker.queue = q
	e.worker.SetGroupNoticeMemberLookup(&fakeNoticeLookup{ids: []string{"a"}})
	_ = q.Enqueue(ctx, groupMembersEvent())
	q.enqueueErr = errors.New("boom") // set after the event is queued, so only the fan-out fails
	_ = e.worker.processQueue(ctx)
	if len(q.nacks) != 1 {
		t.Errorf("nacks = %v, want 1", q.nacks)
	}
}

func TestGovernanceWorker_OrderErrorsAndPanics(t *testing.T) {
	w := NewGovernanceWorker(time.Hour)
	var order []string
	w.Register(GovernanceJob{Name: "one", Run: func(context.Context) error { order = append(order, "one"); return errors.New("one failed") }})
	w.Register(GovernanceJob{Name: "two", Run: func(context.Context) error { order = append(order, "two"); panic("two blew up") }})
	w.Register(GovernanceJob{Name: "three", Run: func(context.Context) error { order = append(order, "three"); return nil }})
	err := w.RunOnce(context.Background())
	if strings.Join(order, ",") != "one,two,three" {
		t.Errorf("order = %v", order)
	}
	if err == nil || !strings.Contains(err.Error(), "one failed") || !strings.Contains(err.Error(), "two blew up") {
		t.Errorf("err = %v", err)
	}
}

func TestGovernanceWorker_RegisterPanics(t *testing.T) {
	ok := func(context.Context) error { return nil }
	mustPanic := func(name string, f func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s: expected panic", name)
			}
		}()
		f()
	}
	w := NewGovernanceWorker(time.Hour)
	w.Register(GovernanceJob{Name: "a", Run: ok})
	mustPanic("empty name", func() { w.Register(GovernanceJob{Run: ok}) })
	mustPanic("duplicate", func() { w.Register(GovernanceJob{Name: "a", Run: ok}) })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	mustPanic("after start", func() { w.Register(GovernanceJob{Name: "b", Run: ok}) })
}

func TestGovernanceWorker_StartRunsAndStops(t *testing.T) {
	var runs atomic.Int32
	w := NewGovernanceWorker(20 * time.Millisecond)
	w.Register(GovernanceJob{Name: "count", Run: func(context.Context) error { runs.Add(1); return nil }})
	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for runs.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if runs.Load() < 3 {
		t.Fatalf("runs = %d, want at least 3", runs.Load())
	}
	cancel()
	time.Sleep(100 * time.Millisecond) // let an in-flight run finish
	after := runs.Load()
	time.Sleep(150 * time.Millisecond)
	if runs.Load() != after {
		t.Errorf("jobs ran after cancel: %d -> %d", after, runs.Load())
	}
}

// TestGovernanceWorker_StartRunsAtOnce uses a one-hour interval, so only the
// startup run can satisfy it: a missing startup run would delay jobs an hour.
func TestGovernanceWorker_StartRunsAtOnce(t *testing.T) {
	ran := make(chan struct{}, 1)
	w := NewGovernanceWorker(time.Hour)
	w.Register(GovernanceJob{Name: "first", Run: func(context.Context) error {
		select {
		case ran <- struct{}{}:
		default:
		}
		return nil
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)

	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("job did not run at start")
	}
}

func TestGovernanceWorker_StartCancelledRunsNothing(t *testing.T) {
	var runs atomic.Int32
	w := NewGovernanceWorker(10 * time.Millisecond)
	w.Register(GovernanceJob{Name: "count", Run: func(context.Context) error { runs.Add(1); return nil }})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w.Start(ctx)
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 0 {
		t.Errorf("runs = %d, want 0", runs.Load())
	}
}

func TestGovernanceWorker_CancelDuringRunSkipsLaterJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var second atomic.Int32
	w := NewGovernanceWorker(time.Hour)
	w.Register(GovernanceJob{Name: "first", Run: func(context.Context) error { cancel(); return nil }})
	w.Register(GovernanceJob{Name: "second", Run: func(context.Context) error { second.Add(1); return nil }})
	_ = w.RunOnce(ctx)
	if second.Load() != 0 {
		t.Errorf("second job ran %d times after cancellation", second.Load())
	}
}
