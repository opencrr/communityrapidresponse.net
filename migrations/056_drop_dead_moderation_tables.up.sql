-- Migration 056: Drop dead moderation tables (user_reports, blocklist_proposals, blocklist_votes)
-- v2 removed user reports and platform blocklist proposals. No code path references these tables.
-- Production has 0 rows in each. Free-text accusation tables with no code path and no retention are a privacy liability.
-- Note: blocked_addresses is dropped in migration 055; this only handles blocked_users FK.

-- Drop user_reports table (has FK to blocklist_proposals)
DROP TABLE IF EXISTS user_reports;

-- Drop blocklist_votes table (has FK to blocklist_proposals)
DROP TABLE IF EXISTS blocklist_votes;

-- Drop FK from blocked_users.proposal_id before dropping blocklist_proposals
-- Use stored procedure to dynamically find the actual constraint name (MariaDB auto-naming varies)
DROP PROCEDURE IF EXISTS drop_blocked_users_fk;
DELIMITER //
CREATE PROCEDURE drop_blocked_users_fk()
BEGIN
    DECLARE fk_name VARCHAR(255);
    SELECT CONSTRAINT_NAME INTO fk_name
    FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE
    WHERE TABLE_NAME = 'blocked_users'
    AND COLUMN_NAME = 'proposal_id'
    AND TABLE_SCHEMA = DATABASE()
    AND REFERENCED_TABLE_NAME = 'blocklist_proposals'
    LIMIT 1;

    IF fk_name IS NOT NULL THEN
        SET @alter_stmt = CONCAT('ALTER TABLE blocked_users DROP FOREIGN KEY ', fk_name);
        PREPARE stmt FROM @alter_stmt;
        EXECUTE stmt;
        DEALLOCATE PREPARE stmt;
    END IF;
END //
DELIMITER ;
CALL drop_blocked_users_fk();
DROP PROCEDURE IF EXISTS drop_blocked_users_fk;

-- Drop the proposal_id column from blocked_users (no longer used)
ALTER TABLE blocked_users DROP COLUMN IF EXISTS proposal_id;

-- Drop blocklist_proposals (base table, no longer has any FKs pointing to it)
DROP TABLE IF EXISTS blocklist_proposals;
