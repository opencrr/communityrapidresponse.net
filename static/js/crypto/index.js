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
import { ApiError } from '../api/client.js';

/**
 * Messages for refusals the server gives to credential-bound key writes. Returns null for other errors.
 * @param {*} err
 * @returns {string|null}
 */
function keyWriteRefusalMessage(err) {
    if (!(err instanceof ApiError)) {
        return null;
    }
    const code = err.data && err.data.error;
    if (err.status === 403 && code === 'invalid_password') {
        return 'Password not accepted; local keys unchanged';
    }
    if (err.status === 409 && (code === 'key_backup_changed' || code === 'keys_exist')) {
        return 'Key backup changed; local keys unchanged';
    }
    if (err.status === 409 && code === 'account_changed') {
        return 'Signed in as a different account; local keys unchanged';
    }
    return null;
}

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
            current_password: password,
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
 * Verify that a local keypair matches the server public key both by
 * comparing public key bytes and verifying the private key is its cryptographic match.
 * Uses RSA-OAEP encrypt/decrypt round-trip since keys are not signing-capable.
 * @param {CryptoKey} localPublicKey
 * @param {CryptoKey} localPrivateKey
 * @param {string} serverPublicKeyBase64
 * @returns {Promise<boolean>}
 */
async function verifyAccountKeyIdentity(localPublicKey, localPrivateKey, serverPublicKeyBase64) {
    try {
        // First verify the public keys match
        const localPublicKeyBase64 = await exportPublicKey(localPublicKey);
        if (localPublicKeyBase64 !== serverPublicKeyBase64) {
            return false;
        }

        // Cryptographically verify that the private key is the matching half:
        // Encrypt a test message with the public key, decrypt with the private key.
        // If they match, decryption succeeds and returns the original plaintext.
        const testMessage = new TextEncoder().encode('identity-verification-test');
        const encrypted = await crypto.subtle.encrypt('RSA-OAEP', localPublicKey, testMessage);
        const decrypted = await crypto.subtle.decrypt('RSA-OAEP', localPrivateKey, encrypted);

        // Verify the decrypted message matches the original
        const decryptedText = new TextDecoder().decode(decrypted);
        return decryptedText === 'identity-verification-test';
    } catch {
        return false;
    }
}

/**
 * Recover encryption keys after password reset.
 * Attempts to restore the server backup with the supplied password first (non-destructively).
 * Falls back to preserving local keys only if the server backup cannot be restored.
 *
 * Outcomes:
 * - restored: server backup decrypted and stored locally (no prior local key, or local key discarded)
 * - preserved: local extractable key matches server identity, rewrapped with new password
 * - regeneration-required: server backup unrecoverable with supplied password and no matching local key
 * - failure: transient error (auth/network); local keys unchanged
 *
 * @param {string} password - current password (after reset)
 * @returns {Promise<{status: string, message: string, localStored: boolean, partial: boolean}>}
 */
