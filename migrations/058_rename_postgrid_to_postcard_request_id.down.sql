-- Rollback: rename postcard_request_id back to postgrid_request_id.
ALTER TABLE verification_requests
    CHANGE COLUMN postcard_request_id postgrid_request_id VARCHAR(255) NOT NULL;
