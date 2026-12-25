/**
 * API calls for encryption key management
 */

import { get, post, put } from './client.js';

/**
 * Upload encryption keys (public key + wrapped private key backup). Create only: 409 keys_exist
 * if keys already exist. current_password must be the password the backup was wrapped with.
 * POST /api/v1/encryption/keys
 * @param {Object} data - { public_key, wrapped_private_key, key_salt, key_iv, current_password }
 * @param {Object} [headers] - e.g. { 'X-Expected-User-ID': id }
 */
export async function uploadKeys(data, headers) {
    return post('/encryption/keys', data, headers);
}

/**
 * Get own wrapped encryption key backup
 * GET /api/v1/encryption/keys
 */
export async function getKeys(headers) {
    return get('/encryption/keys', {}, headers);
}

/**
 * Update wrapped private key (re-wrap after recovery)
 * PUT /api/v1/encryption/keys
 * @param {Object} data - { wrapped_private_key, key_salt, key_iv, current_password, previous_wrapped_private_key }
 * @param {Object} [headers]
 */
export async function updateKeys(data, headers) {
    return put('/encryption/keys', data, headers);
}

/**
 * Rotate encryption keys (upload new keypair)
 * POST /api/v1/encryption/keys/rotate
 * @param {Object} data - { public_key, wrapped_private_key, key_salt, key_iv, current_password,
 *   previous_public_key, previous_wrapped_private_key }
 * @param {Object} [headers]
 */
export async function rotateKeys(data, headers) {
    return post('/encryption/keys/rotate', data, headers);
}

/**
 * Get public keys for members of a scope
 * GET /api/v1/encryption/public-keys?region_id=X (or school_id, district_id, group_id, connection_id)
 */
export async function getPublicKeys(params) {
    const query = new URLSearchParams(params).toString();
    return get(`/encryption/public-keys?${query}`);
}

/**
 * Get public keys for members of a group (via existing signal group id)
 * GET /api/v1/encryption/public-keys?group_id=X
 */
export async function getGroupPublicKeys(groupId) {
    return getPublicKeys({ group_id: groupId });
}

/**
 * Get public keys for members of an owner group at a given access tier.
 * Use this when creating a new signal group (before a signal group id exists).
 * GET /api/v1/encryption/public-keys?owner_group_id=X&access_tier=Y
 * @param {string} ownerGroupId - the community group id
 * @param {string} accessTier - one of: resident, member, trusted, admin_only
 */
export async function getOwnerGroupPublicKeys(ownerGroupId, accessTier) {
    return getPublicKeys({ owner_group_id: ownerGroupId, access_tier: accessTier });
}

/**
 * Get public keys for members of a connection
 * GET /api/v1/encryption/public-keys?connection_id=X[&access_level=admin_only|all_members]
 * Pass accessLevel='admin_only' to restrict the result to connection admins.
 */
export async function getConnectionPublicKeys(connectionId, accessLevel) {
    const params = { connection_id: connectionId };
    if (accessLevel) {
        params.access_level = accessLevel;
    }
    return getPublicKeys(params);
}

/**
 * Get pending re-key operations for the current user
 * GET /api/v1/encryption/pending-rekeys
 */
export async function getPendingRekeys() {
    return get('/encryption/pending-rekeys');
}

/**
 * Count the current user's encrypted secrets still waiting to be re-shared
 * GET /api/v1/encryption/key-status
 * @returns {Promise<{pending_secrets: number}>}
 */
export async function getKeyStatus() {
    return get('/encryption/key-status');
}

/**
 * Submit re-keyed wrapped DEKs
 * POST /api/v1/encryption/rekey
 * @param {Object} data - { rekeys: [{ secret_id, target_user_id, wrapped_dek, target_public_key }] }
 */
export async function submitRekeys(data) {
    return post('/encryption/rekey', data);
}

/**
 * Get pending group/connection DEK rotations for the current user
 * GET /api/v1/encryption/pending-group-rotations
 */
export async function getPendingGroupRotations() {
    return get('/encryption/pending-group-rotations');
}

/**
 * Submit a group/connection DEK rotation (fresh DEK + re-encrypted payload for all survivors)
 * POST /api/v1/encryption/group-rekey
 * @param {Object} data - { secret_id, encrypted_payload, encryption_iv, wrapped_keys: [{user_id, wrapped_dek}],
 *   recipient_public_keys: { [user_id]: public_key } }
 */
export async function submitGroupRotation(data) {
    return post('/encryption/group-rekey', data);
}

/**
 * Report an undecryptable key to trigger re-wrapping by peers
 * POST /api/v1/encryption/report-undecryptable
 * @param {string} secretId - the secret_id that failed to decrypt
 */
export async function reportUndecryptable(secretId) {
    return post('/encryption/report-undecryptable', { secret_id: secretId });
}