export async function recoverEncryptionAfterPasswordReset(password, deps = {}) {
    const getKeys = deps.getKeys || encryptionAPI.getKeys;
    const updateKeys = deps.updateKeys || encryptionAPI.updateKeys;
    const loadLocal = deps.loadFromIndexedDB || loadFromIndexedDB;
    const storeLocal = deps.storeInIndexedDB || storeInIndexedDB;
    let localKeypair = null;

    try {
        // Fetch server backup
        const serverBackup = await getKeys();
        if (!serverBackup || !serverBackup.wrapped_private_key) {
            return {
                status: 'failure',
                message: 'No server backup available',
                localStored: false,
                partial: false
            };
        }

        // Load any existing local key (non-destructively)
        localKeypair = await loadLocal();

        // Attempt to restore server backup first (primary path)
        try {
            const privateKey = await restorePrivateKey(
                serverBackup.wrapped_private_key,
                serverBackup.key_salt,
                serverBackup.key_iv,
                password
            );
            const publicKey = await importPublicKey(serverBackup.public_key);

            // Verify the restored pair matches before storing
            const pairMatches = await verifyAccountKeyIdentity(publicKey, privateKey, serverBackup.public_key);
            if (!pairMatches) {
                // Decrypts but is inconsistent with the server public key: treat as an
                // unrecoverable server restore and fall through to the local fallback.
                throw new Error('Restored keypair does not match server public key');
            }

            // Store the restored keys (replace any local key)
            try {
                await storeLocal({ publicKey, privateKey });
                return {
                    status: 'restored',
                    message: 'Server backup restored to local',
                    localStored: true,
                    partial: false
                };
            } catch (storageErr) {
                console.error('Failed to store restored keys locally:', storageErr);
                return {
                    status: 'restored',
                    message: 'Server backup decrypted but local storage failed. Server backup is authoritative.',
                    localStored: false,
                    partial: true
                };
            }
        } catch (restoreErr) {
            console.error('Failed to restore server backup:', restoreErr);

            // Check if error is transient (auth/network)
            if (restoreErr instanceof ApiError && (restoreErr.status === 401 || restoreErr.status === 403)) {
                return {
                    status: 'failure',
                    message: 'Authentication failed; local keys unchanged',
                    localStored: false,
                    partial: false
                };
            }
            if (restoreErr instanceof ApiError && restoreErr.status === 0) {
                return {
                    status: 'failure',
                    message: 'Network error; local keys unchanged',
                    localStored: false,
                    partial: false
                };
            }

            // Server backup restoration failed with supplied password.
            // Fall back to local key preservation if one exists and matches.
            if (!localKeypair) {
                // No local key to fall back on; server key is unrecoverable
                return {
                    status: 'regeneration-required',
                    message: 'Server backup cannot be decrypted with supplied password. Explicit regeneration required.',
                    localStored: false,
                    partial: false
                };
            }

            // Verify local key matches server public key (cryptographically)
            const identityMatches = await verifyAccountKeyIdentity(
                localKeypair.publicKey,
                localKeypair.privateKey,
                serverBackup.public_key
            );

            if (!identityMatches) {
                // Local key doesn't match server public key; can't use it
                return {
                    status: 'regeneration-required',
                    message: 'Local key does not match server backup. Explicit regeneration required.',
                    localStored: false,
                    partial: false
                };
            }

            // Identity matches, check if local private key is extractable
            const localKeyIsExtractable = await isKeyExtractable(localKeypair.privateKey);

            if (!localKeyIsExtractable) {
                // Non-extractable local key cannot be rewrapped
                return {
                    status: 'regeneration-required',
                    message: 'Local key is non-extractable and cannot be rewrapped. Explicit regeneration required.',
                    localStored: false,
                    partial: false
                };
            }

            // Local key is extractable and matches server identity, preserve it
            try {
                const backup = await backupPrivateKey(localKeypair.privateKey, password);

                // Update server backup with locally-stored keypair
                await updateKeys({
                    wrapped_private_key: backup.wrappedKey,
                    key_salt: backup.salt,
                    key_iv: backup.iv,
                    current_password: password,
                    previous_wrapped_private_key: serverBackup.wrapped_private_key,
                });

                // Local storage update is not needed; key already exists
                return {
                    status: 'preserved',
                    message: 'Local extractable key matches server identity and has been rewrapped.',
                    localStored: true,
                    partial: false
                };
            } catch (rewrapErr) {
                console.error('Failed to rewrap local key on server:', rewrapErr);

                const refusal = keyWriteRefusalMessage(rewrapErr);
                if (refusal) {
                    return {
                        status: 'failure',
                        message: refusal,
                        localStored: true,
                        partial: false
                    };
                }

                // Check if error is transient (auth/network)
                if (rewrapErr instanceof ApiError && (rewrapErr.status === 401 || rewrapErr.status === 403)) {
                    return {
                        status: 'failure',
                        message: 'Authentication failed; local keys unchanged',
                        localStored: true,
                        partial: false
                    };
                }
                if (rewrapErr instanceof ApiError && rewrapErr.status === 0) {
                    return {
                        status: 'failure',
                        message: 'Network error; local keys unchanged',
                        localStored: true,
                        partial: false
                    };
                }

                return {
                    status: 'failure',
                    message: 'Failed to update server backup; local keys unchanged',
                    localStored: true,
                    partial: false
                };
            }
        }
    } catch (err) {
        console.error('Recovery failed:', err);
        // Ensure local keys are unchanged on unexpected errors
        return {
            status: 'failure',
            message: 'Recovery failed; local keys unchanged',
            localStored: false,
            partial: false
        };
    }
}

