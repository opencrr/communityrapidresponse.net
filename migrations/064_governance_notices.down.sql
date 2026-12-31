ALTER TABLE email_notifications
    DROP INDEX idx_email_notifications_retry,
    DROP INDEX idx_email_notifications_dedupe,
    DROP COLUMN last_attempt_at,
    DROP COLUMN attempts,
    DROP COLUMN notice_kind,
    DROP COLUMN dedupe_key;
