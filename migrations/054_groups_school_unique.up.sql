-- Deduplicate groups by school_id and add UNIQUE constraint
-- Keep the earliest group (by created_at, then by id) for each school_id
-- Set school_id = NULL on duplicate groups to preserve them

-- For each school_id that has duplicates, find all group IDs except the earliest
-- and set their school_id to NULL
UPDATE `groups` g1
SET g1.school_id = NULL
WHERE g1.school_id IS NOT NULL
  AND EXISTS (
    -- Check if there are other groups with same school_id that are older or have earlier id
    SELECT 1 FROM `groups` g2
    WHERE g2.school_id = g1.school_id
      AND (g2.created_at < g1.created_at OR (g2.created_at = g1.created_at AND g2.id < g1.id))
  );

-- Add the UNIQUE constraint on school_id FIRST
-- MariaDB allows multiple NULLs in UNIQUE constraints
-- This must be done before dropping idx_groups_school since the FK depends on the index
ALTER TABLE `groups`
    ADD UNIQUE KEY uk_groups_school (school_id);

-- Now drop the non-unique index
DROP INDEX idx_groups_school ON `groups`;