/**
 * Explicitly regenerate encryption keys after password reset (requires user consent).
 * Generates a new keypair, rotates on server, and replaces local keys only after
 * server accepts the rotation. Stores new keys first to avoid losing access if storage fails.
 *
 * The server checks the password against the account and the previous values against the stored
 * backup, so a rotation prepared against a backup that has since changed is refused (409).
 *
 * @param {string} newPassword - the account's current password (also wraps the new backup)
 * @param {object} [deps] - optional injected rotateKeys/loadFromIndexedDB/storeInIndexedDB (for tests);
 *   previousBackup is the server backup ({public_key, wrapped_private_key}) the caller fetched
 * @returns {Promise<{status: string, message: string, localStored: boolean, partial: boolean}>}
 */
export async function regenerateEncryptionKeysAfterReset(newPassword, deps = {}) {
    const rotateKeys = deps.rotateKeys || encryptionAPI.rotateKeys;
    const loadLocal = deps.loadFromIndexedDB || loadFromIndexedDB;
    const storeLocal = deps.storeInIndexedDB || storeInIndexedDB;
    const previousBackup = deps.previousBackup;
    let oldKeypair = null;

    if (!previousBackup || !previousBackup.public_key || !previousBackup.wrapped_private_key) {
        return {
            status: 'failure',
            message: 'No server backup to replace; nothing was sent',
            localStored: false,
            partial: false
        };
    }

    try {
        // Save the old keypair in case we need to recover
        oldKeypair = await loadLocal();

        const keypair = await generateBackupableKeypair();
        const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
        const backup = await backupPrivateKey(keypair.privateKey, newPassword);

        // Upload new keypair to server first
        try {
            await rotateKeys({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
                current_password: newPassword,
                previous_public_key: previousBackup.public_key,
                previous_wrapped_private_key: previousBackup.wrapped_private_key,
            });
        } catch (err) {
            console.error('Failed to rotate keys on server:', err);

            const refusal = keyWriteRefusalMessage(err);
            if (refusal) {
                return {
                    status: 'failure',
                    message: refusal,
                    localStored: !!oldKeypair,
                    partial: false
                };
            }

            // Check if error is transient
            if (err instanceof ApiError && (err.status === 401 || err.status === 403)) {
                return {
                    status: 'failure',
                    message: 'Authentication failed; local keys unchanged',
                    localStored: !!oldKeypair,
                    partial: false
                };
            }
            if (err instanceof ApiError && err.status === 0) {
                return {
                    status: 'failure',
                    message: 'Network error; local keys unchanged',
                    localStored: !!oldKeypair,
                    partial: false
                };
            }

            return {
                status: 'failure',
                message: 'Failed to rotate keys on server; local keys unchanged',
                localStored: !!oldKeypair,
                partial: false
            };
        }

        // Server accepted rotation; store new keys locally (overwrites old keys in single slot)
        try {
            await storeLocal(keypair);
            return {
                status: 'rekey-pending',
                message: 'New keypair generated, stored locally, and uploaded to server. Re-keying of shared secrets pending.',
                localStored: true,
                partial: false
            };
        } catch (storageErr) {
            console.error('Failed to update local keys after server rotation:', storageErr);
            return {
                status: 'rekey-pending',
                message: 'New keypair uploaded to server but local update failed. Server will be authoritative until local recovery.',
                localStored: false,
                partial: true
            };
        }
    } catch (err) {
        console.error('Explicit key regeneration failed:', err);
        return {
            status: 'failure',
            message: 'Key generation failed',
            localStored: !!oldKeypair,
            partial: false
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
