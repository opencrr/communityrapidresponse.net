-- Migration 058 down: restore each foreign key to its pre-058 delete rule (no ON DELETE
-- action, i.e. RESTRICT), one ALTER per table. Only constraints named by 058's up migration
-- (fk_<table>_<column>_user) are touched, so tables where up did nothing are left alone.
-- The restored constraint gets a different name (..._user_restrict): MariaDB errors (121) when one
-- ALTER drops and re-adds a foreign key under the same name.
-- NOTE: the columns are deliberately LEFT NULLABLE. Rows may already hold NULL after an
-- account deletion, so restoring NOT NULL could fail or destroy data.

SET @fk := (
    SELECT CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'geographic_regions'
      AND CONSTRAINT_NAME = 'fk_geographic_regions_created_by_user' AND DELETE_RULE = 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE geographic_regions DROP FOREIGN KEY `', @fk, '`, ',
           'ADD CONSTRAINT fk_geographic_regions_created_by_user_restrict FOREIGN KEY (created_by) REFERENCES users(id)'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @fk := (
    SELECT CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'encrypted_secrets'
      AND CONSTRAINT_NAME = 'fk_encrypted_secrets_updated_by_user' AND DELETE_RULE = 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE encrypted_secrets DROP FOREIGN KEY `', @fk, '`, ',
           'ADD CONSTRAINT fk_encrypted_secrets_updated_by_user_restrict FOREIGN KEY (updated_by) REFERENCES users(id)'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @fk := (
    SELECT CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'secret_update_proposals'
      AND CONSTRAINT_NAME = 'fk_secret_update_proposals_proposed_by_user' AND DELETE_RULE = 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE secret_update_proposals DROP FOREIGN KEY `', @fk, '`, ',
           'ADD CONSTRAINT fk_secret_update_proposals_proposed_by_user_restrict FOREIGN KEY (proposed_by) REFERENCES users(id)'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @fk := (
    SELECT CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'meshtastic_channels'
      AND CONSTRAINT_NAME = 'fk_meshtastic_channels_created_by_user' AND DELETE_RULE = 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE meshtastic_channels DROP FOREIGN KEY `', @fk, '`, ',
           'ADD CONSTRAINT fk_meshtastic_channels_created_by_user_restrict FOREIGN KEY (created_by) REFERENCES users(id)'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @fk := (
    SELECT CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS
    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'deletion_proposals'
      AND CONSTRAINT_NAME = 'fk_deletion_proposals_proposed_by_user' AND DELETE_RULE = 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE deletion_proposals DROP FOREIGN KEY `', @fk, '`, ',
           'ADD CONSTRAINT fk_deletion_proposals_proposed_by_user_restrict FOREIGN KEY (proposed_by) REFERENCES users(id)'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
