-- Operator requests: admins and members ask the platform operators to review a group,
-- and the system opens some requests automatically.
CREATE TABLE IF NOT EXISTS group_operator_requests (
    id CHAR(36) PRIMARY KEY,
    group_id CHAR(36) NOT NULL,
    requested_by CHAR(36) NULL,
    requester_is_admin BOOLEAN NOT NULL DEFAULT FALSE,
    kind ENUM('review', 'member_review', 'sole_admin_removal', 'inactive_admin', 'relist', 'restore_share', 'solo_addition', 'no_admins', 'blocked_creator') NOT NULL,
    solo_addition_id CHAR(36) NULL,
    target_user_id CHAR(36) NULL,
    reason TEXT NULL,
    status ENUM('open', 'closed') NOT NULL DEFAULT 'open',
    extends_freeze BOOLEAN NOT NULL DEFAULT FALSE,
    notice_sent_at TIMESTAMP NULL DEFAULT NULL,
    operator_note TEXT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    closed_at TIMESTAMP NULL DEFAULT NULL,
    -- Built only from status and kind: InnoDB refuses a stored generated column
    -- whose base columns have CASCADE or SET NULL foreign keys.
    open_auto_kind TINYINT AS (CASE WHEN status = 'open' AND kind = 'no_admins' THEN 1 WHEN status = 'open' AND kind = 'blocked_creator' THEN 2 ELSE NULL END) PERSISTENT,

    INDEX idx_group_operator_requests_status_created (status, created_at),
    INDEX idx_group_operator_requests_group_status (group_id, status),
    INDEX idx_group_operator_requests_requested_by (requested_by),
    INDEX idx_group_operator_requests_target_user (target_user_id),
    INDEX idx_group_operator_requests_solo_addition (solo_addition_id),
    UNIQUE KEY uk_group_operator_requests_open_auto (group_id, open_auto_kind),
    CONSTRAINT fk_group_operator_requests_group FOREIGN KEY (group_id) REFERENCES `groups`(id) ON DELETE CASCADE,
    CONSTRAINT fk_group_operator_requests_requested_by FOREIGN KEY (requested_by) REFERENCES users(id) ON DELETE SET NULL,
    CONSTRAINT fk_group_operator_requests_target_user FOREIGN KEY (target_user_id) REFERENCES users(id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
