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
			details := map[string]string{"email": target.Email, "username": target.Username, "deletion_type": name}
			for _, u := range []*models.User{target, other} {
				uid := u.ID
				if err := audit.Log(rctx, &uid, models.AuditActionAccountDeleted, nil, nil, details); err != nil {
					t.Fatalf("log: %v", err)
				}
			}

			var err error
			if soft {
				err = users.SoftDelete(ctx, target.ID, "scrub-uuid-"+target.ID[:8], "hmac:"+target.ID)
			} else {
				err = users.Delete(ctx, target.ID)
			}
			if err != nil {
				t.Fatalf("delete: %v", err)
			}

			var ip, ua, d sql.NullString
			if soft {
				if err := db.QueryRowContext(ctx, "SELECT ip_address, user_agent, details FROM audit_log WHERE user_id = ?", target.ID).Scan(&ip, &ua, &d); err != nil {
					t.Fatalf("query target: %v", err)
				}
				if ip.Valid || ua.Valid {
					t.Errorf("target ip/ua not scrubbed: %v %v", ip, ua)
				}
				if d.Valid && (strings.Contains(d.String, target.Email) || strings.Contains(d.String, "email") || strings.Contains(d.String, "username")) {
					t.Errorf("target details not scrubbed: %s", d.String)
				}
			} else {
				// Hard delete detaches rows (user_id SET NULL); find them by absence of other's data.
				var n int
				_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE details LIKE ?", "%"+target.Email+"%").Scan(&n)
				if n != 0 {
					t.Errorf("%d rows still contain target email", n)
				}
				_ = db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE user_id IS NULL AND ip_address = '203.0.113.7' AND user_agent = 'TestAgent/1.0' AND action = ?", models.AuditActionAccountDeleted).Scan(&n)
				if n != 0 {
					t.Errorf("%d detached rows still have ip/user agent", n)
				}
			}

			if err := db.QueryRowContext(ctx, "SELECT ip_address, user_agent, details FROM audit_log WHERE user_id = ?", other.ID).Scan(&ip, &ua, &d); err != nil {
				t.Fatalf("query other: %v", err)
			}
			if ip.String != "203.0.113.7" || ua.String != "TestAgent/1.0" || !strings.Contains(d.String, target.Email) {
				t.Errorf("other user's audit row changed: %v %v %v", ip, ua, d)
			}
		})
	}
}
