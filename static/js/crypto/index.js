/**
 * High-level Crypto API
 * Combines key management and envelope encryption into a simple interface
 */

import {
    generateBackupableKeypair,
    storeInIndexedDB,
    loadFromIndexedDB,
    hasLocalKey,
    clearLocalKeys,
    exportPublicKey,
    backupPrivateKey,
    restorePrivateKey,
    importPublicKey,
} from './keyManager.js';

import {
    encryptForMembers,
    decryptSecret,
    generateDEK,
    aesGcmEncrypt,
    wrapDEK,
    unwrapDEK,
    wrapDEKForRecipients,
} from './envelope.js';

import * as encryptionAPI from '../api/encryption.js';

/**
 * Initialize encryption for a new user (during registration)
 * Generates keypair, stores locally, backs up to server
 * @param {string} password - user's password for key backup
 * @returns {Promise<boolean>} true if successful
 */
export async function initializeEncryption(password) {
    try {
        const keypair = await generateBackupableKeypair();
        const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
        const backup = await backupPrivateKey(keypair.privateKey, password);

        // Upload to server
        await encryptionAPI.uploadKeys({
            public_key: publicKeyBase64,
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        });

        // Store in IndexedDB
        await storeInIndexedDB(keypair);

        return true;
    } catch (err) {
        console.error('Failed to initialize encryption:', err);
        return false;
    }
}

/**
 * Restore encryption keys on login (when IndexedDB is empty)
 * Fetches wrapped backup from server, unwraps with password
 * @param {string} password - user's password
 * @returns {Promise<boolean>} true if successful
 */
export async function restoreEncryption(password) {
    try {
        const response = await encryptionAPI.getKeys();
        if (!response || !response.wrapped_private_key) {
            return false;
        }

        const privateKey = await restorePrivateKey(
            response.wrapped_private_key,
            response.key_salt,
            response.key_iv,
            password
        );

        const publicKey = await importPublicKey(response.public_key);

        await storeInIndexedDB({ publicKey, privateKey });
        return true;
    } catch (err) {
        console.error('Failed to restore encryption keys:', err);
        return false;
    }
}

/**
 * Re-wrap private key backup with a new password (on password change)
 * @param {string} newPassword
 * @returns {Promise<boolean>}
 */
export async function rewrapBackup(newPassword) {
    try {
        const keypair = await loadFromIndexedDB();
        if (!keypair) {
            return false;
        }

        const backup = await backupPrivateKey(keypair.privateKey, newPassword);
        await encryptionAPI.updateKeys({
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        });

        return true;
    } catch (err) {
        console.error('Failed to re-wrap encryption backup:', err);
        return false;
    }
}

/**
 * Rotate encryption keys (on password reset — generates new keypair)
 * @param {string} newPassword
 * @returns {Promise<boolean>}
 */
export async function rotateKeys(newPassword) {
    try {
        await clearLocalKeys();

        const keypair = await generateBackupableKeypair();
        const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
        const backup = await backupPrivateKey(keypair.privateKey, newPassword);

        await encryptionAPI.rotateKeys({
            public_key: publicKeyBase64,
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        });

        await storeInIndexedDB(keypair);
        return true;
    } catch (err) {
        console.error('Failed to rotate encryption keys:', err);
        return false;
    }
}

/**
 * Check if a CryptoKey is extractable by attempting a harmless operation
 * @param {CryptoKey} key
 * @returns {Promise<boolean>}
 */
async function isKeyExtractable(key) {
    try {
        await crypto.subtle.exportKey('jwk', key);
        return true;
    } catch {
        return false;
    }
}

/**
 * Verify that a local keypair matches the account's server-stored public key
 * by comparing the exported public key bytes
 * @param {CryptoKey} localPublicKey
 * @param {string} serverPublicKeyBase64
 * @returns {Promise<boolean>}
 */
async function verifyAccountKeyIdentity(localPublicKey, serverPublicKeyBase64) {
    try {
        const localPublicKeyBase64 = await exportPublicKey(localPublicKey);
        return localPublicKeyBase64 === serverPublicKeyBase64;
    } catch {
        return false;
    }
}

/**
 * Recover encryption keys after password reset.
 * Attempts to preserve existing local keys if they match the server identity and are extractable.
 * If local keys cannot be preserved, reports regeneration-required status.
 *
 * Outcomes:
 * - restored: server backup restored to local (no prior local key)
 * - preserved: local extractable key matches server identity, rewrapped with new password
 * - regeneration-required: local key non-extractable or account mismatch; user must consent to regen
 * - failure: error during recovery process
 *
 * @param {string} password - current password (after reset)
 * @returns {Promise<{status: string, message: string}>}
 */
