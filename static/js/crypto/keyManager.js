/**
 * Key Manager - RSA-OAEP keypair lifecycle management
 * Handles generation, IndexedDB storage, and PBKDF2-based backup/restore
 */

const DB_NAME = 'crr-crypto';
const DB_VERSION = 1;
const STORE_NAME = 'keys';
const KEY_ID = 'user-keypair';
const COUNTER_ID = 'key-counter';

const PBKDF2_ITERATIONS = 600000;
const RSA_KEY_SIZE = 2048;

/**
 * Open the IndexedDB database
 */
function openDB() {
    return new Promise((resolve, reject) => {
        const request = indexedDB.open(DB_NAME, DB_VERSION);
        request.onupgradeneeded = () => {
            const db = request.result;
            if (!db.objectStoreNames.contains(STORE_NAME)) {
                db.createObjectStore(STORE_NAME, { keyPath: 'id' });
            }
        };
        request.onsuccess = () => resolve(request.result);
        request.onerror = () => reject(request.error);
    });
}

/**
 * Run one readwrite transaction over the key record and the counter record.
 *
 * Every write that goes through here increments the counter in the same transaction and resolves
 * with the new value. When `expectedCounter` is given and the stored counter differs, nothing is
 * written and the result is null. `apply(store, record)` receives the current key record and may
 * return false to refuse (nothing is written, the counter is not incremented).
 *
 * @param {number|undefined} expectedCounter - undefined writes unconditionally
 * @param {(store: IDBObjectStore, record: object|undefined) => boolean|void} apply
 * @returns {Promise<number|null>} the new counter, or null if the write was refused
 */
async function writeKeyRecord(expectedCounter, apply) {
    const db = await openDB();
    return new Promise((resolve, reject) => {
        const tx = db.transaction(STORE_NAME, 'readwrite');
        const store = tx.objectStore(STORE_NAME);
        let result = null;
        const counterRequest = store.get(COUNTER_ID);
        counterRequest.onsuccess = () => {
            const current = counterRequest.result ? counterRequest.result.value : 0;
            if (expectedCounter !== undefined && current !== expectedCounter) {
                return;
            }
            const recordRequest = store.get(KEY_ID);
            recordRequest.onsuccess = () => {
                if (apply(store, recordRequest.result) === false) {
                    return;
                }
                result = current + 1;
                store.put({ id: COUNTER_ID, value: result });
            };
        };
        tx.oncomplete = () => resolve(result);
        tx.onerror = () => reject(tx.error);
        tx.onabort = () => reject(tx.error);
    });
}

const KEY_LOCK_NAME = 'crr-crypto-key';
let injectedLocks;

/**
 * Replace the lock manager (for tests). Pass undefined to use navigator.locks again.
 * @param {{request: Function}|null|undefined} locks - null simulates a browser without Web Locks
 */
export function setKeyLockManager(locks) {
    injectedLocks = locks;
}

function lockManager() {
    if (injectedLocks !== undefined) {
        return injectedLocks;
    }
    return (typeof navigator !== 'undefined' && navigator.locks) || null;
}

/**
 * Whether the exclusive key lock can be taken in this browser.
 * @returns {boolean}
 */
export function keyLocksAvailable() {
    return !!lockManager();
}

/**
 * Run `fn` holding the exclusive Web Lock `crr-crypto-key`. The lock is not reentrant: code that
 * already holds it must use the *HoldingLock store functions. Without Web Locks, `fn` runs unlocked.
 * Clears never take this lock, so logout never waits.
 * @template T
 * @param {() => Promise<T>} fn
 * @returns {Promise<T>}
 */
export async function withKeyLock(fn) {
    const locks = lockManager();
    if (!locks) {
        return fn();
    }
    return locks.request(KEY_LOCK_NAME, { mode: 'exclusive' }, () => fn());
}

function requireCounter(expectedCounter) {
    if (!Number.isInteger(expectedCounter)) {
        throw new Error('An expected key counter is required');
    }
}

/**
 * Read the key counter. Read it once, before the first request of a key operation.
 * @returns {Promise<number>}
 */
export async function getKeyCounter() {
    const db = await openDB();
    return new Promise((resolve, reject) => {
        const tx = db.transaction(STORE_NAME, 'readonly');
        const request = tx.objectStore(STORE_NAME).get(COUNTER_ID);
        request.onsuccess = () => resolve(request.result ? request.result.value : 0);
        request.onerror = () => reject(request.error);
    });
}

/**
 * Store keypair in IndexedDB (non-extractable), bound to one account.
 * @param {CryptoKeyPair} keypair
 * @param {string} userId - the account the key belongs to
 * @param {number} expectedCounter - nothing is written if the stored counter differs
 * @returns {Promise<number|null>} the new counter, or null if the write was refused
 */
