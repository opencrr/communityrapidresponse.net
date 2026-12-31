package database

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
)

const (
	m065Up   = "../../migrations/065_encrypted_secret_versions.up.sql"
	m065Down = "../../migrations/065_encrypted_secret_versions.down.sql"
	m065Pre  = "m065_"
)

var m065Names = []string{"encrypted_secret_versions", "encrypted_secret_keys", "encrypted_secrets", "user_encryption_keys", "wrap_revision_seq"}

func TestMigration065_UpDown(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	tbl := func(n string) string { return m065Pre + n }
	// drop runs on the pool, not conn: t.Cleanup runs after the deferred conn.Close.
	drop := func() {
		for _, n := range []string{"encrypted_secret_keys", "encrypted_secret_versions", "encrypted_secrets", "user_encryption_keys"} {
			_, _ = db.ExecContext(ctx, "DROP TABLE IF EXISTS "+tbl(n))
		}
		_, _ = db.ExecContext(ctx, "DROP SEQUENCE IF EXISTS "+tbl("wrap_revision_seq"))
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	const tail = " ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci"

	// setup builds the pre-065 tables (as of 058: nullable updated_by with ON DELETE SET NULL, and
	// group_rotation_pending from 051) with three secrets, one with no updater, and three keys.
	setup := func() (u1, u2 string) {
		t.Helper()
		drop()
		// A check that aborted in an earlier subtest leaves its temporary table on this connection.
		exec("DROP TEMPORARY TABLE IF EXISTS migration_065_check")
		u1, u2 = encCreateUser(t, db, "m065a_"+uuid.New().String()[:6]).ID, encCreateUser(t, db, "m065b_"+uuid.New().String()[:6]).ID
		t.Cleanup(func() {
			drop()
			_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id IN (?, ?)", u1, u2)
		})
		exec("CREATE TABLE " + tbl("user_encryption_keys") + " (user_id CHAR(36) PRIMARY KEY, FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE)" + tail)
		exec("CREATE TABLE " + tbl("encrypted_secrets") + ` (
			id CHAR(36) PRIMARY KEY,
			secret_type VARCHAR(50) NOT NULL,
			encrypted_payload TEXT NOT NULL,
			encryption_iv CHAR(24) NOT NULL,
			updated_by CHAR(36) NULL,
			updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL
		)` + tail)
		exec("CREATE TABLE " + tbl("encrypted_secret_keys") + ` (
			secret_id CHAR(36) NOT NULL,
			user_id CHAR(36) NOT NULL,
			wrapped_dek TEXT NOT NULL,
			rekey_needed BOOLEAN DEFAULT FALSE,
			created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			group_rotation_pending BOOLEAN NOT NULL DEFAULT FALSE,
			PRIMARY KEY (secret_id, user_id),
			FOREIGN KEY (secret_id) REFERENCES ` + tbl("encrypted_secrets") + `(id) ON DELETE CASCADE,
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
			INDEX idx_rekey (rekey_needed)
		)` + tail)
		exec("INSERT INTO "+tbl("encrypted_secrets")+" (id, secret_type, encrypted_payload, encryption_iv, updated_by, updated_at) VALUES ('s1', 'signal_invite', 'Payload-One', 'AAAAAAAAAAAAAAAAAAAAAAAA', ?, '2024-01-02 03:04:05')", u1)
		exec("INSERT INTO "+tbl("encrypted_secrets")+" (id, secret_type, encrypted_payload, encryption_iv, updated_by, updated_at) VALUES ('s2', 'signal_invite', 'Payload-Two', 'BBBBBBBBBBBBBBBBBBBBBBBB', ?, '2024-02-03 04:05:06')", u2)
		exec("INSERT INTO " + tbl("encrypted_secrets") + " (id, secret_type, encrypted_payload, encryption_iv, updated_by, updated_at) VALUES ('s3', 'signal_invite', 'Payload-Three', 'cccccccccccccccccccccccc', NULL, '2024-03-04 05:06:07')")
		exec("INSERT INTO "+tbl("encrypted_secret_keys")+" (secret_id, user_id, wrapped_dek, group_rotation_pending) VALUES ('s1', ?, 'k1', FALSE), ('s1', ?, 'k2', TRUE), ('s2', ?, 'k3', FALSE)", u1, u2, u1)
		return u1, u2
	}

	statements := func(file string) []string {
		t.Helper()
		raw, err := readMigration(file)
		if err != nil {
			t.Fatal(err)
		}
		return migrationStatementsFromText(renameForScratch(raw, m065Pre, m065Names...))
	}
	run := func(stmts []string) {
		t.Helper()
		for _, s := range stmts {
			exec(s)
		}
	}
	columnExists := func(table, col string) bool {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?", table, col).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	tableExists := func(table string) bool {
		t.Helper()
		var n int
		if err := conn.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}

	type secretRow struct{ payload, iv, createdBy, createdAt string }

	t.Run("up, down, up", func(t *testing.T) {
		u1, u2 := setup()
		run(statements(m065Up))

		rows, err := conn.QueryContext(ctx,
			"SELECT secret_id, version, state, encrypted_payload, encryption_iv, COALESCE(created_by, ''), DATE_FORMAT(created_at, '%Y-%m-%d %H:%i:%s') FROM "+tbl("encrypted_secret_versions")+" ORDER BY secret_id")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]secretRow{
			"s1": {"Payload-One", "AAAAAAAAAAAAAAAAAAAAAAAA", u1, "2024-01-02 03:04:05"},
			"s2": {"Payload-Two", "BBBBBBBBBBBBBBBBBBBBBBBB", u2, "2024-02-03 04:05:06"},
			"s3": {"Payload-Three", "cccccccccccccccccccccccc", "", "2024-03-04 05:06:07"},
		}
		got := 0
		for rows.Next() {
			var id, state string
			var r secretRow
			var version int
			if err := rows.Scan(&id, &version, &state, &r.payload, &r.iv, &r.createdBy, &r.createdAt); err != nil {
				t.Fatal(err)
			}
			if version != 1 || state != "current" || r != want[id] {
				t.Errorf("version row %s: v%d %s %+v; want %+v", id, version, state, r, want[id])
			}
			got++
		}
		_ = rows.Close()
		if got != 3 {
			t.Fatalf("want 3 version rows, got %d", got)
		}
		var pending int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl("encrypted_secret_keys")+" WHERE group_rotation_pending = TRUE AND secret_id = 's1' AND user_id = ?", u2).Scan(&pending); err != nil || pending != 1 {
			t.Errorf("group_rotation_pending not kept by up: %d, %v", pending, err)
		}

		krows, err := conn.QueryContext(ctx, "SELECT version, wrap_revision, recipient_key_version FROM "+tbl("encrypted_secret_keys"))
		if err != nil {
			t.Fatal(err)
		}
		seen := map[uint64]bool{}
		for krows.Next() {
			var version, rkv int
			var rev uint64
			if err := krows.Scan(&version, &rev, &rkv); err != nil {
				t.Fatal(err)
			}
			if version != 1 || rkv != 1 || rev == 0 || seen[rev] {
				t.Errorf("key row: version %d recipient_key_version %d revision %d (seen %v)", version, rkv, rev, seen[rev])
			}
			seen[rev] = true
		}
		_ = krows.Close()
		if len(seen) != 3 {
			t.Errorf("want 3 distinct revisions, got %d", len(seen))
		}
		if columnExists(tbl("encrypted_secrets"), "encrypted_payload") || columnExists(tbl("encrypted_secrets"), "encryption_iv") {
			t.Error("payload columns should be gone from the secrets table")
		}
		if !columnExists(tbl("user_encryption_keys"), "key_version") {
			t.Error("key_version should exist")
		}

		// A key in a candidate version, deleted by the down.
		exec("INSERT INTO " + tbl("encrypted_secret_versions") + " (secret_id, version, state, encrypted_payload, encryption_iv) VALUES ('s1', 2, 'candidate', 'cand', 'CCCCCCCCCCCCCCCCCCCCCCCC')")
		exec("INSERT INTO " + tbl("encrypted_secret_keys") + " (secret_id, version, user_id, wrapped_dek, wrap_revision) SELECT 's1', 2, user_id, 'ck', 99 FROM " + tbl("encrypted_secret_keys") + " WHERE secret_id = 's1' AND version = 1 LIMIT 1")

		run(statements(m065Down))

		for id, w := range want {
			var r secretRow
			if err := conn.QueryRowContext(ctx,
				"SELECT encrypted_payload, encryption_iv, COALESCE(updated_by, ''), DATE_FORMAT(updated_at, '%Y-%m-%d %H:%i:%s') FROM "+tbl("encrypted_secrets")+" WHERE id = ?", id).
				Scan(&r.payload, &r.iv, &r.createdBy, &r.createdAt); err != nil || r != w {
				t.Errorf("secret %s after down = %+v (%v); want %+v", id, r, err, w)
			}
		}
		var keys int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tbl("encrypted_secret_keys")).Scan(&keys); err != nil || keys != 3 {
			t.Errorf("want the 3 current keys to survive, got %d (%v)", keys, err)
		}
		var pk string
		if err := conn.QueryRowContext(ctx,
			"SELECT GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND INDEX_NAME = 'PRIMARY'",
			tbl("encrypted_secret_keys")).Scan(&pk); err != nil || pk != "secret_id,user_id" {
			t.Errorf("primary key after down = %q (%v)", pk, err)
		}
		for _, c := range []string{"version", "wrap_revision", "recipient_key_version"} {
			if columnExists(tbl("encrypted_secret_keys"), c) {
				t.Errorf("column %s should be gone after down", c)
			}
		}
		if columnExists(tbl("user_encryption_keys"), "key_version") {
			t.Error("key_version should be gone after down")
		}
		if tableExists(tbl("encrypted_secret_versions")) {
			t.Error("versions table should be gone after down")
		}

		run(statements(m065Up))
		if !tableExists(tbl("encrypted_secret_versions")) {
			t.Error("up again should recreate the versions table")
		}
	})

	t.Run("the pre-drop check aborts", func(t *testing.T) {
		setup()
		stmts := statements(m065Up)
		checkAt := -1
		for i, s := range stmts {
			if strings.HasPrefix(s, "INSERT INTO migration_065_check") {
				checkAt = i
			}
		}
		if checkAt < 0 {
			t.Fatal("check statement not found")
		}
		run(stmts[:checkAt])
		exec("UPDATE " + tbl("encrypted_secret_versions") + " SET encrypted_payload = 'Tampered' WHERE secret_id = 's1'")

		_, err := conn.ExecContext(ctx, stmts[checkAt])
		var myErr *mysql.MySQLError
		if !errors.As(err, &myErr) || myErr.Number != 1048 {
			t.Fatalf("check statement error = %v; want MySQL error 1048", err)
		}
		if !columnExists(tbl("encrypted_secrets"), "encrypted_payload") || !columnExists(tbl("encrypted_secrets"), "encryption_iv") {
			t.Error("payload columns must still be there after a failed check")
		}
	})

	t.Run("the pre-drop check passes when nothing was altered", func(t *testing.T) {
		setup()
		stmts := statements(m065Up)
		run(stmts)
		if columnExists(tbl("encrypted_secrets"), "encrypted_payload") {
			t.Error("payload columns should be gone after a passing check")
		}
	})
}