export async function recoverEncryptionAfterPasswordReset(password) {
    let localKeypair = null;

    try {
        // Fetch server backup
        const serverBackup = await encryptionAPI.getKeys();
        if (!serverBackup || !serverBackup.wrapped_private_key) {
            return {
                status: 'failure',
                message: 'No server backup available'
            };
        }

        // Check if local key exists
        localKeypair = await loadFromIndexedDB();

        if (!localKeypair) {
            // No local key, restore from server
            try {
                const privateKey = await restorePrivateKey(
                    serverBackup.wrapped_private_key,
                    serverBackup.key_salt,
                    serverBackup.key_iv,
                    password
                );
                const publicKey = await importPublicKey(serverBackup.public_key);

                await storeInIndexedDB({ publicKey, privateKey });
                return {
                    status: 'restored',
                    message: 'Server backup restored to local'
                };
            } catch (err) {
                console.error('Failed to restore from server backup:', err);
                return {
                    status: 'failure',
                    message: 'Failed to restore from server backup'
                };
            }
        }

        // Local key exists, verify it matches the server identity
        const identityMatches = await verifyAccountKeyIdentity(
            localKeypair.publicKey,
            serverBackup.public_key
        );

        if (!identityMatches) {
            // Local key doesn't match server public key
            return {
                status: 'regeneration-required',
                message: 'Local key account identity does not match server. Explicit regeneration required.'
            };
        }

        // Identity matches, check if local private key is extractable
        const localKeyIsExtractable = await isKeyExtractable(localKeypair.privateKey);

        if (!localKeyIsExtractable) {
            // Non-extractable local key cannot be rewrapped
            return {
                status: 'regeneration-required',
                message: 'Local key is non-extractable and cannot be rewrapped. Explicit regeneration required.'
            };
        }

        // Local key is extractable and matches server identity, preserve it
        try {
            const backup = await backupPrivateKey(localKeypair.privateKey, password);

            // Update server backup with locally-stored keypair
            await encryptionAPI.updateKeys({
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            // Try to update local storage (may fail post-server-success)
            try {
                await storeInIndexedDB(localKeypair);
            } catch (storageErr) {
                console.error('Failed to update local storage after successful server backup:', storageErr);
                return {
                    status: 'preserved',
                    message: 'Local key rewrapped on server but local storage update failed. Server backup is available for recovery.'
                };
            }

            return {
                status: 'preserved',
                message: 'Local extractable key preserved and rewrapped with new password'
            };
        } catch (rewrapErr) {
            console.error('Failed to rewrap local key on server:', rewrapErr);
            // Check if error is auth/network related
            if (rewrapErr.status === 401 || rewrapErr.status === 403) {
                return {
                    status: 'failure',
                    message: 'Authentication failed; local keys unchanged'
                };
            }
            return {
                status: 'failure',
                message: 'Failed to rewrap local key'
            };
        }
    } catch (err) {
        console.error('Recovery failed:', err);
        // Ensure local keys are unchanged on unexpected errors
        return {
            status: 'failure',
            message: 'Recovery failed; local keys unchanged'
        };
    }
}

/**
 * Explicitly regenerate encryption keys after password reset (requires user consent).
 * Generates a new keypair, rotates on server, and replaces local keys only after
 * server accepts the rotation.
 *
 * @param {string} newPassword
 * @returns {Promise<{status: string, message: string}>}
 */
export async function regenerateEncryptionKeysAfterReset(newPassword) {
    try {
        const keypair = await generateBackupableKeypair();
        const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
        const backup = await backupPrivateKey(keypair.privateKey, newPassword);

        // Upload new keypair to server first
        try {
            await encryptionAPI.rotateKeys({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });
        } catch (err) {
            console.error('Failed to rotate keys on server:', err);
            return {
                status: 'failure',
                message: 'Failed to rotate keys on server; local keys unchanged'
            };
        }

        // Only clear and replace local keys after server accepts rotation
        try {
            await clearLocalKeys();
            await storeInIndexedDB(keypair);
            return {
                status: 'rekey-pending',
                message: 'New keypair generated and stored. Re-keying of shared secrets pending.'
            };
        } catch (storageErr) {
            console.error('Failed to update local keys after server rotation:', storageErr);
            return {
                status: 'rekey-pending',
                message: 'New keypair uploaded to server but local update failed. Server will be authoritative until local recovery.'
            };
        }
    } catch (err) {
        console.error('Explicit key regeneration failed:', err);
        return {
            status: 'failure',
            message: 'Key regeneration failed'
        };
    }
}

/**
 * Get the user's private key from IndexedDB
 * @returns {Promise<CryptoKey|null>}
 */
export async function getPrivateKey() {
    const keypair = await loadFromIndexedDB();
    return keypair ? keypair.privateKey : null;
}

/**
 * Get the user's public key from IndexedDB
 * @returns {Promise<CryptoKey|null>}
 */
export async function getPublicKey() {
    const keypair = await loadFromIndexedDB();
    return keypair ? keypair.publicKey : null;
}

/**
 * Check if the user has a local encryption key
 * @returns {Promise<boolean>}
 */
export { hasLocalKey, clearLocalKeys };

// Re-export envelope encryption functions for direct use
export { encryptForMembers, decryptSecret, generateDEK, aesGcmEncrypt, wrapDEK, unwrapDEK, wrapDEKForRecipients, importPublicKey, exportPublicKey };
