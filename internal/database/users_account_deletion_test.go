package database

import (
	"context"
	"database/sql"
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

func TestUserRepository_Delete_OrphansReferencedRows(t *testing.T) {
	db := testDB(t)
	repo := NewUserRepository(db)
	ctx := context.Background()

	// Create a user
	user := &models.User{
		Username:     "deletion_test_user",
		Email:        "deletion@test.example.com",
		PasswordHash: "hash",
		EmailNormalized: func(s string) *string { return &s }("deletion@test.example.com"),
	}
	if err := repo.Create(ctx, user); err != nil {
		t.Fatalf("Create user: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM users WHERE id = ?", user.ID) })

	// Create a region with the user as creator
	regionID := "del-test-region-" + user.ID[:8]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO geographic_regions (id, name, region_type, created_by) VALUES (?, 'Test Region', 'city', ?)",
		regionID, user.ID); err != nil {
		t.Fatalf("Insert region: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM geographic_regions WHERE id = ?", regionID) })

	// Create a signal group
	groupID := "del-test-group-" + user.ID[:8]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO `groups` (id, name, created_by) VALUES (?, 'Test Group', ?)",
		groupID, user.ID); err != nil {
		t.Fatalf("Insert group: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM `groups` WHERE id = ?", groupID) })

	// Create an encrypted secret with the user as updater
	secretID := "del-test-secret-" + user.ID[:8]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO encrypted_secrets (id, secret_type, signal_group_id, encrypted_payload, encryption_iv, updated_by) VALUES (?, 'signal_invite', ?, 'payload', 'iv', ?)",
		secretID, groupID, user.ID); err != nil {
		t.Fatalf("Insert encrypted_secret: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM encrypted_secrets WHERE id = ?", secretID) })

	// Create a meshtastic channel with the user as creator
	channelID := "del-test-channel-" + user.ID[:8]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO meshtastic_channels (id, region_id, channel_name, created_by) VALUES (?, ?, 'Test Channel', ?)",
		channelID, regionID, user.ID); err != nil {
		t.Fatalf("Insert meshtastic_channel: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM meshtastic_channels WHERE id = ?", channelID) })

	// Create a secret update proposal with the user as proposer
	proposalID := "del-test-proposal-" + user.ID[:8]
	if _, err := db.ExecContext(ctx,
		"INSERT INTO secret_update_proposals (id, encrypted_secret_id, proposed_by, encrypted_payload, encryption_iv, status, created_at, expires_at) VALUES (?, ?, ?, 'payload', 'iv', 'pending', NOW(), DATE_ADD(NOW(), INTERVAL 7 DAY))",
		proposalID, secretID, user.ID); err != nil {
		t.Fatalf("Insert secret_update_proposal: %v", err)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(ctx, "DELETE FROM secret_update_proposals WHERE id = ?", proposalID) })

	// Delete the user
	emailFingerprint := "hmac:test123"
	if err := repo.Delete(ctx, user.ID, emailFingerprint); err != nil {
		t.Fatalf("Delete user: %v", err)
	}

	// Verify user is deleted
	var userCount int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE id = ?", user.ID).Scan(&userCount); err != nil {
		t.Fatalf("Query user count: %v", err)
	}
	if userCount != 0 {
		t.Errorf("User not deleted: found %d rows", userCount)
	}

	// Verify region survives with NULL created_by
	var regionCreatedBy sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT created_by FROM geographic_regions WHERE id = ?", regionID).Scan(&regionCreatedBy); err != nil {
		t.Fatalf("Query region: %v", err)
	}
	if regionCreatedBy.Valid {
		t.Errorf("Region.created_by should be NULL, got %q", regionCreatedBy.String)
	}

	// Verify encrypted secret survives with NULL updated_by
	var secretUpdatedBy sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT updated_by FROM encrypted_secrets WHERE id = ?", secretID).Scan(&secretUpdatedBy); err != nil {
		t.Fatalf("Query encrypted_secret: %v", err)
	}
	if secretUpdatedBy.Valid {
		t.Errorf("EncryptedSecret.updated_by should be NULL, got %q", secretUpdatedBy.String)
	}

	// Verify meshtastic channel survives with NULL created_by
	var channelCreatedBy sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT created_by FROM meshtastic_channels WHERE id = ?", channelID).Scan(&channelCreatedBy); err != nil {
		t.Fatalf("Query meshtastic_channel: %v", err)
	}
	if channelCreatedBy.Valid {
		t.Errorf("MeshtasticChannel.created_by should be NULL, got %q", channelCreatedBy.String)
	}

	// Verify secret update proposal survives with NULL proposed_by
	var proposalProposedBy sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT proposed_by FROM secret_update_proposals WHERE id = ?", proposalID).Scan(&proposalProposedBy); err != nil {
		t.Fatalf("Query secret_update_proposal: %v", err)
	}
	if proposalProposedBy.Valid {
		t.Errorf("SecretUpdateProposal.proposed_by should be NULL, got %q", proposalProposedBy.String)
	}
}

// TestForeignKeyDeleteRules checks that all foreign keys to users(id) have CASCADE or SET NULL
func TestForeignKeyDeleteRules(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	// Query REFERENTIAL_CONSTRAINTS to find any foreign keys to users(id) with DELETE_RULE not CASCADE or SET NULL
	query := `
		SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, REFERENCED_TABLE_NAME, DELETE_RULE
		FROM information_schema.REFERENTIAL_CONSTRAINTS
		WHERE TABLE_SCHEMA = DATABASE()
			AND REFERENCED_TABLE_NAME = 'users'
			AND DELETE_RULE NOT IN ('CASCADE', 'SET NULL')
		ORDER BY TABLE_NAME, COLUMN_NAME
	`

	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		t.Fatalf("Query REFERENTIAL_CONSTRAINTS: %v", err)
	}
	defer rows.Close()

	var violations []string
	for rows.Next() {
		var schema, table, column, refTable, deleteRule string
		if err := rows.Scan(&schema, &table, &column, &refTable, &deleteRule); err != nil {
			t.Fatalf("Scan row: %v", err)
		}
		violations = append(violations, table+"."+column+" (DELETE_RULE="+deleteRule+")")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("Rows error: %v", err)
	}

	if len(violations) > 0 {
		t.Errorf("Found foreign keys to users(id) without CASCADE or SET NULL:\n%v", violations)
	}
}
