-- Group history: proposals, votes, outcomes and operator actions, readable by group admins.
-- No foreign keys on purpose: history outlives the group, and writing it must not lock
-- the group's row. Holds no free text.
CREATE TABLE IF NOT EXISTS group_history (
    id CHAR(36) PRIMARY KEY,
    group_id CHAR(36) NOT NULL,
    actor_user_id CHAR(36) NULL,
    actor_kind ENUM('admin', 'operator', 'system') NOT NULL,
    action VARCHAR(64) NOT NULL,
    target_type VARCHAR(32) NULL,
    target_id CHAR(36) NULL,
    proposal_id CHAR(36) NULL,
    hidden_from_user_id CHAR(36) NULL,
    hidden_from_fingerprint VARCHAR(128) NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    group_deleted_at TIMESTAMP NULL,

    INDEX idx_group_history_group_created (group_id, created_at, id),
    INDEX idx_group_history_actor (actor_user_id),
    INDEX idx_group_history_target (target_id),
    INDEX idx_group_history_hidden_user (hidden_from_user_id),
    INDEX idx_group_history_proposal (proposal_id),
    INDEX idx_group_history_group_deleted (group_deleted_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
