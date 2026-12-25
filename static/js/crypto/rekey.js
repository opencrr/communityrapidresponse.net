/**
 * Re-keying module
 * Handles automatic re-keying when other users rotate their encryption keys.
 * After a user rotates their keys (e.g. password reset), their wrapped DEKs
 * are flagged for re-keying. Other members who share secrets with that user
 * unwrap their own copy of the DEK and re-wrap it for the user's new public key.
 */

import { getPrivateKey, unwrapDEK, wrapDEK, importPublicKey, decryptSecret, encryptForMembers } from './index.js';
import { getPendingRekeys, submitRekeys, submitGroupRotation } from '../api/encryption.js';

export const KEYS_CHANGED_MESSAGE = "This member's keys changed. Reload the page and try again.";

/**
 * Map each recipient's user id to the public key a wrap is made for. Sent with a group rotation so
 * the server can refuse wraps for a key that has since been replaced.
 * @param {Array<{user_id: string, public_key: string}>} recipients
 * @returns {Object<string, string>}
 */
export function recipientPublicKeyMap(recipients) {
    const keys = {};
    for (const recipient of recipients || []) {
        keys[recipient.user_id] = recipient.public_key;
    }
    return keys;
}

/**
 * Re-key one secret for one target. The entry names the public key it was wrapped for; the server
 * skips it (rekeyed: 0) if the target's key has changed.
 * @param {{secretId: string, targetUserId: string, targetPublicKey: string, callerWrappedDEK: string}} pending
 * @param {object} [deps] - injectable dependencies (for tests)
 * @returns {Promise<{status: 'rekeyed'|'keys-changed'|'no-key'}>}
 */
export async function rekeySingle(pending, deps = {}) {
    const privateKey = await (deps.getPrivateKey || getPrivateKey)();
    if (!privateKey) {
        return { status: 'no-key' };
    }

    const dek = await (deps.unwrapDEK || unwrapDEK)(pending.callerWrappedDEK, privateKey);
    const pubKey = await (deps.importPublicKey || importPublicKey)(pending.targetPublicKey);
    const wrappedDEK = await (deps.wrapDEK || wrapDEK)(dek, pubKey);

    const result = await (deps.submitRekeys || submitRekeys)({
        rekeys: [{
            secret_id: pending.secretId,
            target_user_id: pending.targetUserId,
            wrapped_dek: wrappedDEK,
            target_public_key: pending.targetPublicKey,
        }],
    });

    return { status: result && result.rekeyed > 0 ? 'rekeyed' : 'keys-changed' };
}

/**
 * Rotate a group/connection secret: decrypt with the caller's DEK, encrypt with a fresh one and wrap
 * it for every surviving recipient. The submission names the public key used for each recipient; the
 * server answers 409 if any has changed.
 * @param {object} rotation - PendingGroupRotation from GET /encryption/pending-group-rotations
 * @param {object} [deps] - injectable dependencies (for tests)
 * @returns {Promise<{status: 'rotated'|'keys-changed'|'no-key'}>}
 */
export async function rotateGroupSecret(rotation, deps = {}) {
    const privateKey = await (deps.getPrivateKey || getPrivateKey)();
    if (!privateKey) {
        return { status: 'no-key' };
    }

    const plaintext = await (deps.decryptSecret || decryptSecret)(
        rotation.encrypted_payload,
        rotation.encryption_iv,
        rotation.caller_wrapped_dek,
        privateKey,
    );

    const { ciphertext, iv, wrappedKeys } = await (deps.encryptForMembers || encryptForMembers)(plaintext, rotation.recipients);

    try {
        await (deps.submitGroupRotation || submitGroupRotation)({
            secret_id: rotation.secret_id,
            encrypted_payload: ciphertext,
            encryption_iv: iv,
            wrapped_keys: wrappedKeys,
            recipient_public_keys: recipientPublicKeyMap(rotation.recipients),
        });
    } catch (err) {
        if (err && err.status === 409) {
            return { status: 'keys-changed' };
        }
        throw err;
    }
    return { status: 'rotated' };
}

/**
 * Check for and perform any pending re-keys.
 * Called automatically after login when encryption keys are loaded.
 * @returns {Promise<{performed: number, failed: number}>}
 */
export async function checkAndPerformRekeys() {
    try {
        const response = await getPendingRekeys();
        const pendingList = response.pending_rekeys;

        if (!pendingList || pendingList.length === 0) {
            return { performed: 0, failed: 0 };
        }

        return await performRekeys(pendingList);
    } catch (err) {
        console.error('Failed to check pending re-keys:', err);
        return { performed: 0, failed: 0 };
    }
}

/**
 * Perform re-keying for a list of pending re-key entries.
 * For each entry: unwrap own DEK → wrap for target user's new public key → submit.
 * @param {Array<{secret_id: string, target_user_id: string, target_public_key: string, caller_wrapped_dek: string}>} pendingList
 * @returns {Promise<{performed: number, failed: number}>}
 */
async function performRekeys(pendingList) {
    const privateKey = await getPrivateKey();
    if (!privateKey) {
        console.warn('No private key available for re-keying');
        return { performed: 0, failed: pendingList.length };
    }

    const rekeyEntries = [];
    let failedCount = 0;

    for (const entry of pendingList) {
        try {
            // Unwrap our copy of the DEK
            const dek = await unwrapDEK(entry.caller_wrapped_dek, privateKey);

            // Import the target user's new public key
            const targetPublicKey = await importPublicKey(entry.target_public_key);

            // Wrap the DEK for the target user's new public key
            const wrappedDEK = await wrapDEK(dek, targetPublicKey);

            rekeyEntries.push({
                secret_id: entry.secret_id,
                target_user_id: entry.target_user_id,
                wrapped_dek: wrappedDEK,
                target_public_key: entry.target_public_key,
            });
        } catch (err) {
            console.error(`Failed to re-key secret ${entry.secret_id} for user ${entry.target_user_id}:`, err);
            failedCount++;
        }
    }

    if (rekeyEntries.length === 0) {
        return { performed: 0, failed: failedCount };
    }

    try {
        const result = await submitRekeys({ rekeys: rekeyEntries });
        const performed = result.rekeyed || 0;
        return { performed, failed: failedCount + (rekeyEntries.length - performed) };
    } catch (err) {
        console.error('Failed to submit re-keys:', err);
        return { performed: 0, failed: failedCount + rekeyEntries.length };
    }
}
