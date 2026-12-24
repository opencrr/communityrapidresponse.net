-- Migration 058: Account deletion works for users who created regions, chats or channels.
-- Five foreign keys to users(id) had no ON DELETE action (RESTRICT), so deleting such a
-- user failed. Each column becomes nullable and its FK becomes ON DELETE SET NULL.
-- The old constraint name is looked up in information_schema (it is unnamed in some
-- migrations). It is selected by DELETE_RULE <> 'SET NULL', so a rerun finds nothing and
-- does nothing. Drop, MODIFY and the new constraint are one ALTER per table so the column
-- is never without a foreign key.

-- geographic_regions.created_by
SET @fk := (
    SELECT rc.CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS rc
    JOIN information_schema.KEY_COLUMN_USAGE k
      ON k.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
     AND k.TABLE_NAME = rc.TABLE_NAME
    WHERE rc.CONSTRAINT_SCHEMA = DATABASE() AND rc.TABLE_NAME = 'geographic_regions'
      AND rc.REFERENCED_TABLE_NAME = 'users' AND k.COLUMN_NAME = 'created_by'
      AND rc.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE geographic_regions DROP FOREIGN KEY `', @fk, '`, ',
           'MODIFY COLUMN created_by CHAR(36) NULL, ',
           'ADD CONSTRAINT fk_geographic_regions_created_by_user FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

-- encrypted_secrets.updated_by (was NOT NULL)
SET @fk := (
    SELECT rc.CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS rc
    JOIN information_schema.KEY_COLUMN_USAGE k
      ON k.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
     AND k.TABLE_NAME = rc.TABLE_NAME
    WHERE rc.CONSTRAINT_SCHEMA = DATABASE() AND rc.TABLE_NAME = 'encrypted_secrets'
      AND rc.REFERENCED_TABLE_NAME = 'users' AND k.COLUMN_NAME = 'updated_by'
      AND rc.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE encrypted_secrets DROP FOREIGN KEY `', @fk, '`, ',
           'MODIFY COLUMN updated_by CHAR(36) NULL, ',
           'ADD CONSTRAINT fk_encrypted_secrets_updated_by_user FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

-- secret_update_proposals.proposed_by (was NOT NULL)
SET @fk := (
    SELECT rc.CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS rc
    JOIN information_schema.KEY_COLUMN_USAGE k
      ON k.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
     AND k.TABLE_NAME = rc.TABLE_NAME
    WHERE rc.CONSTRAINT_SCHEMA = DATABASE() AND rc.TABLE_NAME = 'secret_update_proposals'
      AND rc.REFERENCED_TABLE_NAME = 'users' AND k.COLUMN_NAME = 'proposed_by'
      AND rc.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE secret_update_proposals DROP FOREIGN KEY `', @fk, '`, ',
           'MODIFY COLUMN proposed_by CHAR(36) NULL, ',
           'ADD CONSTRAINT fk_secret_update_proposals_proposed_by_user FOREIGN KEY (proposed_by) REFERENCES users(id) ON DELETE SET NULL'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

-- meshtastic_channels.created_by (was NOT NULL)
SET @fk := (
    SELECT rc.CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS rc
    JOIN information_schema.KEY_COLUMN_USAGE k
      ON k.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
     AND k.TABLE_NAME = rc.TABLE_NAME
    WHERE rc.CONSTRAINT_SCHEMA = DATABASE() AND rc.TABLE_NAME = 'meshtastic_channels'
      AND rc.REFERENCED_TABLE_NAME = 'users' AND k.COLUMN_NAME = 'created_by'
      AND rc.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE meshtastic_channels DROP FOREIGN KEY `', @fk, '`, ',
           'MODIFY COLUMN created_by CHAR(36) NULL, ',
           'ADD CONSTRAINT fk_meshtastic_channels_created_by_user FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

-- deletion_proposals.proposed_by
SET @fk := (
    SELECT rc.CONSTRAINT_NAME FROM information_schema.REFERENTIAL_CONSTRAINTS rc
    JOIN information_schema.KEY_COLUMN_USAGE k
      ON k.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
     AND k.TABLE_NAME = rc.TABLE_NAME
    WHERE rc.CONSTRAINT_SCHEMA = DATABASE() AND rc.TABLE_NAME = 'deletion_proposals'
      AND rc.REFERENCED_TABLE_NAME = 'users' AND k.COLUMN_NAME = 'proposed_by'
      AND rc.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
SET @sql := IF(@fk IS NOT NULL,
    CONCAT('ALTER TABLE deletion_proposals DROP FOREIGN KEY `', @fk, '`, ',
           'MODIFY COLUMN proposed_by CHAR(36) NULL, ',
           'ADD CONSTRAINT fk_deletion_proposals_proposed_by_user FOREIGN KEY (proposed_by) REFERENCES users(id) ON DELETE SET NULL'),
    'DO 0');
PREPARE stmt FROM @sql;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
