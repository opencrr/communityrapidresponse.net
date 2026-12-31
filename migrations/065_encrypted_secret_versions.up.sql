-- 065: Versions for encrypted chat secrets, and a wrap revision on every wrapped key.
--
-- Stop the application and take a database backup before running this migration or its down. If it fails partway, restore the backup; do not rerun it.
--
-- Every secret gets one 'current' version 1 holding the payload and IV that used to live on encrypted_secrets.
-- Every wrapped key gets version 1, a recipient key version of 1 and its own wrap revision from wrap_revision_seq.

-- 1. Wrap revisions come from a sequence and are never reused.
CREATE SEQUENCE wrap_revision_seq START WITH 1 INCREMENT BY 1 NOCACHE;

-- 2. Versions of a secret.
CREATE TABLE encrypted_secret_versions (
    secret_id CHAR(36) NOT NULL,
    version INT UNSIGNED NOT NULL,
    state ENUM('current', 'candidate', 'preview', 'retained') NOT NULL,
    encrypted_payload TEXT NOT NULL,
    encryption_iv CHAR(24) NOT NULL,
    created_by CHAR(36) NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    state_changed_at TIMESTAMP(6) NULL,
    current_marker TINYINT AS (IF(state = 'current', 1, NULL)) PERSISTENT,
    PRIMARY KEY (secret_id, version),
    UNIQUE KEY uq_encrypted_secret_versions_current (secret_id, current_marker),
    INDEX idx_encrypted_secret_versions_state (state),
    CONSTRAINT fk_encrypted_secret_versions_secret FOREIGN KEY (secret_id) REFERENCES encrypted_secrets(id) ON DELETE CASCADE,
    CONSTRAINT fk_encrypted_secret_versions_created_by FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- 3. Backfill: one current version 1 per secret.
INSERT INTO encrypted_secret_versions (secret_id, version, state, encrypted_payload, encryption_iv, created_by, created_at)
SELECT id, 1, 'current', encrypted_payload, encryption_iv, updated_by, updated_at
FROM encrypted_secrets;

-- 4. Version of each user's keypair.
ALTER TABLE user_encryption_keys ADD COLUMN key_version INT UNSIGNED NOT NULL DEFAULT 1;

-- 5. Wrapped keys belong to a version and carry a wrap revision.
ALTER TABLE encrypted_secret_keys
    ADD COLUMN version INT UNSIGNED NOT NULL DEFAULT 1,
    ADD COLUMN wrap_revision BIGINT UNSIGNED NOT NULL DEFAULT 0,
    ADD COLUMN recipient_key_version INT UNSIGNED NOT NULL DEFAULT 1;

UPDATE encrypted_secret_keys SET wrap_revision = NEXTVAL(wrap_revision_seq);

ALTER TABLE encrypted_secret_keys
    DROP PRIMARY KEY,
    ADD PRIMARY KEY (secret_id, version, user_id),
    ADD INDEX IF NOT EXISTS idx_encrypted_secret_keys_user_id (user_id),
    ADD CONSTRAINT fk_encrypted_secret_keys_version FOREIGN KEY (secret_id, version)
        REFERENCES encrypted_secret_versions(secret_id, version) ON DELETE CASCADE;

ALTER TABLE encrypted_secret_keys
    ALTER COLUMN version DROP DEFAULT,
    ALTER COLUMN wrap_revision DROP DEFAULT;

-- 6. Check before dropping anything. Strict mode makes the NULL below an error (1048), which stops the migration.
SET SESSION sql_mode = CONCAT(@@SESSION.sql_mode, ',STRICT_ALL_TABLES');

CREATE TEMPORARY TABLE migration_065_check (ok TINYINT NOT NULL);

INSERT INTO migration_065_check
SELECT IF(
    (SELECT COUNT(*) FROM encrypted_secrets es
        LEFT JOIN encrypted_secret_versions v ON v.secret_id = es.id AND v.state = 'current'
            AND BINARY v.encrypted_payload = BINARY es.encrypted_payload
            AND BINARY v.encryption_iv = BINARY es.encryption_iv
        WHERE v.secret_id IS NULL)
    + ABS((SELECT COUNT(*) FROM encrypted_secret_versions WHERE state = 'current') - (SELECT COUNT(*) FROM encrypted_secrets))
    + (SELECT COUNT(*) FROM encrypted_secret_keys WHERE wrap_revision = 0)
    = 0, 1, NULL);

DROP TEMPORARY TABLE migration_065_check;

-- 7. The payload now lives in the versions.
ALTER TABLE encrypted_secrets
    DROP COLUMN encrypted_payload,
    DROP COLUMN encryption_iv;
