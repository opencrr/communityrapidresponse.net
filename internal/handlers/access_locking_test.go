package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// waitForLockWaits polls INNODB_LOCK_WAITS every 250 ms until n transactions wait on a lock that
// the hold transaction owns, failing after 5 s. Waits blocked by anything else, such as tests in
// another package run against the same server, are not counted.
func waitForLockWaits(t *testing.T, db *database.DB, hold *sql.Tx, n int) {
	t.Helper()
	var holder int64
	if err := hold.QueryRowContext(context.Background(), "SELECT CONNECTION_ID()").Scan(&holder); err != nil {
		t.Fatalf("holder connection id: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := db.QueryRowContext(context.Background(),
			`SELECT COUNT(DISTINCT w.requesting_trx_id)
			   FROM information_schema.INNODB_LOCK_WAITS w
			   JOIN information_schema.INNODB_TRX b ON b.trx_id = w.blocking_trx_id
			  WHERE b.trx_mysql_thread_id = ?`, holder).Scan(&waiting); err != nil {
			t.Fatalf("poll INNODB_LOCK_WAITS: %v", err)
		}
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d calls waited on the held lock", waiting, n)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// holdGroupLock opens a transaction that holds the group's row lock.
func holdGroupLock(t *testing.T, db *database.DB, groupID string) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if err := database.LockGroupsTx(context.Background(), tx, groupID); err != nil {
		t.Fatalf("lock group: %v", err)
	}
	return tx
}

type handlerResult struct {
	code int
	body map[string]interface{}
}

func recordResult(rec *httptest.ResponseRecorder) handlerResult {
	var body map[string]interface{}
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return handlerResult{code: rec.Code, body: body}
}

func createChatRequest(groupID string, claims *middleware.Claims, body models.CreateGroupSignalGroupRequest) *http.Request {
	bodyBytes, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/v1/groups/"+groupID+"/signal-groups", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	q := req.URL.Query()
	q.Set("id", groupID)
	req.URL.RawQuery = q.Encode()
	return req.WithContext(middleware.ContextWithUser(req.Context(), claims))
}

// startCreate runs CreateSignalGroup in the background and returns a channel for its result.
func startCreate(suite *GroupTestSuite, groupID string, claims *middleware.Claims, body models.CreateGroupSignalGroupRequest) <-chan handlerResult {
	out := make(chan handlerResult, 1)
	go func() {
		rec := httptest.NewRecorder()
		suite.handler.CreateSignalGroup(rec, createChatRequest(groupID, claims, body))
		out <- recordResult(rec)
	}()
	return out
}

func awaitResult(t *testing.T, ch <-chan handlerResult) handlerResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(15 * time.Second):
		t.Fatal("the handler never returned")
		return handlerResult{}
	}
}

