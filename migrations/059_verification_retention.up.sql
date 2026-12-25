-- Migration 059: Make postgrid_request_id nullable to support retention cleanup
-- Once a verification code is used, the postgrid_request_id is set to NULL
-- to prevent exposure of the mail provider's postcard ID after verification.
ALTER TABLE verification_requests MODIFY COLUMN postgrid_request_id VARCHAR(255) NULL;
