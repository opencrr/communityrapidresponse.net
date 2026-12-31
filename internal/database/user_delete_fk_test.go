package database

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// TestUserRepository_Delete_UserWhoCreatedAssets covers migration 058: a user who is
// created_by on a region and a Meshtastic channel, and updated_by on an encrypted secret,
// can be deleted, and those rows survive with the column NULL.
func TestUserRepository_Delete_UserWhoCreatedAssets(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	suffix := uuid.New().String()[:8]

	user := encCreateUser(t, db, "fkdel_"+suffix)
	region := encCreateRegion(t, db, user.ID, "FK Delete Region "+suffix)
	group := encCreateSignalGroup(t, db, region.ID, user.ID)
	secret := encCreateSecret(t, db, group.ID, user.ID)

	channel := &models.MeshtasticChannel{
		RegionID:    strPtr(region.ID),
		ChannelName: "fkdel-" + suffix,
		CreatedBy:   strPtr(user.ID),
	}
	if err := NewMeshtasticChannelRepository(db).Create(ctx, channel); err != nil {
		t.Fatalf("create channel: %v", err)
	}

	t.Cleanup(func() {
		_, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE id = ?", channel.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secret.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM signal_groups WHERE id = ?", group.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", region.ID)
		_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID)
	})

	if err := NewUserRepository(db).Delete(ctx, user.ID, "hmac:fkdel"+suffix); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE id = ?", user.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("user row still present")
	}

	for _, c := range []struct{ table, col, id string }{
		{"geographic_regions", "created_by", region.ID},
		{"encrypted_secrets", "updated_by", secret.ID},
		{"meshtastic_channels", "created_by", channel.ID},
	} {
		var v sql.NullString
		err := db.QueryRowContext(ctx, "SELECT "+c.col+" FROM "+c.table+" WHERE id = ?", c.id).Scan(&v)
		if err != nil {
			t.Fatalf("%s row did not survive: %v", c.table, err)
		}
		if v.Valid {
			t.Errorf("%s.%s = %q, want NULL", c.table, c.col, v.String)
		}
	}

	// The secret's version survives with its creator NULL.
	var createdBy sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT created_by FROM encrypted_secret_versions WHERE secret_id = ? AND state = 'current'", secret.ID).Scan(&createdBy); err != nil {
		t.Fatalf("encrypted_secret_versions row did not survive: %v", err)
	}
	if createdBy.Valid {
		t.Errorf("encrypted_secret_versions.created_by = %q, want NULL", createdBy.String)
	}

	// The model must read the NULL without error.
	got, err := NewEncryptedSecretRepository(db).GetByID(ctx, secret.ID)
	if err != nil {
		t.Fatalf("GetByID with NULL updated_by: %v", err)
	}
	if got.UpdatedBy != "" {
		t.Errorf("UpdatedBy = %q, want empty", got.UpdatedBy)
	}
}