func countChats(t *testing.T, suite *GroupTestSuite, groupID string) int {
	t.Helper()
	var n int
	if err := suite.db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM signal_groups WHERE owner_group_id = ?", groupID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// twoAdminGroup creates an active group with two admins.
func twoAdminGroup(t *testing.T, suite *GroupTestSuite, label string) (groupID string, creator, other *models.User) {
	t.Helper()
	creator = suite.createTestUser(label+"_creator", models.TierVouched, false)
	creator.VouchVerified = true
	other = suite.createTestUser(label+"_other", models.TierVouched, false)
	region := suite.createTestRegion("Region_"+label, models.RegionTypeCity, nil)
	ctx := context.Background()
	_ = suite.regionRepo.AddUserToRegion(ctx, creator.ID, region.ID, true)
	groupID = suite.createActiveGroupForSignalTests(creator, region)
	t.Cleanup(func() { suite.cleanup([]string{creator.ID, other.ID}, []string{region.ID}, []string{groupID}) })
	if err := suite.groupRepo.AddMember(ctx, groupID, other.ID, true, false); err != nil {
		t.Fatalf("AddMember: %v", err)
	}
	return groupID, creator, other
}

func TestGroupHandler_CreateSignalGroup_CreatorDemotedWhileWaiting(t *testing.T) {
	for _, tier := range []string{"trusted", "open"} {
		t.Run(tier, func(t *testing.T) {
			suite := setupGroupTestSuite(t)
			groupID, creator, other := twoAdminGroup(t, suite, "demote_"+tier)
			ctx := context.Background()

			body := models.CreateGroupSignalGroupRequest{GroupName: "Chat", AccessTier: tier}
			if tier != "open" {
				otherKey := generateTestRSA2048PublicKey(t)
				if err := database.NewEncryptionKeyRepository(suite.db).Create(ctx, &models.UserEncryptionKey{
					UserID: other.ID, PublicKey: otherKey, WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012",
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_, _ = suite.db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id = ?", other.ID)
				})
				payload, iv := "payload", "iv_123456789012"
				body.EncryptedPayload, body.EncryptionIV = &payload, &iv
				body.WrappedKeys = []models.WrappedKeyEntry{{UserID: other.ID, WrappedDEK: generateTestWrappedDEK()}}
				body.RecipientPublicKeys = map[string]string{other.ID: otherKey}
			}

			hold := holdGroupLock(t, suite.db, groupID)
			result := startCreate(suite, groupID, suite.claimsForUser(creator), body)
			waitForLockWaits(t, suite.db, hold, 1)
			if _, err := hold.ExecContext(ctx, "UPDATE group_members SET is_admin = FALSE WHERE group_id = ? AND user_id = ?", groupID, creator.ID); err != nil {
				t.Fatal(err)
			}
			if err := hold.Commit(); err != nil {
				t.Fatal(err)
			}

			res := awaitResult(t, result)
			if res.code != http.StatusForbidden || res.body["error"] != "forbidden" {
				t.Fatalf("response = %d %v, want 403 forbidden", res.code, res.body)
			}
			if n := countChats(t, suite, groupID); n != 0 {
				t.Errorf("%d chats exist, want none", n)
			}
		})
	}
}

func TestGroupHandler_CreateSignalGroup_OneRequestTakesTheLastSlot(t *testing.T) {
	suite := setupGroupTestSuite(t)
	groupID, creator, _ := twoAdminGroup(t, suite, "lastslot")
	ctx := context.Background()
	for i := 0; i < maxSignalGroupsPerOwnerGroup-1; i++ {
		sg := &models.SignalGroup{OwnerGroupID: &groupID, GroupName: "Existing " + uuid.New().String()[:6], AccessTier: models.AccessTierOpen, CreatedBy: &creator.ID}
		if err := suite.signalGroupRepo.CreateForOwnerGroup(ctx, sg); err != nil {
			t.Fatalf("seed chat: %v", err)
		}
	}

	hold := holdGroupLock(t, suite.db, groupID)
	body := models.CreateGroupSignalGroupRequest{GroupName: "Racer", AccessTier: "open"}
	first := startCreate(suite, groupID, suite.claimsForUser(creator), body)
	second := startCreate(suite, groupID, suite.claimsForUser(creator), body)
	waitForLockWaits(t, suite.db, hold, 2)
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}

	results := []handlerResult{awaitResult(t, first), awaitResult(t, second)}
	created, limited := 0, 0
	for _, res := range results {
		switch {
		case res.code == http.StatusCreated:
			created++
		case res.code == http.StatusBadRequest && res.body["error"] == "limit_reached":
			limited++
		default:
			t.Errorf("unexpected response %d %v", res.code, res.body)
		}
	}
	if created != 1 || limited != 1 {
		t.Errorf("created=%d limited=%d, want 1 and 1", created, limited)
	}
	if n := countChats(t, suite, groupID); n != maxSignalGroupsPerOwnerGroup {
		t.Errorf("%d chats, want exactly %d", n, maxSignalGroupsPerOwnerGroup)
	}
}

