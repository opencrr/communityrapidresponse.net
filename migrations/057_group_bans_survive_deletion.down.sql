DELETE FROM group_blocked_users WHERE user_id IS NULL;
ALTER TABLE group_blocked_users DROP FOREIGN KEY fk_group_blocked_users_user;
ALTER TABLE group_blocked_users
    DROP INDEX idx_group_blocked_users_fingerprint,
    DROP COLUMN orphaned_at,
    DROP COLUMN email_fingerprint,
    MODIFY user_id CHAR(36) NOT NULL;
ALTER TABLE group_blocked_users
    ADD CONSTRAINT fk_group_blocked_users_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
