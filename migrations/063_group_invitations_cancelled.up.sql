-- Invitations can be cancelled, and only one invitation per group and user may be pending.
-- The new key is added before the old one is dropped because fk_group_invitations_group
-- needs an index that starts with group_id. pending_marker is built from status alone:
-- InnoDB refuses a stored generated column whose base columns carry a CASCADE or SET NULL key.
ALTER TABLE group_invitations
    MODIFY COLUMN status ENUM('pending', 'accepted', 'declined', 'expired', 'cancelled') NOT NULL DEFAULT 'pending',
    ADD COLUMN pending_marker TINYINT AS (IF(status = 'pending', 1, NULL)) PERSISTENT,
    ADD UNIQUE KEY uk_group_invitations_one_pending (group_id, user_id, pending_marker),
    DROP KEY uk_group_invitations_pending;
