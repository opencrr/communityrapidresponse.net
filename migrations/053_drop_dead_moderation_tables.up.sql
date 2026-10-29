-- Migration 053: Drop dead moderation tables (user_reports, blocklist_proposals, blocklist_votes)
-- v2 removed user reports and platform blocklist proposals. No code path references these tables.
-- Production has 0 rows in each. Free-text accusation tables with no code path and no retention are a privacy liability.

-- Drop in foreign-key-safe order: user_reports first (depends on blocklist_proposals)
DROP TABLE IF EXISTS user_reports;

-- Drop blocklist_votes (depends on blocklist_proposals)
DROP TABLE IF EXISTS blocklist_votes;

-- Drop blocklist_proposals (base table)
DROP TABLE IF EXISTS blocklist_proposals;
