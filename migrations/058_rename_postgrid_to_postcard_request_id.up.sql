-- Migration 058: Rename postgrid_request_id to postcard_request_id.
-- The column stored references for any mail provider; rename for clarity and to remove
-- provider-specific naming from the schema.
ALTER TABLE verification_requests
    CHANGE COLUMN postgrid_request_id postcard_request_id VARCHAR(255) NOT NULL;