// TestSchema_UserForeignKeysNeverRestrict guards against a future migration adding a
// foreign key to users(id) without an ON DELETE action, which blocks account deletion.
func TestSchema_UserForeignKeysNeverRestrict(t *testing.T) {
	db := testDB(t)
	rows, err := db.QueryContext(context.Background(), `
		SELECT TABLE_NAME, CONSTRAINT_NAME, DELETE_RULE
		FROM information_schema.REFERENTIAL_CONSTRAINTS
		WHERE CONSTRAINT_SCHEMA = DATABASE() AND REFERENCED_TABLE_NAME = 'users'
		  AND DELETE_RULE NOT IN ('CASCADE', 'SET NULL')`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table, name, rule string
		if err := rows.Scan(&table, &name, &rule); err != nil {
			t.Fatal(err)
		}
		t.Errorf("%s.%s references users with DELETE_RULE %s; use CASCADE or SET NULL", table, name, rule)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

type fkShape struct{ nullable, rule, name string }

// TestMigration058_UpDown runs 058 against scratch copies of the five tables, in the
// pre-058 shape, and checks nullability and delete rule after up, down, up and up again.
func TestMigration058_UpDown(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	cols := []struct {
		table, col string
		notNull    bool
	}{
		{"geographic_regions", "created_by", false},
		{"encrypted_secrets", "updated_by", true},
		{"secret_update_proposals", "proposed_by", true},
		{"meshtastic_channels", "created_by", true},
		{"deletion_proposals", "proposed_by", false},
	}
	scratch := func(table string) string { return "m058_" + table }

	conn, err := db.Conn(ctx) // PREPARE/@vars are per-session
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	drop := func() {
		for _, c := range cols {
			_, _ = conn.ExecContext(ctx, "DROP TABLE IF EXISTS "+scratch(c.table))
		}
	}
	drop()
	t.Cleanup(drop)

	for _, c := range cols {
		null := "NULL"
		if c.notNull {
			null = "NOT NULL"
		}
		q := "CREATE TABLE " + scratch(c.table) + " (id CHAR(36) PRIMARY KEY, " + c.col + " CHAR(36) " + null +
			", FOREIGN KEY (" + c.col + ") REFERENCES users(id)) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci"
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	snapshot := func() map[string]fkShape {
		t.Helper()
		out := map[string]fkShape{}
		for _, c := range cols {
			s := fkShape{}
			err := conn.QueryRowContext(ctx, `
				SELECT col.IS_NULLABLE, rc.DELETE_RULE, rc.CONSTRAINT_NAME
				FROM information_schema.COLUMNS col
				JOIN information_schema.KEY_COLUMN_USAGE k
				  ON k.TABLE_SCHEMA = col.TABLE_SCHEMA AND k.TABLE_NAME = col.TABLE_NAME AND k.COLUMN_NAME = col.COLUMN_NAME
				JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
				  ON rc.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND rc.CONSTRAINT_NAME = k.CONSTRAINT_NAME AND rc.TABLE_NAME = k.TABLE_NAME
				WHERE col.TABLE_SCHEMA = DATABASE() AND col.TABLE_NAME = ? AND col.COLUMN_NAME = ?
				  AND rc.REFERENCED_TABLE_NAME = 'users'`, scratch(c.table), c.col).Scan(&s.nullable, &s.rule, &s.name)
			if err != nil {
				t.Fatalf("snapshot %s.%s: %v", c.table, c.col, err)
			}
			out[c.table] = s
		}
		return out
	}

	run := func(file string) {
		t.Helper()
		raw, err := readMigration(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cols {
			raw = strings.ReplaceAll(raw, c.table, scratch(c.table))
		}
		for _, s := range migrationStatementsFromText(raw) {
			if _, err := conn.ExecContext(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}

	check := func(step string, got map[string]fkShape, wantNullable, wantRule func(notNull bool) string) {
		t.Helper()
		for _, c := range cols {
			g := got[c.table]
			if g.nullable != wantNullable(c.notNull) {
				t.Errorf("%s: %s.%s IS_NULLABLE = %s, want %s", step, c.table, c.col, g.nullable, wantNullable(c.notNull))
			}
			if g.rule != wantRule(c.notNull) {
				t.Errorf("%s: %s.%s DELETE_RULE = %s, want %s", step, c.table, c.col, g.rule, wantRule(c.notNull))
			}
		}
	}
	const up = "../../migrations/058_user_fks_set_null.up.sql"
	const down = "../../migrations/058_user_fks_set_null.down.sql"

	pre := snapshot()
	preRule := pre["geographic_regions"].rule // RESTRICT or NO ACTION, per server
	check("pre", pre,
		func(nn bool) string {
			if nn {
				return "NO"
			}
			return "YES"
		},
		func(bool) string { return preRule })

	allYes := func(bool) string { return "YES" }
	setNull := func(bool) string { return "SET NULL" }

	run(up)
	afterUp := snapshot()
	check("up", afterUp, allYes, setNull)

	run(down)
	check("down", snapshot(), allYes, func(bool) string { return preRule })

	run(up)
	afterUp2 := snapshot()
	check("up again", afterUp2, allYes, setNull)

	run(up)
	afterUp3 := snapshot()
	for table, s := range afterUp2 {
		if afterUp3[table] != s {
			t.Errorf("second up changed %s: %+v -> %+v", table, s, afterUp3[table])
		}
	}
}
