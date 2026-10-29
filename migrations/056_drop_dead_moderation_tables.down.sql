-- Migration 056 Down: Recreate dead moderation tables
-- Reconstructed from migrations 001, 016, 017, and 023

-- First restore proposal_id column to blocked_users
ALTER TABLE blocked_users ADD COLUMN proposal_id CHAR(36) NULL AFTER region_id;

-- Recreate blocklist_proposals (from 001, modified by 016 to add expires_at, modified by 006 for user delete cascade)
CREATE TABLE blocklist_proposals (
    id CHAR(36) PRIMARY KEY,
    target_user_id CHAR(36) NOT NULL,
    region_id CHAR(36),
    proposed_by CHAR(36) NULL,
    reason TEXT NOT NULL,
    evidence TEXT,
    status VARCHAR(50) NOT NULL DEFAULT 'pending',
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMP NOT NULL,
    resolved_at TIMESTAMP NULL,
    INDEX idx_status (status),
    INDEX idx_target_user (target_user_id),
    INDEX idx_region (region_id),
    INDEX idx_blocklist_proposals_expires (status, expires_at),
    FOREIGN KEY (target_user_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (region_id) REFERENCES geographic_regions(id),
    CONSTRAINT fk_blacklist_proposals_proposed_by FOREIGN KEY (proposed_by) REFERENCES users(id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Recreate blocklist_votes (from 001)
CREATE TABLE blocklist_votes (
    id CHAR(36) PRIMARY KEY,
    proposal_id CHAR(36) NOT NULL,
    voter_id CHAR(36) NOT NULL,
    vote BOOLEAN NOT NULL,
    voted_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE KEY uk_proposal_voter (proposal_id, voter_id),
    INDEX idx_proposal_id (proposal_id),
    FOREIGN KEY (proposal_id) REFERENCES blocklist_proposals(id) ON DELETE CASCADE,
    FOREIGN KEY (voter_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Recreate user_reports (from 023)
CREATE TABLE user_reports (
    id                    CHAR(36)    NOT NULL PRIMARY KEY,
    reporter_id           CHAR(36)    NOT NULL,
    reported_user_id      CHAR(36)    NOT NULL,
    region_id             CHAR(36)    NULL,
    school_id             CHAR(36)    NULL,
    district_id           CHAR(36)    NULL,
    reason                VARCHAR(50) NOT NULL,
    details               TEXT        NULL,
    status                VARCHAR(50) NOT NULL DEFAULT 'pending',
    resolved_by           CHAR(36)    NULL,
    resolution_note       TEXT        NULL,
    blocklist_proposal_id CHAR(36)    NULL,
    created_at            TIMESTAMP   NOT NULL DEFAULT CURRENT_TIMESTAMP,
    resolved_at           TIMESTAMP   NULL,

    FOREIGN KEY (reporter_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (reported_user_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (region_id) REFERENCES geographic_regions(id) ON DELETE CASCADE,
    FOREIGN KEY (school_id) REFERENCES schools(id) ON DELETE CASCADE,
    FOREIGN KEY (district_id) REFERENCES school_districts(id) ON DELETE CASCADE,
    FOREIGN KEY (resolved_by) REFERENCES users(id) ON DELETE SET NULL,
    FOREIGN KEY (blocklist_proposal_id) REFERENCES blocklist_proposals(id) ON DELETE SET NULL,

    CONSTRAINT chk_report_scope CHECK (
        (region_id IS NOT NULL AND school_id IS NULL AND district_id IS NULL) OR
        (region_id IS NULL AND school_id IS NOT NULL AND district_id IS NULL) OR
        (region_id IS NULL AND school_id IS NULL AND district_id IS NOT NULL)
    ),
    CONSTRAINT chk_report_not_self CHECK (reporter_id != reported_user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE INDEX idx_user_reports_region ON user_reports (region_id, status);
CREATE INDEX idx_user_reports_school ON user_reports (school_id, status);
CREATE INDEX idx_user_reports_district ON user_reports (district_id, status);
CREATE INDEX idx_user_reports_reported ON user_reports (reported_user_id);
CREATE INDEX idx_user_reports_reporter_created ON user_reports (reporter_id, created_at);

-- Restore FK for blocked_users.proposal_id
ALTER TABLE blocked_users ADD CONSTRAINT blocked_users_ibfk_3 FOREIGN KEY (proposal_id) REFERENCES blocklist_proposals(id);
