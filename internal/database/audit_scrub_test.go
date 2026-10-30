package database

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func TestAuditScrubOnAccountDeletion(t *testing.T) {
	for _, soft := range []bool{false, true} {
		name := "hard_delete"
		if soft {
			name = "soft_delete"
		}
		t.Run(name, func(t *testing.T) {
			db := testDB(t)
			users := NewUserRepository(db)
			audit := NewAuditRepository(db)
			ctx := context.Background()

			mk := func(n string) *models.User {
				email := n + "@auditscrubtest.example.com"
				_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE email = ?", email)
				u := &models.User{Username: n, Email: email, PasswordHash: "hash", EmailNormalized: &email}
				if err := users.Create(ctx, u); err != nil {
					t.Fatalf("create: %v", err)
				}
				t.Cleanup(func() {
					_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE user_id = ?", u.ID)
					_, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", u.ID)
				})
				return u
			}
			target := mk("scrub_target_" + name)
			other := mk("scrub_other_" + name)

			rctx := ctxWithRequest(t, "203.0.113.7", "TestAgent/1.0")
			legacy := func(u *models.User) map[string]any {
				return map[string]any{
					"email":         u.Email,
					"username":      u.Username,
					"query":         u.Email,
					"updates":       map[string]any{"name": "Secret " + u.Username, "description": "d"},
					"deletion_type": name,
				}
			}
			for _, u := range []*models.User{target, other} {
				uid := u.ID
				for _, action := range []string{models.AuditActionAccountDeleted, models.AuditActionGroupUpdated} {
					if err := audit.Log(rctx, &uid, action, nil, nil, legacy(u)); err != nil {
						t.Fatalf("log: %v", err)
					}
				}
			}

			// Record the target's row ids; hard delete detaches rows (user_id SET NULL).
			var targetIDs []string
			rows, err := db.QueryContext(ctx, "SELECT id FROM audit_log WHERE user_id = ?", target.ID)
			if err != nil {
				t.Fatalf("select ids: %v", err)
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				targetIDs = append(targetIDs, id)
			}
			rows.Close()
			if len(targetIDs) != 2 {
				t.Fatalf("want 2 target rows, got %d", len(targetIDs))
			}
			t.Cleanup(func() {
				for _, id := range targetIDs {
					_, _ = db.ExecContext(ctx, "DELETE FROM audit_log WHERE id = ?", id)
				}
			})

			if soft {
				err = users.SoftDelete(ctx, target.ID, "scrub-uuid-"+target.ID[:8], "hmac:"+target.ID)
			} else {
				err = users.Delete(ctx, target.ID, "")
			}
			if err != nil {
				t.Fatalf("delete: %v", err)
			}

			for _, id := range targetIDs {
				var ip, ua, d sql.NullString
				if err := db.QueryRowContext(ctx, "SELECT ip_address, user_agent, details FROM audit_log WHERE id = ?", id).Scan(&ip, &ua, &d); err != nil {
					t.Fatalf("query target row: %v", err)
				}
				if ip.Valid || ua.Valid {
					t.Errorf("target ip/ua not scrubbed: %v %v", ip, ua)
				}
				for _, bad := range []string{target.Email, target.Username, "email", "username", "query", "updates"} {
					if strings.Contains(d.String, bad) {
						t.Errorf("target details still contain %q: %s", bad, d.String)
					}
				}
			}

			var ip, ua, d sql.NullString
			var n int
			if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE user_id = ?", other.ID).Scan(&n); err != nil || n != 2 {
				t.Fatalf("other rows: %d %v", n, err)
			}
			rows2, err := db.QueryContext(ctx, "SELECT ip_address, user_agent, details FROM audit_log WHERE user_id = ?", other.ID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows2.Close()
			for rows2.Next() {
				if err := rows2.Scan(&ip, &ua, &d); err != nil {
					t.Fatal(err)
				}
				if ip.String != "203.0.113.7" || ua.String != "TestAgent/1.0" || !strings.Contains(d.String, other.Email) || !strings.Contains(d.String, "updates") {
					t.Errorf("other user's audit row changed: %v %v %v", ip, ua, d)
				}
			}
		})
	}
}
