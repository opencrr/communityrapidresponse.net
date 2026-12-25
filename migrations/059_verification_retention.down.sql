UPDATE verification_requests SET postgrid_request_id = '' WHERE postgrid_request_id IS NULL;
ALTER TABLE verification_requests MODIFY postgrid_request_id VARCHAR(255) NOT NULL;
