-- Rollback migration 053: remove UNIQUE constraint and restore non-unique index

-- Restore the non-unique index FIRST
-- The FK needs an index to support the constraint
ALTER TABLE `groups`
    ADD INDEX idx_groups_school (school_id);

-- Now drop the UNIQUE constraint
ALTER TABLE `groups`
    DROP KEY uk_groups_school;
