-- 065 down: move each secret's current payload back onto encrypted_secrets and drop versions.
--
-- Stop the application and take a database backup before running this migration or its down. If it fails partway, restore the backup; do not rerun it.
--
-- WARNING: this PERMANENTLY DELETES every candidate, preview and retained version and every wrapped key in them.
-- Only current versions and their keys survive.

SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',STRICT_ALL_TABLES');

-- A secret without a current version makes the NOT NULL step fail before anything is deleted.
ALTER TABLE encrypted_secrets
    ADD COLUMN encrypted_payload TEXT NULL,
    ADD COLUMN encryption_iv CHAR(24) NULL;

UPDATE encrypted_secrets es
JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current'
SET es.encrypted_payload = v.encrypted_payload, es.encryption_iv = v.encryption_iv;

ALTER TABLE encrypted_secrets
    MODIFY encrypted_payload TEXT NOT NULL,
    MODIFY encryption_iv CHAR(24) NOT NULL;

DELETE esk FROM encrypted_secret_keys esk
LEFT JOIN encrypted_secret_versions v ON v.secret_id = esk.secret_id AND v.version = esk.version AND v.state = 'current'
WHERE v.secret_id IS NULL;

ALTER TABLE encrypted_secret_keys DROP FOREIGN KEY fk_encrypted_secret_keys_version;

-- idx_encrypted_secret_keys_user_id stays: the user_id foreign key needs an index.
ALTER TABLE encrypted_secret_keys
    DROP PRIMARY KEY,
    ADD PRIMARY KEY (secret_id, user_id);

ALTER TABLE encrypted_secret_keys
    DROP COLUMN version,
    DROP COLUMN wrap_revision,
    DROP COLUMN recipient_key_version;

ALTER TABLE user_encryption_keys DROP COLUMN key_version;

DROP TABLE encrypted_secret_versions;

DROP SEQUENCE wrap_revision_seq;
