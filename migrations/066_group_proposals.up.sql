-- Group proposals: consensus actions that a majority of a group's eligible admins
-- approve, and their votes. The engine is internal/database/proposals.go.
-- No ON UPDATE on any timestamp: the code sets every time it changes.
CREATE TABLE IF NOT EXISTS group_proposals (
    id CHAR(36) PRIMARY KEY,
    group_id CHAR(36) NOT NULL,
    action VARCHAR(64) NOT NULL,
    target_type VARCHAR(32) NOT NULL,
    target_id CHAR(36) NULL,
    -- The person the proposal acts against: excluded from voting and from seeing it.
    target_user_id CHAR(36) NULL,
    -- The person shown in the proposal's title; no effect on voting or visibility.
    subject_user_id CHAR(36) NULL,
    target_fingerprint VARCHAR(80) NULL,
    payload LONGTEXT NULL,
    reason TEXT NULL,
    expected_value VARCHAR(255) NULL,
    predicted_loss_chat_ids LONGTEXT NULL,
    proposed_by CHAR(36) NULL,
    counts_toward_limit BOOLEAN NOT NULL DEFAULT TRUE,
    status ENUM('open', 'awaiting_acceptance', 'awaiting_groups', 'scheduled', 'passed', 'failed', 'expired', 'cancelled') NOT NULL DEFAULT 'open',
    status_reason VARCHAR(64) NULL,
    open_key VARCHAR(191) NULL,
    -- No foreign key yet: connection_actions is a later table.
    connection_action_id CHAR(36) NULL,
    round INT UNSIGNED NOT NULL DEFAULT 1,
    notice_round INT UNSIGNED NOT NULL DEFAULT 1,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    expires_at TIMESTAMP(6) NULL,
    execute_after TIMESTAMP(6) NULL,
    resolved_at TIMESTAMP(6) NULL,

    UNIQUE KEY uk_group_proposals_open_key (open_key),
    INDEX idx_group_proposals_group_status (group_id, status),
    INDEX idx_group_proposals_status_expires (status, expires_at),
    INDEX idx_group_proposals_proposer_status (proposed_by, status),
    INDEX idx_group_proposals_target_user (target_user_id),
    INDEX idx_group_proposals_subject_user (subject_user_id),
    INDEX idx_group_proposals_status_resolved (status, resolved_at),
    INDEX idx_group_proposals_repeat (group_id, action, target_type, target_id, resolved_at),
    CONSTRAINT chk_group_proposals_payload_json CHECK (payload IS NULL OR JSON_VALID(payload)),
    CONSTRAINT chk_group_proposals_loss_json CHECK (predicted_loss_chat_ids IS NULL OR JSON_VALID(predicted_loss_chat_ids)),
    CONSTRAINT fk_group_proposals_group FOREIGN KEY (group_id) REFERENCES `groups`(id) ON DELETE CASCADE,
    CONSTRAINT fk_group_proposals_target_user FOREIGN KEY (target_user_id) REFERENCES users(id) ON DELETE SET NULL,
    CONSTRAINT fk_group_proposals_subject_user FOREIGN KEY (subject_user_id) REFERENCES users(id) ON DELETE SET NULL,
    CONSTRAINT fk_group_proposals_proposed_by FOREIGN KEY (proposed_by) REFERENCES users(id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS group_proposal_votes (
    id CHAR(36) PRIMARY KEY,
    proposal_id CHAR(36) NOT NULL,
    admin_user_id CHAR(36) NOT NULL,
    approve BOOLEAN NOT NULL,
    round INT UNSIGNED NOT NULL,
    acknowledged_loss_chat_ids LONGTEXT NULL,
    given_while_frozen BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),

    UNIQUE KEY uk_group_proposal_votes_admin (proposal_id, admin_user_id),
    INDEX idx_group_proposal_votes_admin (admin_user_id),
    CONSTRAINT chk_group_proposal_votes_loss_json CHECK (acknowledged_loss_chat_ids IS NULL OR JSON_VALID(acknowledged_loss_chat_ids)),
    CONSTRAINT fk_group_proposal_votes_proposal FOREIGN KEY (proposal_id) REFERENCES group_proposals(id) ON DELETE CASCADE,
    CONSTRAINT fk_group_proposal_votes_admin FOREIGN KEY (admin_user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
