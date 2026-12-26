/**
 * High-level Crypto API
 * Combines key management and envelope encryption into a simple interface
 */

import { passwordCheckServerMessage } from '../utils/passwordCheckError.js';

import {
    generateBackupableKeypair,
    storeInIndexedDB,
    loadFromIndexedDB,
    hasLocalKey,
    clearLocalKeys,
    clearLocalKeysIf,
    loadUnboundFromIndexedDB,
    addUserIdToStoredKey,
    readOwnOrUnboundKey,
    getKeyCounter,
    exportPublicKey,
    backupPrivateKey,
    restorePrivateKey,
    importPublicKey,
    withKeyLock,
    keyLocksAvailable,
    storeInIndexedDBHoldingLock,
    addUserIdToStoredKeyHoldingLock,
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
import { getUser } from '../utils/store.js';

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
 * Headers naming the account a key request is for; the server refuses if the session is another account.
 * @param {string} userId
 * @returns {Object|undefined}
 */
function expectedUserHeaders(userId) {
    return userId ? { 'X-Expected-User-ID': userId } : undefined;
}

/**
 * Create encryption keys for an account that has none on the server.
 * Generates a keypair, uploads the backup (create-only), then stores it locally.
 *
 * Statuses: created (counter is the value after the local write), exists (409 keys_exist; nothing
 * changed), stopped (the local write was refused), failure.
 *
 * @param {string} password - user's password for key backup
 * @param {{userId: string, counter: number}} deps - account and the counter read before the first request;
 *   may also inject uploadKeys/storeInIndexedDB (for tests)
 * @returns {Promise<{status: string, counter: number}>}
 */
export async function initializeEncryption(password, deps = {}) {
    const uploadKeys = deps.uploadKeys || encryptionAPI.uploadKeys;
    const storeLocal = deps.storeInIndexedDB || storeInIndexedDB;
    const userId = deps.userId;
    const counter = deps.counter;
    if (!userId) {
        return { status: 'failure', counter };
    }

    try {
        const keypair = await generateBackupableKeypair();
        const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
        const backup = await backupPrivateKey(keypair.privateKey, password);

        try {
            await uploadKeys({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
                current_password: password,
            }, expectedUserHeaders(userId));
        } catch (err) {
            if (err instanceof ApiError && err.status === 409 && err.data && err.data.error === 'keys_exist') {
                return { status: 'exists', counter };
            }
            throw err;
        }

        const next = await storeLocal(keypair, userId, counter);
        if (next === null) {
            return { status: 'stopped', counter };
        }
        return { status: 'created', counter: next };
    } catch (err) {
        console.error('Failed to initialize encryption:', err);
        return { status: 'failure', counter };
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
    const userId = deps.userId ?? getUser()?.id;
    const headers = expectedUserHeaders(userId);
    // The counter after this call's own write; it is never re-read.
    let counter = deps.counter;
    let serverPublicKey = null;
    let serverWrappedKey = null;

    const outcome = await recover();
    return {
        ...outcome,
        counter,
        ...(outcome.status === 'regeneration-required' ? { serverPublicKey, serverWrappedKey } : {}),
    };

    async function recover() {
    let localKeypair = null;

    if (!userId) {
        return {
            status: 'failure',
            message: 'Not signed in; local keys unchanged',
            localStored: false,
            partial: false
        };
    }

    try {
        // Fetch server backup
        const serverBackup = await getKeys(headers);
        if (!serverBackup || !serverBackup.wrapped_private_key) {
            return {
                status: 'failure',
                message: 'No server backup available',
                localStored: false,
                partial: false
            };
        }
        serverPublicKey = serverBackup.public_key;
        serverWrappedKey = serverBackup.wrapped_private_key;

        // Load any existing local key for this account (non-destructively)
        localKeypair = await loadLocal(userId);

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

            // This account's local pair already is the server key: keep it (it may be extractable)
            // and write nothing.
            if (localKeypair && await verifyAccountKeyIdentity(
                localKeypair.publicKey, localKeypair.privateKey, serverBackup.public_key
            )) {
                return {
                    status: 'restored',
                    message: 'Local key already matches the server backup',
                    localStored: true,
                    partial: false
                };
            }

            // Store the restored keys (replace any local key)
            try {
                const next = await storeLocal({ publicKey, privateKey }, userId, counter);
                if (next === null) {
                    return {
                        status: 'failure',
                        message: 'Your keys changed in another tab or session; nothing was changed',
                        localStored: false,
                        partial: false,
                        refused: true
                    };
                }
                if (typeof next === 'number') {
                    counter = next;
                }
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
                }, headers);

                // Local storage update is not needed; key already exists
                return {
                    status: 'preserved',
                    message: 'Local extractable key matches server identity and has been rewrapped.',
                    localStored: true,
                    partial: false
                };
            } catch (rewrapErr) {
                console.error('Failed to rewrap local key on server:', rewrapErr);

                const serverMessage = passwordCheckServerMessage(rewrapErr);
                if (serverMessage) {
                    return {
                        status: 'failure',
                        message: 'Password check refused; local keys unchanged',
                        serverMessage,
                        localStored: true,
                        partial: false
                    };
                }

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
 * @returns {Promise<{status: string, message: string, localStored: boolean, partial: boolean}>} status is
 *   rekey-pending, invalid-password (403 invalid_password), backup-changed (409 key_backup_changed) or failure
 */
export async function regenerateEncryptionKeysAfterReset(newPassword, deps = {}) {
    const rotateKeys = deps.rotateKeys || encryptionAPI.rotateKeys;
    const loadLocal = deps.loadFromIndexedDB || loadFromIndexedDB;
    const storeLocal = deps.storeInIndexedDB || storeInIndexedDB;
    const previousBackup = deps.previousBackup;
    const userId = deps.userId ?? getUser()?.id;
    const headers = expectedUserHeaders(userId);
    let oldKeypair = null;

    if (!userId) {
        return {
            status: 'failure',
            message: 'Not signed in; nothing was sent',
            localStored: false,
            partial: false
        };
    }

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
        oldKeypair = await loadLocal(userId);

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
            }, headers);
        } catch (err) {
            console.error('Failed to rotate keys on server:', err);

            const serverMessage = passwordCheckServerMessage(err);
            if (serverMessage) {
                return {
                    status: 'failure',
                    message: 'Password check refused; local keys unchanged',
                    serverMessage,
                    localStored: !!oldKeypair,
                    partial: false
                };
            }

            const refusal = keyWriteRefusalMessage(err);
            if (refusal) {
                const code = err.data && err.data.error;
                return {
                    status: code === 'invalid_password' ? 'invalid-password'
                        : code === 'key_backup_changed' ? 'backup-changed'
                            : 'failure',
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
            const next = await storeLocal(keypair, userId, deps.counter);
            if (next === null) {
                return {
                    status: 'rekey-pending',
                    message: 'New keypair uploaded to server but your keys changed in another tab or session, so nothing was stored here. Server will be authoritative until local recovery.',
                    localStored: false,
                    partial: true
                };
            }
            return {
                status: 'rekey-pending',
                message: 'New keypair generated, stored locally, and uploaded to server. Re-keying of shared secrets pending.',
                localStored: true,
                partial: false,
                counter: typeof next === 'number' ? next : deps.counter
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
 * Find this account's local key record (no user id, or this user's id) and keep it when its pair
 * matches `publicKey`. A record with no user id gets this user's id, under the counter rule.
 *
 * Statuses: kept (counter is the value after any write), none (no such record, or it does not match),
 * read-failed (the record could not be read), write-failed (the user id could not be added).
 *
 * @param {string} userId
 * @param {string} publicKey - base64 public key from the server backup
 * @param {number} counter - read before the first request
 * @param {object} [deps] - injectable readOwnOrUnboundKey/addUserIdToStoredKey. A caller that holds the key
 *   lock passes the HoldingLock variant of addUserIdToStoredKey.
 * @returns {Promise<{status: string, counter: number}>}
 */
export async function keepMatchingLocalKey(userId, publicKey, counter, deps = {}) {
    const readRecord = deps.readOwnOrUnboundKey || readOwnOrUnboundKey;
    const addUserId = deps.addUserIdToStoredKey || addUserIdToStoredKey;

    let record;
    try {
        record = await readRecord(userId);
    } catch (err) {
        console.error('Failed to read the stored key:', err);
        return { status: 'read-failed', counter };
    }
    if (!record || !await verifyAccountKeyIdentity(record.publicKey, record.privateKey, publicKey)) {
        return { status: 'none', counter };
    }
    if (record.hasUserId) {
        return { status: 'kept', counter };
    }
    try {
        const next = await addUserId(userId, counter);
        return next === null ? { status: 'write-failed', counter } : { status: 'kept', counter: next };
    } catch (err) {
        console.error('Failed to add the user id to the stored key:', err);
        return { status: 'write-failed', counter };
    }
}

/**
 * Check whether this password opens the server key backup, and keep a working copy of the key on this
 * device where possible. Never sends a POST or PUT and never calls unlockForUser.
 *
 * Statuses: restored (localStored tells whether this device now holds the key), local-key-kept (the backup
 * does not open but a matching local key was kept), backup-locked (carries the fetched public_key and
 * wrapped_private_key), no-backup (404), failure.
 *
 * @param {string} password
 * @param {string} userId
 * @param {object} [deps] - injectable getKeys/readOwnOrUnboundKey/addUserIdToStoredKey/storeInIndexedDB/getKeyCounter
 * @returns {Promise<{status: string, localStored?: boolean, public_key?: string, wrapped_private_key?: string}>}
 */
export async function probeBackup(password, userId, deps = {}) {
    const getKeys = deps.getKeys || encryptionAPI.getKeys;
    const storeLocal = deps.storeInIndexedDB || storeInIndexedDB;
    const readCounter = deps.getKeyCounter || getKeyCounter;

    if (!userId) {
        return { status: 'failure' };
    }
    try {
        const counter = await readCounter();
        let backup;
        try {
            backup = await getKeys(expectedUserHeaders(userId));
        } catch (err) {
            if (err instanceof ApiError && err.status === 404) {
                return { status: 'no-backup' };
            }
            return { status: 'failure' };
        }
        if (!backup || !backup.public_key || !backup.wrapped_private_key) {
            return { status: 'failure' };
        }

        let opened = null;
        try {
            const privateKey = await restorePrivateKey(
                backup.wrapped_private_key, backup.key_salt, backup.key_iv, password
            );
            const publicKey = await importPublicKey(backup.public_key);
            if (await verifyAccountKeyIdentity(publicKey, privateKey, backup.public_key)) {
                opened = { publicKey, privateKey };
            }
        } catch {
            opened = null;
        }

        const local = await keepMatchingLocalKey(userId, backup.public_key, counter, deps);
        if (local.status === 'read-failed') {
            return { status: 'failure' };
        }

        if (opened) {
            if (local.status === 'kept') {
                return { status: 'restored', localStored: true };
            }
            if (local.status === 'write-failed') {
                return { status: 'restored', localStored: false };
            }
            try {
                const next = await storeLocal(opened, userId, counter);
                return { status: 'restored', localStored: next !== null };
            } catch (err) {
                console.error('Failed to store restored keys locally:', err);
                return { status: 'restored', localStored: false };
            }
        }

        if (local.status === 'kept') {
            return { status: 'local-key-kept' };
        }
        if (local.status === 'write-failed') {
            return { status: 'failure' };
        }
        return {
            status: 'backup-locked',
            public_key: backup.public_key,
            wrapped_private_key: backup.wrapped_private_key,
        };
    } catch (err) {
        console.error('Failed to check the encryption backup:', err);
        return { status: 'failure' };
    }
}

export const KEYS_LOCKED_MESSAGE = 'Your encrypted chat links could not be unlocked on this device.';
export const ONLY_COPY_WARNING = 'Logging out will remove the only working copy of your encryption key.';
export const BACKUP_LOCKED_MESSAGE =
    'Your encryption backup could not be opened with this password. Go to your profile to create new encryption keys.';
export const RELOGIN_TO_UNLOCK_MESSAGE =
    'Log out and log in again to unlock your encrypted chat links on this device.';

/**
 * Resolve a stored key that has no user id (kept by an older version). It is bound to this account
 * only when it matches the server public key. A definite mismatch or a 404 clears it. Any other
 * error leaves it alone. Writes use the expected counter and stop if it was refused.
 *
 * Outcomes: none (no such record), adopted (user id added), cleared (notFound tells a 404 from a
 * mismatch), stopped (a write was refused), error (nothing changed).
 *
 * @param {string} userId
 * @param {number} counter - read before the first request
 * @param {object} [deps] - injectable getKeys/loadUnboundFromIndexedDB/addUserIdToStoredKey/clearLocalKeysIf
 * @returns {Promise<{outcome: string, counter: number, notFound?: boolean}>}
 */
export async function adoptUnboundKey(userId, counter, deps = {}) {
    const getKeys = deps.getKeys || encryptionAPI.getKeys;
    const loadUnbound = deps.loadUnboundFromIndexedDB || loadUnboundFromIndexedDB;
    const addUserId = deps.addUserIdToStoredKey || addUserIdToStoredKey;
    const clearIf = deps.clearLocalKeysIf || clearLocalKeysIf;

    try {
        const unbound = await loadUnbound();
        if (!unbound) {
            return { outcome: 'none', counter };
        }

        let backup = null;
        let notFound = false;
        try {
            backup = await getKeys(expectedUserHeaders(userId));
        } catch (err) {
            if (!(err instanceof ApiError && err.status === 404)) {
                return { outcome: 'error', counter };
            }
            notFound = true;
        }

        if (backup && backup.public_key && await verifyAccountKeyIdentity(
            unbound.publicKey, unbound.privateKey, backup.public_key
        )) {
            const next = await addUserId(userId, counter);
            return next === null ? { outcome: 'stopped', counter } : { outcome: 'adopted', counter: next };
        }

        if (!backup && !notFound) {
            return { outcome: 'error', counter };
        }
        const next = await clearIf(counter);
        return next === null
            ? { outcome: 'stopped', counter }
            : { outcome: 'cleared', counter: next, notFound };
    } catch (err) {
        console.error('Failed to check the stored key:', err);
        return { outcome: 'error', counter };
    }
}

/**
 * The one key step after a full login. Makes this browser hold this account's private key where it
 * can, and never throws.
 *
 * Statuses: unlocked, backup-locked (the backup cannot be opened with this password), stopped (a key
 * write was refused because the counter changed, e.g. a logout in another tab), failure (nothing
 * changed). `warning` is set when a working local key was kept although the backup cannot be opened.
 *
 * @param {{id: string}} user
 * @param {string} password
 * @param {number} counter - read before the login request
 * @param {object} [deps] - injectable API and key storage functions (for tests)
 * @returns {Promise<{status: string, message: string, counter: number, warning?: string}>}
 */
export async function unlockForUser(user, password, counter, deps = {}) {
    const getKeys = deps.getKeys || encryptionAPI.getKeys;
    const loadLocal = deps.loadFromIndexedDB || loadFromIndexedDB;
    const clearIf = deps.clearLocalKeysIf || clearLocalKeysIf;
    const userId = user && user.id;
    let c = counter;

    const done = (status, message, extra = {}) => ({ status, message, counter: c, ...extra });
    const stopped = () => done('stopped', 'Your keys changed in another tab or session; nothing more was changed');
    const failure = (message) => done('failure', message || 'Keys could not be unlocked; nothing was changed');

    if (!userId || !Number.isInteger(counter)) {
        return failure();
    }
    const headers = expectedUserHeaders(userId);

    // Restore from the server backup into the (already cleared or empty) slot.
    const restore = async () => {
        const r = await recoverEncryptionAfterPasswordReset(password, { ...deps, userId, counter: c });
        c = r.counter;
        if (r.refused) {
            return stopped();
        }
        if (r.status === 'restored' && r.localStored) {
            return done('unlocked', r.message);
        }
        if (r.status === 'regeneration-required') {
            return done('backup-locked', r.message);
        }
        return failure(r.message);
    };

    try {
        let local = await loadLocal(userId);
        let cleared = false;
        let notFound = false;

        if (!local) {
            const r = await adoptUnboundKey(userId, c, deps);
            c = r.counter;
            if (r.outcome === 'stopped') {
                return stopped();
            }
            if (r.outcome === 'error') {
                return failure();
            }
            if (r.outcome === 'adopted') {
                local = await loadLocal(userId);
            } else if (r.outcome === 'cleared') {
                cleared = true;
                notFound = !!r.notFound;
            }
        }

        if (local) {
            // This user's key is present: refresh a stale backup when possible.
            const r = await recoverEncryptionAfterPasswordReset(password, { ...deps, userId, counter: c });
            c = r.counter;
            if (r.refused) {
                return stopped();
            }
            if (r.status === 'restored' || r.status === 'preserved') {
                return r.localStored ? done('unlocked', r.message) : failure(r.message);
            }
            if (r.status === 'regeneration-required') {
                const keep = r.serverPublicKey && await verifyAccountKeyIdentity(
                    local.publicKey, local.privateKey, r.serverPublicKey
                );
                if (keep) {
                    return done('unlocked', r.message, { warning: ONLY_COPY_WARNING });
                }
                const next = await clearIf(c);
                if (next === null) {
                    return stopped();
                }
                c = next;
                return done('backup-locked', r.message);
            }
            return failure(r.message);
        }

        // No key, or another account's key: the server decides.
        if (!cleared) {
            try {
                await getKeys(headers);
            } catch (err) {
                if (!(err instanceof ApiError && err.status === 404)) {
                    return failure();
                }
                notFound = true;
            }
            const next = await clearIf(c);
            if (next === null) {
                return stopped();
            }
            c = next;
        }

        if (!notFound) {
            return await restore();
        }

        const init = await initializeEncryption(password, { ...deps, userId, counter: c });
        c = init.counter;
        if (init.status === 'created') {
            return done('unlocked', 'New encryption keys created');
        }
        if (init.status === 'stopped') {
            return stopped();
        }
        if (init.status === 'exists') {
            return await restore();
        }
        return failure();
    } catch (err) {
        console.error('Failed to unlock encryption keys:', err);
        return failure();
    }
}

// The password typed at login, kept only in memory while the user finishes two-factor login.
const PENDING_UNLOCK_MS = 10 * 60 * 1000;
let pendingUnlock = null;

/**
 * Hold the login password for the two-factor step. It expires after 10 minutes (the lifetime of the
 * pending_mfa / mfa_setup tokens). It is never written to storage, the URL, logs or the store.
 * @param {string} password
 * @param {string} userId
 * @param {number} counter - read before the login request
 * @param {{now?: () => number}} [options] - injectable clock (for tests)
 */
export function setPendingUnlock(password, userId, counter, options = {}) {
    clearPendingUnlock();
    const now = options.now || Date.now;
    const timer = setTimeout(clearPendingUnlock, PENDING_UNLOCK_MS);
    if (timer && typeof timer.unref === 'function') {
        timer.unref();
    }
    pendingUnlock = { password, userId, counter, expiresAt: now() + PENDING_UNLOCK_MS, timer, now };
}

/**
 * Forget the held password, user id and counter.
 */
export function clearPendingUnlock() {
    if (pendingUnlock) {
        clearTimeout(pendingUnlock.timer);
    }
    pendingUnlock = null;
}

/**
 * Run the key step after the server issued the full token. The pending password is taken (and
 * cleared) first, so it is used at most once, and only for the user it was typed for. Never throws.
 * @param {{id: string}} user
 * @param {object} [deps] - injectable now/unlockForUser (for tests); the rest goes to unlockForUser
 * @returns {Promise<object|null>} the unlock result, or null when there was nothing to use
 */
export async function completePendingUnlock(user, deps = {}) {
    const taken = pendingUnlock;
    clearPendingUnlock();
    if (!taken || !user || user.id !== taken.userId) {
        return null;
    }
    const now = deps.now || taken.now;
    if (now() >= taken.expiresAt) {
        return null;
    }
    try {
        const unlock = deps.unlockForUser || unlockForUser;
        return await unlock(user, taken.password, taken.counter, deps);
    } catch (err) {
        console.error('Failed to unlock encryption keys:', err);
        return null;
    }
}

/**
 * Get the user's private key from IndexedDB
 * @returns {Promise<CryptoKey|null>}
 */
export async function getPrivateKey() {
    const keypair = await loadFromIndexedDB(getUser()?.id);
    return keypair ? keypair.privateKey : null;
}

/**
 * Get the user's public key from IndexedDB
 * @returns {Promise<CryptoKey|null>}
 */
export async function getPublicKey() {
    const keypair = await loadFromIndexedDB(getUser()?.id);
    return keypair ? keypair.publicKey : null;
}

/**
 * Check if the user has a local encryption key
 * @returns {Promise<boolean>}
 */
export { hasLocalKey, clearLocalKeys, getKeyCounter };

// Re-export envelope encryption functions for direct use
export { encryptForMembers, decryptSecret, generateDEK, aesGcmEncrypt, wrapDEK, unwrapDEK, wrapDEKForRecipients, importPublicKey, exportPublicKey };

/**
 * Create new keys while holding the key lock from the local-record check through the rotate and the
 * local store. Shared by every page that offers to create new keys.
 *
 * Results: {unavailable: true} (no Web Locks; nothing sent), {kept: true} (a matching local record exists;
 * nothing sent), {failed: true} (the check or the lock failed; nothing sent), otherwise the outcome of
 * regenerateEncryptionKeysAfterReset.
 *
 * @param {string} password
 * @param {object} options
 * @param {string} options.userId - the account recorded when the backup was observed
 * @param {{public_key: string, wrapped_private_key: string}} options.previousBackup - the backup that could not be opened
 * @param {object} [deps] - injectable lock/store/check/rotate functions
 */
export async function regenerateKeysUnderLock(password, { userId, previousBackup }, deps = {}) {
    const locksAvailable = deps.keyLocksAvailable || keyLocksAvailable;
    const lock = deps.withKeyLock || withKeyLock;
    const readCounter = deps.getKeyCounter || getKeyCounter;
    const keepLocal = deps.keepMatchingLocalKey || keepMatchingLocalKey;
    const regenerate = deps.regenerateEncryptionKeysAfterReset || regenerateEncryptionKeysAfterReset;

    if (!locksAvailable()) {
        return { unavailable: true };
    }
    if (!previousBackup || !previousBackup.public_key || !previousBackup.wrapped_private_key) {
        return { failed: true };
    }
    try {
        return await lock(async () => {
            const counter = await readCounter();
            const local = await keepLocal(userId, previousBackup.public_key, counter, {
                addUserIdToStoredKey: deps.addUserIdToStoredKeyHoldingLock || addUserIdToStoredKeyHoldingLock,
            });
            if (local.status === 'kept') {
                return { kept: true };
            }
            if (local.status !== 'none') {
                return { failed: true };
            }
            return regenerate(password, {
                userId,
                previousBackup: {
                    public_key: previousBackup.public_key,
                    wrapped_private_key: previousBackup.wrapped_private_key,
                },
                counter,
                storeInIndexedDB: deps.storeInIndexedDBHoldingLock || storeInIndexedDBHoldingLock,
            });
        });
    } catch (err) {
        console.error('Key regeneration failed:', err);
        return { failed: true };
    }
}