func TestGroupHandler_CreateSignalGroup_GroupDeletedWhileWaiting(t *testing.T) {
	suite := setupGroupTestSuite(t)
	groupID, creator, _ := twoAdminGroup(t, suite, "deleted")
	ctx := context.Background()

	hold := holdGroupLock(t, suite.db, groupID)
	result := startCreate(suite, groupID, suite.claimsForUser(creator), models.CreateGroupSignalGroupRequest{GroupName: "Chat", AccessTier: "open"})
	waitForLockWaits(t, suite.db, hold, 1)
	for _, q := range []string{
		"DELETE FROM group_members WHERE group_id = ?",
		"DELETE FROM group_regions WHERE group_id = ?",
		"DELETE FROM `groups` WHERE id = ?",
	} {
		if _, err := hold.ExecContext(ctx, q, groupID); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}

	res := awaitResult(t, result)
	if res.code != http.StatusNotFound || res.body["error"] != "not_found" || res.body["message"] != "Group not found" {
		t.Fatalf("response = %d %v, want 404 not_found", res.code, res.body)
	}
}

// rekeyFixture is a group-owned chat with a caller and a flagged target, both holding keys.
type rekeyFixture struct {
	suite      *GroupTestSuite
	handler    *EncryptionHandler
	owner      string
	caller     *models.User
	target     *models.User
	targetKey  string
	secretID   string
	callerAuth *middleware.Claims
}

