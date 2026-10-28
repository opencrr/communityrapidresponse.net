-- Migration 054: record provenance of user_regions rows
--
-- membership_source distinguishes a direct membership ('direct') from a row
-- generated only as an ancestor of a more specific membership ('ancestor').
-- The region repair tool (cmd/audit-regions --apply) deletes stale rows only
-- when they are provably 'ancestor'.
--
-- Existing rows keep NULL: their origin (migration 031 backfill vs. a direct
-- membership) cannot be determined reliably, so NULL means "unknown" and such
-- rows are never deleted automatically. New rows default to 'direct' so that
-- any insert path that does not state its provenance is never treated as
-- removable.

ALTER TABLE user_regions
    ADD COLUMN IF NOT EXISTS membership_source ENUM('direct', 'ancestor') NULL DEFAULT NULL;

ALTER TABLE user_regions
    ALTER COLUMN membership_source SET DEFAULT 'direct';