export async function storeInIndexedDB(keypair, userId, expectedCounter) {
    return withKeyLock(() => storeInIndexedDBHoldingLock(keypair, userId, expectedCounter));
}

/**
 * Same as storeInIndexedDB, for code that already holds the key lock.
 * @param {CryptoKeyPair} keypair
 * @param {string} userId
 * @param {number} expectedCounter
 * @returns {Promise<number|null>}
 */
export async function storeInIndexedDBHoldingLock(keypair, userId, expectedCounter) {
    if (!userId) {
        throw new Error('A user id is required to store a key');
    }
    requireCounter(expectedCounter);
    return writeKeyRecord(expectedCounter, (store) => {
        store.put({
            id: KEY_ID,
            userId,
            publicKey: keypair.publicKey,
            privateKey: keypair.privateKey,
        });
    });
}

/**
 * Read the stored key record
 * @returns {Promise<object|null>}
 */
async function readKeyRecord() {
    try {
        const db = await openDB();
        return await new Promise((resolve, reject) => {
            const tx = db.transaction(STORE_NAME, 'readonly');
            const request = tx.objectStore(STORE_NAME).get(KEY_ID);
            request.onsuccess = () => resolve(request.result || null);
            request.onerror = () => reject(request.error);
        });
    } catch {
        return null;
    }
}

/**
 * Read the stored key record for a user who may hold it: the record has this user's id or none.
 * Unlike the loaders above, a read error is thrown, not hidden.
 * @param {string} userId
 * @returns {Promise<{publicKey: CryptoKey, privateKey: CryptoKey, hasUserId: boolean}|null>}
 */
export async function readOwnOrUnboundKey(userId) {
    const db = await openDB();
    const record = await new Promise((resolve, reject) => {
        const tx = db.transaction(STORE_NAME, 'readonly');
        const request = tx.objectStore(STORE_NAME).get(KEY_ID);
        request.onsuccess = () => resolve(request.result || null);
        request.onerror = () => reject(request.error);
    });
    if (!record || (record.userId && record.userId !== userId)) {
        return null;
    }
    return { publicKey: record.publicKey, privateKey: record.privateKey, hasUserId: !!record.userId };
}

/**
 * Load this user's keypair from IndexedDB. A record without a user id, or with another user's id,
 * counts as absent.
 * @param {string} userId
 * @returns {Promise<{publicKey: CryptoKey, privateKey: CryptoKey}|null>}
 */
export async function loadFromIndexedDB(userId) {
    if (!userId) {
        return null;
    }
    const record = await readKeyRecord();
    if (!record || !record.userId || record.userId !== userId) {
        return null;
    }
    return { publicKey: record.publicKey, privateKey: record.privateKey };
}

/**
 * Load a keypair stored by an older version, with no user id.
 * @returns {Promise<{publicKey: CryptoKey, privateKey: CryptoKey}|null>}
 */
export async function loadUnboundFromIndexedDB() {
    const record = await readKeyRecord();
    if (!record || record.userId) {
        return null;
    }
    return { publicKey: record.publicKey, privateKey: record.privateKey };
}

/**
 * Add a user id to a stored record that has none.
 * @param {string} userId
 * @param {number} expectedCounter
 * @returns {Promise<number|null>} the new counter, or null if refused
 */
export async function addUserIdToStoredKey(userId, expectedCounter) {
    return withKeyLock(() => addUserIdToStoredKeyHoldingLock(userId, expectedCounter));
}

/**
 * Same as addUserIdToStoredKey, for code that already holds the key lock.
 * @param {string} userId
 * @param {number} expectedCounter
 * @returns {Promise<number|null>}
 */
export async function addUserIdToStoredKeyHoldingLock(userId, expectedCounter) {
    if (!userId) {
        throw new Error('A user id is required');
    }
    requireCounter(expectedCounter);
    return writeKeyRecord(expectedCounter, (store, record) => {
        if (!record || record.userId) {
            return false;
        }
        store.put({ ...record, userId });
    });
}

/**
 * Check if this user has a local key in IndexedDB
 * @param {string} userId
 * @returns {Promise<boolean>}
 */
export async function hasLocalKey(userId) {
    const keys = await loadFromIndexedDB(userId);
    return keys !== null;
}

/**
 * Clear keys from IndexedDB unconditionally (logout, account deletion).
 * @returns {Promise<number>} the new counter
 */
export async function clearLocalKeys() {
    return writeKeyRecord(undefined, (store) => {
        store.delete(KEY_ID);
    });
}

/**
 * Clear keys from IndexedDB only if the counter still equals the value read before the operation.
 * @param {number} expectedCounter
 * @returns {Promise<number|null>} the new counter, or null if refused
 */
