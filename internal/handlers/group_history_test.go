package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

type historyFixture struct {
	suite *GroupTestSuite
	group string
	admin *models.User
}

func (f *historyFixture) user(name string, super bool) *models.User {
	u := f.suite.createTestUser(name+"_"+uuid.New().String()[:6], models.TierVouched, super)
	f.suite.t.Cleanup(func() {
		_, _ = f.suite.db.ExecContext(context.Background(), "DELETE FROM group_history WHERE actor_user_id = ? OR hidden_from_user_id = ?", u.ID, u.ID)
		f.suite.cleanup([]string{u.ID}, nil, nil)
	})
	return u
}

func (f *historyFixture) member(u *models.User, admin bool) {
	if err := f.suite.groupRepo.AddMember(context.Background(), f.group, u.ID, admin, false); err != nil {
		f.suite.t.Fatalf("add member: %v", err)
	}
}

func newHistoryFixture(t *testing.T) *historyFixture {
	suite := setupGroupTestSuite(t)
	f := &historyFixture{suite: suite, group: uuid.New().String()}
	ctx := context.Background()
	if _, err := suite.db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, ?)", f.group, "hist_"+f.group[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM group_history WHERE group_id = ?", f.group)
		suite.cleanup(nil, nil, []string{f.group})
	})
	f.admin = f.user("histadmin", false)
	f.member(f.admin, true)
	return f
}

func (f *historyFixture) add(actor *string, at time.Time, mut func(*models.GroupHistoryEntry)) string {
	e := models.GroupHistoryEntry{ID: uuid.New().String(), GroupID: f.group, ActorUserID: actor, ActorKind: "admin", Action: "test_action", CreatedAt: at}
	if mut != nil {
		mut(&e)
	}
	tx, err := f.suite.db.BeginTx(context.Background(), nil)
	if err != nil {
		f.suite.t.Fatal(err)
	}
	if err := database.NewGroupHistoryRepository(f.suite.db).AddTx(context.Background(), tx, e); err != nil {
		f.suite.t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		f.suite.t.Fatal(err)
	}
	return e.ID
}

func (f *historyFixture) get(u *models.User, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/v1/groups/"+f.group+"/history?"+query, nil)
	q := req.URL.Query()
	q.Set("id", f.group)
	req.URL.RawQuery = q.Encode()
	req = req.WithContext(middleware.ContextWithUser(req.Context(), f.suite.claimsForUser(u)))
	rec := httptest.NewRecorder()
	f.suite.handler.ListHistory(rec, req)
	return rec
}

type historyResp struct {
	Entries      []map[string]any `json:"entries"`
	NextBefore   *string          `json:"next_before"`
	NextBeforeID *string          `json:"next_before_id"`
}

func decodeHistory(t *testing.T, rec *httptest.ResponseRecorder) historyResp {
	t.Helper()
	var r historyResp
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("decode: %v: %s", err, rec.Body.String())
	}
	return r
}

func TestGroupHistory_Access(t *testing.T) {
	f := newHistoryFixture(t)
	f.add(&f.admin.ID, time.Now().UTC(), nil)

	if rec := f.get(f.admin, ""); rec.Code != 200 || len(decodeHistory(t, rec).Entries) != 1 {
		t.Errorf("eligible admin: %d %s", rec.Code, rec.Body.String())
	}
	member := f.user("histmember", false)
	f.member(member, false)
	if rec := f.get(member, ""); rec.Code != http.StatusForbidden {
		t.Errorf("member: %d", rec.Code)
	}
	outsider := f.user("histout", false)
	if rec := f.get(outsider, ""); rec.Code != http.StatusNotFound {
		t.Errorf("non-member: %d", rec.Code)
	}
	super := f.user("histsuper", true)
	if rec := f.get(super, ""); rec.Code != http.StatusNotFound {
		t.Errorf("superuser non-member: %d", rec.Code)
	}
	superAdmin := f.user("histsuperadm", true)
	f.member(superAdmin, true)
	if rec := f.get(superAdmin, ""); rec.Code != http.StatusForbidden {
		t.Errorf("superuser admin: %d", rec.Code)
	}
	banned := f.user("histbanned", false)
	f.member(banned, true)
	_, _ = f.suite.db.ExecContext(context.Background(), "INSERT INTO group_blocked_users (id, group_id, user_id) VALUES (?, ?, ?)", uuid.New().String(), f.group, banned.ID)
	if rec := f.get(banned, ""); rec.Code != http.StatusForbidden {
		t.Errorf("banned admin: %d", rec.Code)
	}
	if rec := f.get(f.admin, "limit=abc"); rec.Code != 400 {
		t.Errorf("bad limit: %d", rec.Code)
	}
}

