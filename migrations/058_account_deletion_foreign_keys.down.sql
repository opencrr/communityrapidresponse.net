-- Migration 058 rollback: Restore foreign keys without ON DELETE SET NULL
-- Columns are left nullable because rows may have been set to NULL during the migration.
-- If this down migration runs, the application code must still handle NULL values in these columns.

-- geographic_regions.created_by: restore to no ON DELETE action (RESTRICT)
ALTER TABLE geographic_regions
    DROP FOREIGN KEY fk_geographic_regions_created_by_user,
    ADD CONSTRAINT geographic_regions_ibfk_1 FOREIGN KEY (created_by) REFERENCES users(id);

-- encrypted_secrets.updated_by: restore to no ON DELETE action (RESTRICT)
-- Note: column remains nullable, but was originally NOT NULL
ALTER TABLE encrypted_secrets
    DROP FOREIGN KEY fk_encrypted_secrets_updated_by_user,
    ADD CONSTRAINT fk_encrypted_secrets_updated_by FOREIGN KEY (updated_by) REFERENCES users(id);

-- secret_update_proposals.proposed_by: restore to no ON DELETE action (RESTRICT)
-- Note: column remains nullable, but was originally NOT NULL
ALTER TABLE secret_update_proposals
    DROP FOREIGN KEY fk_secret_update_proposals_proposed_by_user,
    ADD CONSTRAINT fk_secret_update_proposals_proposed_by FOREIGN KEY (proposed_by) REFERENCES users(id);

-- meshtastic_channels.created_by: restore to no ON DELETE action (RESTRICT)
-- Note: column remains nullable, but was originally NOT NULL
ALTER TABLE meshtastic_channels
    DROP FOREIGN KEY fk_meshtastic_channels_created_by_user,
    ADD CONSTRAINT fk_meshtastic_channels_created_by FOREIGN KEY (created_by) REFERENCES users(id);

-- deletion_proposals.proposed_by: restore to no ON DELETE action (RESTRICT)
ALTER TABLE deletion_proposals
    DROP FOREIGN KEY fk_deletion_proposals_proposed_by_user,
    ADD CONSTRAINT deletion_proposals_ibfk_1 FOREIGN KEY (proposed_by) REFERENCES users(id);
