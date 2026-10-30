-- Migration 057: Group bans survive account deletion.
-- user_id becomes nullable; a deleted user's bans are orphaned (user_id SET NULL) and
-- keyed by a keyed email fingerprint so they re-attach if the same email re-registers.
-- orphaned_at drives retention cleanup of orphaned rows.
ALTER TABLE group_blocked_users DROP FOREIGN KEY fk_group_blocked_users_user;
ALTER TABLE group_blocked_users
    MODIFY user_id CHAR(36) NULL,
    ADD COLUMN email_fingerprint VARCHAR(80) NULL,
    ADD COLUMN orphaned_at TIMESTAMP NULL DEFAULT NULL,
    ADD INDEX idx_group_blocked_users_fingerprint (email_fingerprint);
ALTER TABLE group_blocked_users
    ADD CONSTRAINT fk_group_blocked_users_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE SET NULL;