func TestGroupHistory_NotConfigured(t *testing.T) {
	f := newHistoryFixture(t)
	f.suite.handler.SetGroupHistoryRepository(nil)
	if rec := f.get(f.admin, ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("unconfigured: %d", rec.Code)
	}
}

func TestGroupHistory_ActorUsernameAndKeys(t *testing.T) {
	f := newHistoryFixture(t)
	ctx := context.Background()
	hard := f.user("hardgone", false)
	soft := f.user("softgone", false)
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.add(&f.admin.ID, now, nil)
	f.add(&hard.ID, now.Add(time.Second), nil)
	f.add(&soft.ID, now.Add(2*time.Second), nil)
	f.add(nil, now.Add(3*time.Second), nil)
	if err := f.suite.userRepo.SoftDelete(ctx, soft.ID, uuid.New().String(), "fp"); err != nil {
		t.Fatal(err)
	}
	// An entry written after the soft deletion still shows no username.
	f.add(&soft.ID, now.Add(4*time.Second), nil)
	// Hard deletion clears actor_user_id; the entry stays.
	if err := f.suite.userRepo.Delete(ctx, hard.ID, "fp"); err != nil {
		t.Fatal(err)
	}

	rec := f.get(f.admin, "")
	r := decodeHistory(t, rec)
	if len(r.Entries) != 5 {
		t.Fatalf("entries = %d: %s", len(r.Entries), rec.Body.String())
	}
	named := 0
	for _, e := range r.Entries {
		keys := []string{}
		for k := range e {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		want := []string{"action", "actor_kind", "actor_user_id", "actor_username", "created_at", "id", "proposal_id", "target_id", "target_type"}
		if len(keys) != len(want) {
			t.Fatalf("keys = %v", keys)
		}
		for i := range keys {
			if keys[i] != want[i] {
				t.Fatalf("keys = %v", keys)
			}
		}
		if e["actor_username"] != nil {
			named++
		}
	}
	if named != 1 {
		t.Errorf("entries with a username = %d, want 1 (the live admin)", named)
	}
	if body := rec.Body.String(); json.Valid([]byte(body)) && strings.Contains(body, "deleted-") {
		t.Error("placeholder username leaked")
	}
}

func TestGroupHistory_HiddenFromCaller(t *testing.T) {
	f := newHistoryFixture(t)
	other := f.user("histother", false)
	f.member(other, true)
	id := f.add(nil, time.Now().UTC(), func(e *models.GroupHistoryEntry) { e.HiddenFromUserID = &f.admin.ID; e.ActorKind = "system" })

	if r := decodeHistory(t, f.get(f.admin, "")); len(r.Entries) != 0 {
		t.Error("hidden entry visible to its target")
	}
	r := decodeHistory(t, f.get(other, ""))
	if len(r.Entries) != 1 || r.Entries[0]["id"] != id {
		t.Error("hidden entry not visible to other admin")
	}
}

func TestGroupHistory_Pagination(t *testing.T) {
	f := newHistoryFixture(t)
	base := time.Now().UTC().Truncate(time.Second)
	sys := func(e *models.GroupHistoryEntry) { e.ActorKind = "system" }
	// Newest first: e5 > e4 > {t2, t1 tied} > e1. e5 and e4 differ only by
	// microseconds within the same second; a limit-1 first page puts the page
	// boundary between them. Pages of 2 put it between e4 and the tie.
	e1 := f.add(nil, base, sys)
	tie := base.Add(time.Second)
	t1 := f.add(nil, tie, func(e *models.GroupHistoryEntry) { sys(e); e.ID = "00000000-0000-0000-0000-00000000000a" })
	t2 := f.add(nil, tie, func(e *models.GroupHistoryEntry) { sys(e); e.ID = "00000000-0000-0000-0000-00000000000b" })
	e4 := f.add(nil, base.Add(2*time.Second+100*time.Microsecond), sys)
	e5 := f.add(nil, base.Add(2*time.Second+456*time.Microsecond), sys)

	// Boundary between e5 and e4: a cursor truncated to seconds would skip e4.
	m := decodeHistory(t, f.get(f.admin, "limit=1"))
	if len(m.Entries) != 1 || m.Entries[0]["id"] != e5 || m.NextBefore == nil || m.NextBeforeID == nil {
		t.Fatalf("micro page 1: %+v", m)
	}
	if want := base.Add(2*time.Second + 456*time.Microsecond).Format(time.RFC3339Nano); *m.NextBefore != want {
		t.Errorf("next_before = %s, want %s", *m.NextBefore, want)
	}
	m2 := decodeHistory(t, f.get(f.admin, url.Values{"limit": {"1"}, "before": {*m.NextBefore}, "before_id": {*m.NextBeforeID}}.Encode()))
	if len(m2.Entries) != 1 || m2.Entries[0]["id"] != e4 {
		t.Fatalf("micro page 2 should be e4: %+v", m2.Entries)
	}

	r1 := decodeHistory(t, f.get(f.admin, "limit=2"))
	if len(r1.Entries) != 2 || r1.NextBefore == nil || r1.NextBeforeID == nil {
		t.Fatalf("page 1: %+v", r1)
	}
	if r1.Entries[0]["id"] != e5 || r1.Entries[1]["id"] != e4 {
		t.Fatalf("page 1 ids: %v", r1.Entries)
	}
	if want := base.Add(2*time.Second + 100*time.Microsecond).Format(time.RFC3339Nano); *r1.NextBefore != want {
		t.Errorf("next_before = %s, want %s", *r1.NextBefore, want)
	}
	if _, err := time.Parse(time.RFC3339Nano, *r1.NextBefore); err != nil {
		t.Errorf("next_before not RFC3339Nano: %v", err)
	}

	// Page 2 splits the tied pair from e1 and from page 1.
	q := url.Values{"limit": {"2"}, "before": {*r1.NextBefore}, "before_id": {*r1.NextBeforeID}}
	r2 := decodeHistory(t, f.get(f.admin, q.Encode()))
	if len(r2.Entries) != 2 || r2.Entries[0]["id"] != t2 || r2.Entries[1]["id"] != t1 {
		t.Fatalf("page 2: %+v", r2.Entries)
	}
	if r2.NextBefore == nil || r2.NextBeforeID == nil {
		t.Fatal("full page 2 should carry a cursor")
	}

	// Page 3 splits the tie: limit 1 pages return each tied entry exactly once.
	q1 := url.Values{"limit": {"1"}, "before": {*r1.NextBefore}, "before_id": {*r1.NextBeforeID}}
	a := decodeHistory(t, f.get(f.admin, q1.Encode()))
	if len(a.Entries) != 1 || a.Entries[0]["id"] != t2 || a.NextBefore == nil {
		t.Fatalf("tie page a: %+v", a)
	}
	b := decodeHistory(t, f.get(f.admin, url.Values{"limit": {"1"}, "before": {*a.NextBefore}, "before_id": {*a.NextBeforeID}}.Encode()))
	if len(b.Entries) != 1 || b.Entries[0]["id"] != t1 {
		t.Fatalf("tie page b: %+v", b)
	}

	r3 := decodeHistory(t, f.get(f.admin, url.Values{"limit": {"2"}, "before": {*r2.NextBefore}, "before_id": {*r2.NextBeforeID}}.Encode()))
	if len(r3.Entries) != 1 || r3.Entries[0]["id"] != e1 || r3.NextBefore != nil || r3.NextBeforeID != nil {
		t.Errorf("last page: %+v", r3)
	}

	empty := decodeHistory(t, f.get(f.admin, url.Values{"before": {"2000-01-01T00:00:00Z"}, "before_id": {"x"}}.Encode()))
	if empty.Entries == nil || len(empty.Entries) != 0 {
		t.Error("entries must be [] not null")
	}

	for _, bad := range []string{"before=2020-01-01T00:00:00Z", "before_id=x", "before=garbage&before_id=x"} {
		if rec := f.get(f.admin, bad); rec.Code != 400 {
			t.Errorf("%q: %d", bad, rec.Code)
		}
	}
}

func TestGroupHistory_Routing(t *testing.T) {
	f := newHistoryFixture(t)
	f.add(nil, time.Now().UTC(), func(e *models.GroupHistoryEntry) { e.ActorKind = "system" })
	router := NewRouter(nil, nil, nil, nil, nil, nil, nil, f.suite.handler, nil, f.suite.jwtAuth, nil, nil, nil, nil, nil).Setup()
	token, err := f.suite.jwtAuth.GenerateToken(f.admin)
	if err != nil {
		t.Fatal(err)
	}
	do := func(method, tok string) int {
		req := httptest.NewRequest(method, "/api/v1/groups/"+f.group+"/history", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := do("GET", token); c != 200 {
		t.Errorf("GET: %d", c)
	}
	if c := do("POST", token); c != 405 {
		t.Errorf("POST: %d", c)
	}
	if c := do("GET", ""); c != 401 {
		t.Errorf("no token: %d", c)
	}
}
