-- Migration 055 Down: Recreate address_hash column and blocked_addresses table
-- This restores the address blacklisting infrastructure to its state before migration 055

-- Recreate address_hash column in users table
ALTER TABLE users ADD COLUMN address_hash CHAR(64) NULL AFTER block_reason;

-- Recreate blocked_addresses table with all original constraints and indexes
CREATE TABLE IF NOT EXISTS blocked_addresses (
    id CHAR(36) PRIMARY KEY,
    address_hash CHAR(64) NOT NULL,
    user_id CHAR(36) NOT NULL,
    proposal_id CHAR(36),
    blocked_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMP NOT NULL,
    UNIQUE KEY uk_address_hash (address_hash),
    INDEX idx_expires (expires_at),
    INDEX idx_user_id (user_id),
    FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE,
    FOREIGN KEY (proposal_id) REFERENCES blocklist_proposals(id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
