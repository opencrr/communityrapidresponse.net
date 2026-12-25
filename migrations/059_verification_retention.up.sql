-- Migration 059: Verification request retention.
-- postgrid_request_id (the mail provider's postcard ID) is cleared once the code is used,
-- so it becomes nullable.
ALTER TABLE verification_requests MODIFY postgrid_request_id VARCHAR(255) NULL;