export async function clearLocalKeysIf(expectedCounter) {
    requireCounter(expectedCounter);
    return writeKeyRecord(expectedCounter, (store) => {
        store.delete(KEY_ID);
    });
}

/**
 * Export public key as base64-encoded SPKI
 * @param {CryptoKey} publicKey
 * @returns {Promise<string>}
 */
export async function exportPublicKey(publicKey) {
    const exported = await crypto.subtle.exportKey('spki', publicKey);
    return bufferToBase64(exported);
}

/**
 * Import public key from base64-encoded SPKI
 * @param {string} base64Key
 * @returns {Promise<CryptoKey>}
 */
export async function importPublicKey(base64Key) {
    const keyData = base64ToBuffer(base64Key);
    return await crypto.subtle.importKey(
        'spki',
        keyData,
        { name: 'RSA-OAEP', hash: 'SHA-256' },
        true,
        ['encrypt', 'wrapKey']
    );
}

/**
 * Derive an AES-256 wrapping key from a password using PBKDF2
 * @param {string} password
 * @param {Uint8Array} salt
 * @returns {Promise<CryptoKey>}
 */
async function deriveWrappingKey(password, salt) {
    const passwordKey = await crypto.subtle.importKey(
        'raw',
        new TextEncoder().encode(password),
        'PBKDF2',
        false,
        ['deriveKey']
    );

    return await crypto.subtle.deriveKey(
        {
            name: 'PBKDF2',
            salt,
            iterations: PBKDF2_ITERATIONS,
            hash: 'SHA-256',
        },
        passwordKey,
        { name: 'AES-GCM', length: 256 },
        false,
        ['wrapKey', 'unwrapKey']
    );
}

/**
 * Backup private key by wrapping with password-derived key
 * @param {CryptoKey} privateKey - the private key to wrap
 * @param {string} password - user's password
 * @returns {Promise<{wrappedKey: string, salt: string, iv: string}>}
 */
export async function backupPrivateKey(privateKey, password) {
    const salt = crypto.getRandomValues(new Uint8Array(16));
    const iv = crypto.getRandomValues(new Uint8Array(12));
    const wrappingKey = await deriveWrappingKey(password, salt);

    // Export the private key first (need extractable version for wrapping)
    // Since we generated non-extractable keys, we need to re-export via wrapping
    const wrapped = await crypto.subtle.wrapKey(
        'pkcs8',
        privateKey,
        wrappingKey,
        { name: 'AES-GCM', iv }
    );

    return {
        wrappedKey: bufferToBase64(wrapped),
        salt: bufferToBase64(salt),
        iv: bufferToBase64(iv),
    };
}

/**
 * Restore private key from wrapped backup
 * @param {string} wrappedKeyBase64
 * @param {string} saltBase64
 * @param {string} ivBase64
 * @param {string} password
 * @param {{extractable?: boolean}} [options] - extractable keys are for short-lived in-memory
 *   re-wrapping only; never store them
 * @returns {Promise<CryptoKey>}
 */
export async function restorePrivateKey(wrappedKeyBase64, saltBase64, ivBase64, password, options = {}) {
    const wrappedKey = base64ToBuffer(wrappedKeyBase64);
    const salt = base64ToBuffer(saltBase64);
    const iv = base64ToBuffer(ivBase64);
    const wrappingKey = await deriveWrappingKey(password, salt);

    return await crypto.subtle.unwrapKey(
        'pkcs8',
        wrappedKey,
        wrappingKey,
        { name: 'AES-GCM', iv },
        { name: 'RSA-OAEP', hash: 'SHA-256' },
        options.extractable === true, // non-extractable unless re-wrapping in memory
        ['decrypt', 'unwrapKey']
    );
}

/**
 * Generate a new keypair suitable for backup (extractable private key for wrapping)
 * @returns {Promise<CryptoKeyPair>}
 */
export async function generateBackupableKeypair() {
    return await crypto.subtle.generateKey(
        {
            name: 'RSA-OAEP',
            modulusLength: RSA_KEY_SIZE,
            publicExponent: new Uint8Array([1, 0, 1]),
            hash: 'SHA-256',
        },
        true, // extractable so we can wrap for backup
        ['encrypt', 'decrypt', 'wrapKey', 'unwrapKey']
    );
}

// --- Utility functions ---

function bufferToBase64(buffer) {
    const bytes = new Uint8Array(buffer);
    let binary = '';
    for (let i = 0; i < bytes.byteLength; i++) {
        binary += String.fromCharCode(bytes[i]);
    }
    return btoa(binary);
}

function base64ToBuffer(base64) {
    const binary = atob(base64);
    const bytes = new Uint8Array(binary.length);
    for (let i = 0; i < binary.length; i++) {
        bytes[i] = binary.charCodeAt(i);
    }
    return bytes.buffer;
}

export { bufferToBase64, base64ToBuffer };
