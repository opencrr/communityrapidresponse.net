-- Rollback migration 053: remove UNIQUE constraint and restore non-unique index

-- Drop the UNIQUE constraint
ALTER TABLE `groups`
    DROP KEY uk_groups_school;

-- Restore the non-unique index
ALTER TABLE `groups`
    ADD INDEX idx_groups_school (school_id);
