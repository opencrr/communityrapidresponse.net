-- Migration 058: Account deletion works for users who created regions, chats or channels
-- Five foreign keys to users(id) had no ON DELETE action, causing RESTRICT and preventing
-- user deletion. This migration makes the referenced columns nullable and sets the foreign
-- keys to ON DELETE SET NULL, allowing orphaned rows to remain for audit/lookup purposes.

-- geographic_regions.created_by
SET @fk_name := (
    SELECT k.CONSTRAINT_NAME FROM information_schema.KEY_COLUMN_USAGE k
    INNER JOIN information_schema.REFERENTIAL_CONSTRAINTS r
        ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA
        AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME
    WHERE k.TABLE_SCHEMA = DATABASE()
      AND k.TABLE_NAME = 'geographic_regions'
      AND k.COLUMN_NAME = 'created_by'
      AND r.REFERENCED_TABLE_NAME = 'users'
      AND r.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
IF @fk_name IS NOT NULL THEN
    SET @drop_sql := CONCAT('ALTER TABLE geographic_regions DROP FOREIGN KEY `', @fk_name, '`, MODIFY COLUMN created_by CHAR(36) NULL, ADD CONSTRAINT fk_geographic_regions_created_by_user FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL');
    PREPARE stmt FROM @drop_sql;
    EXECUTE stmt;
    DEALLOCATE PREPARE stmt;
END IF;

-- encrypted_secrets.updated_by
SET @fk_name := (
    SELECT k.CONSTRAINT_NAME FROM information_schema.KEY_COLUMN_USAGE k
    INNER JOIN information_schema.REFERENTIAL_CONSTRAINTS r
        ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA
        AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME
    WHERE k.TABLE_SCHEMA = DATABASE()
      AND k.TABLE_NAME = 'encrypted_secrets'
      AND k.COLUMN_NAME = 'updated_by'
      AND r.REFERENCED_TABLE_NAME = 'users'
      AND r.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
IF @fk_name IS NOT NULL THEN
    SET @drop_sql := CONCAT('ALTER TABLE encrypted_secrets DROP FOREIGN KEY `', @fk_name, '`, MODIFY COLUMN updated_by CHAR(36) NULL, ADD CONSTRAINT fk_encrypted_secrets_updated_by_user FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL');
    PREPARE stmt FROM @drop_sql;
    EXECUTE stmt;
    DEALLOCATE PREPARE stmt;
END IF;

-- secret_update_proposals.proposed_by
SET @fk_name := (
    SELECT k.CONSTRAINT_NAME FROM information_schema.KEY_COLUMN_USAGE k
    INNER JOIN information_schema.REFERENTIAL_CONSTRAINTS r
        ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA
        AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME
    WHERE k.TABLE_SCHEMA = DATABASE()
      AND k.TABLE_NAME = 'secret_update_proposals'
      AND k.COLUMN_NAME = 'proposed_by'
      AND r.REFERENCED_TABLE_NAME = 'users'
      AND r.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
IF @fk_name IS NOT NULL THEN
    SET @drop_sql := CONCAT('ALTER TABLE secret_update_proposals DROP FOREIGN KEY `', @fk_name, '`, MODIFY COLUMN proposed_by CHAR(36) NULL, ADD CONSTRAINT fk_secret_update_proposals_proposed_by_user FOREIGN KEY (proposed_by) REFERENCES users(id) ON DELETE SET NULL');
    PREPARE stmt FROM @drop_sql;
    EXECUTE stmt;
    DEALLOCATE PREPARE stmt;
END IF;

-- meshtastic_channels.created_by
SET @fk_name := (
    SELECT k.CONSTRAINT_NAME FROM information_schema.KEY_COLUMN_USAGE k
    INNER JOIN information_schema.REFERENTIAL_CONSTRAINTS r
        ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA
        AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME
    WHERE k.TABLE_SCHEMA = DATABASE()
      AND k.TABLE_NAME = 'meshtastic_channels'
      AND k.COLUMN_NAME = 'created_by'
      AND r.REFERENCED_TABLE_NAME = 'users'
      AND r.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
IF @fk_name IS NOT NULL THEN
    SET @drop_sql := CONCAT('ALTER TABLE meshtastic_channels DROP FOREIGN KEY `', @fk_name, '`, MODIFY COLUMN created_by CHAR(36) NULL, ADD CONSTRAINT fk_meshtastic_channels_created_by_user FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL');
    PREPARE stmt FROM @drop_sql;
    EXECUTE stmt;
    DEALLOCATE PREPARE stmt;
END IF;

-- deletion_proposals.proposed_by
SET @fk_name := (
    SELECT k.CONSTRAINT_NAME FROM information_schema.KEY_COLUMN_USAGE k
    INNER JOIN information_schema.REFERENTIAL_CONSTRAINTS r
        ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA
        AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME
    WHERE k.TABLE_SCHEMA = DATABASE()
      AND k.TABLE_NAME = 'deletion_proposals'
      AND k.COLUMN_NAME = 'proposed_by'
      AND r.REFERENCED_TABLE_NAME = 'users'
      AND r.DELETE_RULE <> 'SET NULL'
    LIMIT 1
);
IF @fk_name IS NOT NULL THEN
    SET @drop_sql := CONCAT('ALTER TABLE deletion_proposals DROP FOREIGN KEY `', @fk_name, '`, MODIFY COLUMN proposed_by CHAR(36) NULL, ADD CONSTRAINT fk_deletion_proposals_proposed_by_user FOREIGN KEY (proposed_by) REFERENCES users(id) ON DELETE SET NULL');
    PREPARE stmt FROM @drop_sql;
    EXECUTE stmt;
    DEALLOCATE PREPARE stmt;
END IF;
