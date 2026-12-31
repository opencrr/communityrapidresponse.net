DELETE FROM group_invitations WHERE status = 'cancelled';

-- Keep only the newest row (by created_at, then id) for each group, user and status.
DELETE gi FROM group_invitations gi
JOIN group_invitations newer
  ON newer.group_id = gi.group_id AND newer.user_id = gi.user_id AND newer.status = gi.status
 AND (newer.created_at > gi.created_at OR (newer.created_at = gi.created_at AND newer.id > gi.id));

ALTER TABLE group_invitations
    ADD UNIQUE KEY uk_group_invitations_pending (group_id, user_id, status),
    DROP KEY uk_group_invitations_one_pending,
    DROP COLUMN pending_marker;

ALTER TABLE group_invitations
    MODIFY COLUMN status ENUM('pending', 'accepted', 'declined', 'expired') NOT NULL DEFAULT 'pending';
