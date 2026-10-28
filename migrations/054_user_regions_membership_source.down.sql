-- Rollback migration 054: drop user_regions provenance column
ALTER TABLE user_regions
    DROP COLUMN IF EXISTS membership_source;