func newRekeyFixture(t *testing.T, label string) *rekeyFixture {
	t.Helper()
	suite := setupGroupTestSuite(t)
	ctx := context.Background()
	caller := encCreateUser(t, suite.db, label+"_caller")
	target := encCreateUser(t, suite.db, label+"_target")
	region := encCreateRegion(t, suite.db, caller.ID, "Rekey "+label)
	chat := encCreateSignalGroup(t, suite.db, region.ID, caller.ID)
	owner := *chat.OwnerGroupID
	encAddGroupMembers(t, suite.db, owner, false, target.ID)

	keyRepo := database.NewEncryptionKeyRepository(suite.db)
	targetKey := generateTestRSA2048PublicKey(t)
	for id, pub := range map[string]string{caller.ID: generateTestRSA2048PublicKey(t), target.ID: targetKey} {
		if err := keyRepo.Create(ctx, &models.UserEncryptionKey{UserID: id, PublicKey: pub, WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012"}); err != nil {
			t.Fatal(err)
		}
	}
	secretRepo := suite.encryptedSecretRepo
	secret := &models.EncryptedSecret{SecretType: models.SecretTypeSignalInvite, SignalGroupID: &chat.ID, EncryptedPayload: "p", EncryptionIV: "iv_123456789012", UpdatedBy: caller.ID}
	if err := secretRepo.Create(ctx, secret, []models.WrappedKeyEntry{{UserID: caller.ID, WrappedDEK: "dek_caller"}, {UserID: target.ID, WrappedDEK: "dek_target"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", chat.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", caller.ID, target.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM audit_log WHERE user_id IN (?, ?)", caller.ID, target.ID)
		suite.cleanup([]string{caller.ID, target.ID}, []string{region.ID}, nil)
	})
	if _, err := suite.db.ExecContext(ctx, "UPDATE encrypted_secret_keys SET rekey_needed = TRUE WHERE secret_id = ? AND user_id = ?", secret.ID, target.ID); err != nil {
		t.Fatal(err)
	}

	handler := NewEncryptionHandler(suite.db, keyRepo, secretRepo, database.NewRegionRepository(suite.db), database.NewSchoolRepository(suite.db),
		suite.userRepo, suite.groupRepo, suite.signalGroupRepo, database.NewConnectionRepository(suite.db), suite.auditRepo)
	return &rekeyFixture{
		suite: suite, handler: handler, owner: owner, caller: caller, target: target, targetKey: targetKey, secretID: secret.ID,
		callerAuth: &middleware.Claims{UserID: caller.ID, Username: caller.Username, Email: caller.Email, VerificationTier: models.TierPostcard, TokenType: middleware.TokenTypeFull},
	}
}

func (f *rekeyFixture) startRekey() <-chan handlerResult {
	body, _ := json.Marshal(models.SubmitRekeysRequest{Rekeys: []models.RekeyEntry{
		{SecretID: f.secretID, TargetUserID: f.target.ID, WrappedDEK: generateTestWrappedDEK(), TargetPublicKey: f.targetKey},
	}})
	out := make(chan handlerResult, 1)
	go func() {
		rec := httptest.NewRecorder()
		f.handler.SubmitRekeys(rec, authenticatedRequest(http.MethodPost, "/api/v1/encryption/rekey", body, f.callerAuth))
		out <- recordResult(rec)
	}()
	return out
}

func TestEncryptionHandler_SubmitRekeys_WaitsForTheGroupBeforeAnyKeyRow(t *testing.T) {
	f := newRekeyFixture(t, "rkgl")
	ctx := context.Background()

	hold := holdGroupLock(t, f.suite.db, f.owner)
	result := f.startRekey()
	waitForLockWaits(t, f.suite.db, hold, 1)

	probe, err := f.suite.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := probe.QueryRowContext(ctx, "SELECT user_id FROM user_encryption_keys WHERE user_id = ? FOR UPDATE NOWAIT", f.target.ID).Scan(&id); err != nil {
		t.Errorf("the target's key row was locked before the group: %v", err)
	}
	_ = probe.Rollback()

	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	res := awaitResult(t, result)
	if res.code != http.StatusOK || res.body["rekeyed"] != float64(1) {
		t.Fatalf("response = %d %v, want 200 rekeyed 1", res.code, res.body)
	}
}

func TestEncryptionHandler_SubmitRekeys_ConnectionGainsAGroupMidRekey(t *testing.T) {
	f := newRekeyFixture(t, "rkcg")
	ctx := context.Background()
	db := f.suite.db

	// Move the chat to a connection of two groups: the caller's group and an empty one.
	other := uuid.New().String()
	third := uuid.New().String()
	connID := uuid.New().String()
	for _, g := range []string{other, third} {
		if _, err := db.ExecContext(ctx, "INSERT INTO `groups` (id, name) VALUES (?, ?)", g, "conn_"+g[:8]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO connections (id, name) VALUES (?, ?)", connID, "conn "+connID[:8]); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{f.owner, other} {
		if _, err := db.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, g); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, "UPDATE signal_groups SET owner_group_id = NULL, connection_id = ? WHERE id = (SELECT signal_group_id FROM encrypted_secrets WHERE id = ?)", connID, f.secretID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", f.secretID)
		_, _ = db.ExecContext(ctx, "DELETE FROM connections WHERE id = ?", connID)
		_, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id IN (?, ?)", other, third)
	})

	var mu sync.Mutex
	var calls [][]string
	database.SecretScopeLockHook = func(ids []string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, ids)
	}
	t.Cleanup(func() { database.SecretScopeLockHook = nil })

	// A transaction holds one member group's lock and adds a third group to the connection.
	hold := holdGroupLock(t, db, f.owner)
	result := f.startRekey()
	waitForLockWaits(t, db, hold, 1)
	if _, err := hold.ExecContext(ctx, "INSERT INTO connection_members (id, connection_id, group_id) VALUES (?, ?, ?)", uuid.New().String(), connID, third); err != nil {
		t.Fatal(err)
	}
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}

	res := awaitResult(t, result)
	if res.code != http.StatusOK || res.body["rekeyed"] != float64(1) {
		t.Fatalf("response = %d %v, want 200 rekeyed 1", res.code, res.body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) == 0 {
		t.Fatal("the scope locks were never taken")
	}
	want := []string{f.owner, other, third}
	sort.Strings(want)
	got := calls[len(calls)-1]
	if len(got) != len(want) {
		t.Fatalf("the last attempt locked %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("the last attempt locked %v, want %v", got, want)
		}
	}
}

