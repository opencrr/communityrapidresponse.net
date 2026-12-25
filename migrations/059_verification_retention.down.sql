-- Migration 059 down: restore postgrid_request_id to NOT NULL
-- Set any NULL values to empty string to satisfy the NOT NULL constraint
UPDATE verification_requests SET postgrid_request_id = '' WHERE postgrid_request_id IS NULL;
ALTER TABLE verification_requests MODIFY COLUMN postgrid_request_id VARCHAR(255) NOT NULL;
