-- Governance notices: a dedupe key that names one event, the notice kind, and a bounded retry count.
ALTER TABLE email_notifications
    ADD COLUMN dedupe_key VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_nopad_bin NULL,
    ADD COLUMN notice_kind VARCHAR(64) NULL,
    ADD COLUMN attempts SMALLINT UNSIGNED NOT NULL DEFAULT 0,
    ADD COLUMN last_attempt_at TIMESTAMP NULL DEFAULT NULL,
    ADD INDEX idx_email_notifications_dedupe (user_id, dedupe_key, status, sent_at),
    ADD INDEX idx_email_notifications_retry (status, dedupe_key, last_attempt_at);