// Postcard verification inserts placeholders for the newly verified person while RotateKeys
// rotates their keypair. The rotation holds the users row and then locks the key row. The
// placeholder transaction once read the key row first and then waited for the users row inside
// its INSERT … SELECT, so the two deadlocked and the rotation failed with error 1213. It now locks
// the users row, then the key row, before any read, so it waits behind the rotation and both
// commit: the key is replaced and the placeholder exists.
func TestVerificationHandler_PlaceholdersWaitForKeyRotation(t *testing.T) {
	suite := setupGroupTestSuite(t)
	ctx := context.Background()
	admin := encCreateUser(t, suite.db, "vrot_admin")
	member := encCreateUser(t, suite.db, "vrot_member")
	region := encCreateRegion(t, suite.db, admin.ID, "Verify rotate")
	chat := encCreateSignalGroup(t, suite.db, region.ID, admin.ID)
	encAddGroupMembers(t, suite.db, *chat.OwnerGroupID, false, member.ID)

	keyRepo := database.NewEncryptionKeyRepository(suite.db)
	for _, id := range []string{admin.ID, member.ID} {
		if err := keyRepo.Create(ctx, &models.UserEncryptionKey{UserID: id, PublicKey: "pub_" + id[:8], WrappedPrivateKey: "priv", KeySalt: "salt_1234567890123", KeyIV: "iv_123456789012"}); err != nil {
			t.Fatal(err)
		}
	}
	secret := &models.EncryptedSecret{SecretType: models.SecretTypeSignalInvite, SignalGroupID: &chat.ID, EncryptedPayload: "p", EncryptionIV: "iv_123456789012", UpdatedBy: admin.ID}
	if err := suite.encryptedSecretRepo.Create(ctx, secret, []models.WrappedKeyEntry{{UserID: admin.ID, WrappedDEK: "dek_admin"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", chat.ID)
		_, _ = suite.db.ExecContext(ctx, "DELETE FROM user_encryption_keys WHERE user_id IN (?, ?)", admin.ID, member.ID)
		suite.cleanup([]string{admin.ID, member.ID}, []string{region.ID}, nil)
	})

	// The rotation, as RotateKeys does it: lock the users row and stay open.
	rotation, err := suite.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rotation.Rollback() })
	if _, err := suite.userRepo.LockForUpdateTx(ctx, rotation, member.ID); err != nil {
		t.Fatalf("lock user: %v", err)
	}

	// The verification's placeholder step must wait on that row before it reads the key row.
	handler := NewVerificationHandler(suite.db, database.NewVerificationRepository(suite.db), suite.userRepo, suite.regionRepo, nil, nil, nil)
	done := make(chan struct{})
	go func() {
		handler.insertResidentPlaceholders(httptest.NewRequest(http.MethodPost, "/api/v1/verification/confirm", nil), member.ID)
		close(done)
	}()
	waitForLockWaits(t, suite.db, rotation, 1)

	// The rotation locks the key row, replaces the key, flags the rows and commits.
	stored, err := keyRepo.GetByUserIDForUpdateTx(ctx, rotation, member.ID)
	if err != nil {
		t.Fatalf("lock key row while the placeholder step waits: %v", err)
	}
	rotated := &models.UserEncryptionKey{UserID: member.ID, PublicKey: stored.PublicKey + "_rotated", WrappedPrivateKey: "priv2", KeySalt: "salt_1234567890124", KeyIV: "iv_123456789013"}
	if err := keyRepo.ReplaceKeysTx(ctx, rotation, rotated); err != nil {
		t.Fatalf("replace keys: %v", err)
	}
	if err := suite.encryptedSecretRepo.FlagRekeyForUserTx(ctx, rotation, member.ID); err != nil {
		t.Fatalf("flag rekeys: %v", err)
	}
	if err := rotation.Commit(); err != nil {
		t.Fatalf("rotation commit: %v", err)
	}

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("placeholder step never finished")
	}

	var publicKey string
	if err := suite.db.QueryRowContext(ctx, "SELECT public_key FROM user_encryption_keys WHERE user_id = ?", member.ID).Scan(&publicKey); err != nil {
		t.Fatal(err)
	}
	if publicKey != rotated.PublicKey {
		t.Errorf("public_key = %q, want the rotated key %q", publicKey, rotated.PublicKey)
	}
	var placeholders int
	if err := suite.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM encrypted_secret_keys WHERE secret_id = ? AND user_id = ? AND wrapped_dek = '' AND rekey_needed = TRUE",
		secret.ID, member.ID).Scan(&placeholders); err != nil {
		t.Fatal(err)
	}
	if placeholders != 1 {
		t.Errorf("placeholders for the verified member = %d, want 1", placeholders)
	}
}
