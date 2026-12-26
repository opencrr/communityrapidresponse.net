/**
 * Encryption Recovery Tests
 * Tests the recovery functions with real WebCrypto
 * Uses Node.js node:test framework
 */

import test from 'node:test';
import assert from 'node:assert';
import {
    generateBackupableKeypair,
    exportPublicKey,
    backupPrivateKey,
    importPublicKey,
    restorePrivateKey,
} from './keyManager.js';
import {
    recoverEncryptionAfterPasswordReset,
    regenerateEncryptionKeysAfterReset,
} from './index.js';
import { ApiError } from '../api/client.js';

const TEST_USER_ID = 'user-1';

// Mock IndexedDB storage
let mockIndexedDBStore = null;

async function mockStoreInIndexedDB(keypair) {
    mockIndexedDBStore = keypair;
}

async function mockLoadFromIndexedDB() {
    return mockIndexedDBStore;
}

async function mockClearLocalKeys() {
    mockIndexedDBStore = null;
}

// Server backup the caller fetched before regenerating
const PREVIOUS_BACKUP = { public_key: 'previous-public-key', wrapped_private_key: 'previous-wrapped' };

// Mock API client
const MockApiError = ApiError;

let mockApiClient = {
    getKeysResponse: null,
    getKeysError: null,
    updateKeysError: null,
    rotateKeysError: null,
};

async function mockGetKeys() {
    if (mockApiClient.getKeysError) {
        throw mockApiClient.getKeysError;
    }
    return mockApiClient.getKeysResponse;
}

async function mockUpdateKeys(data) {
    if (mockApiClient.updateKeysError) {
        throw mockApiClient.updateKeysError;
    }
}

async function mockRotateKeys(data) {
    if (mockApiClient.rotateKeysError) {
        throw mockApiClient.rotateKeysError;
    }
}

// Test helper to verify RSA-OAEP keypair identity
async function verifyKeypairIdentity(publicKey, privateKey) {
    try {
        const testMessage = new TextEncoder().encode('identity-verification-test');
        const encrypted = await crypto.subtle.encrypt('RSA-OAEP', publicKey, testMessage);
        const decrypted = await crypto.subtle.decrypt('RSA-OAEP', privateKey, encrypted);
        const decryptedText = new TextDecoder().decode(decrypted);
        return decryptedText === 'identity-verification-test';
    } catch {
        return false;
    }
}

test('keypair generation produces extractable private key', async (t) => {
    const keypair = await generateBackupableKeypair();

    // Verify private key is extractable
    const exported = await crypto.subtle.exportKey('jwk', keypair.privateKey);
    assert(exported, 'should export private key');
    assert.strictEqual(exported.kty, 'RSA', 'should be RSA key');
});

test('backup and restore preserves RSA-OAEP keypair', async (t) => {
    const password = 'testpass123';
    const keypair = await generateBackupableKeypair();
    const publicKeyBase64 = await exportPublicKey(keypair.publicKey);

    // Backup the private key
    const backup = await backupPrivateKey(keypair.privateKey, password);

    // Restore the private key
    const restoredPrivateKey = await restorePrivateKey(
        backup.wrappedKey,
        backup.salt,
        backup.iv,
        password
    );

    // Restored key should be non-extractable
    let isExtractable = false;
    try {
        await crypto.subtle.exportKey('jwk', restoredPrivateKey);
        isExtractable = true;
    } catch {
        isExtractable = false;
    }
    assert.strictEqual(isExtractable, false, 'restored key should be non-extractable');

    // But it should still work for decryption
    const testMessage = new TextEncoder().encode('test');
    const encrypted = await crypto.subtle.encrypt('RSA-OAEP', keypair.publicKey, testMessage);
    const decrypted = await crypto.subtle.decrypt('RSA-OAEP', restoredPrivateKey, encrypted);
    const decryptedText = new TextDecoder().decode(decrypted);
    assert.strictEqual(decryptedText, 'test', 'restored key should decrypt correctly');
});

test('wrong password fails to restore key', async (t) => {
    const password = 'correct123';
    const wrongPassword = 'wrong456';
    const keypair = await generateBackupableKeypair();

    const backup = await backupPrivateKey(keypair.privateKey, password);

    // Try to restore with wrong password
    let restoreError = null;
    try {
        await restorePrivateKey(
            backup.wrappedKey,
            backup.salt,
            backup.iv,
            wrongPassword
        );
    } catch (err) {
        restoreError = err;
    }

    assert(restoreError, 'should throw error on wrong password');
});

test('public key export is deterministic', async (t) => {
    const keypair = await generateBackupableKeypair();

    const export1 = await exportPublicKey(keypair.publicKey);
    const export2 = await exportPublicKey(keypair.publicKey);

    assert.strictEqual(export1, export2, 'public key export should be deterministic');
});

test('keypair identity verification with encrypt/decrypt challenge', async (t) => {
    const keypair = await generateBackupableKeypair();

    // Should pass for matching keypair
    const matches = await verifyKeypairIdentity(keypair.publicKey, keypair.privateKey);
    assert.strictEqual(matches, true, 'matching keypair should verify');
});

test('keypair identity verification fails for mismatched keys', async (t) => {
    const keypair1 = await generateBackupableKeypair();
    const keypair2 = await generateBackupableKeypair();

    // Should fail when public and private keys are from different pairs
    const matches = await verifyKeypairIdentity(keypair1.publicKey, keypair2.privateKey);
    assert.strictEqual(matches, false, 'mismatched keypair should not verify');
});

test('restored key is non-extractable and cannot be re-backed-up', async (t) => {
    const oldPassword = 'oldpass123';
    const newPassword = 'newpass456';
    const keypair = await generateBackupableKeypair();

    // First backup with old password
    const backup1 = await backupPrivateKey(keypair.privateKey, oldPassword);

    // Restore with old password
    const restored = await restorePrivateKey(
        backup1.wrappedKey,
        backup1.salt,
        backup1.iv,
        oldPassword
    );

    // Restored key should be non-extractable
    let isExtractable = false;
    try {
        await crypto.subtle.exportKey('jwk', restored);
        isExtractable = true;
    } catch {
        isExtractable = false;
    }
    assert.strictEqual(isExtractable, false, 'restored key should be non-extractable');

    // Trying to re-backup should fail
    let reBackupError = null;
    try {
        await backupPrivateKey(restored, newPassword);
    } catch (err) {
        reBackupError = err;
    }
    assert(reBackupError, 'should not be able to re-backup non-extractable key');
});

test('public key import/export round-trip', async (t) => {
    const keypair = await generateBackupableKeypair();
    const publicKeyBase64 = await exportPublicKey(keypair.publicKey);

    // Import the exported key
    const importedKey = await importPublicKey(publicKeyBase64);

    // Use it to encrypt something
    const testMessage = new TextEncoder().encode('test');
    const encrypted = await crypto.subtle.encrypt('RSA-OAEP', importedKey, testMessage);

    // Decrypt with original key's private key
    const decrypted = await crypto.subtle.decrypt('RSA-OAEP', keypair.privateKey, encrypted);
    const decryptedText = new TextDecoder().decode(decrypted);

    assert.strictEqual(decryptedText, 'test', 'imported key should work for encryption');
});

test('extractable keypair can verify identity multiple times', async (t) => {
    const keypair = await generateBackupableKeypair();

    // Verify multiple times - should always succeed
    const verify1 = await verifyKeypairIdentity(keypair.publicKey, keypair.privateKey);
    const verify2 = await verifyKeypairIdentity(keypair.publicKey, keypair.privateKey);
    const verify3 = await verifyKeypairIdentity(keypair.publicKey, keypair.privateKey);

    assert.strictEqual(verify1, true, 'first verification should pass');
    assert.strictEqual(verify2, true, 'second verification should pass');
    assert.strictEqual(verify3, true, 'third verification should pass');
});

// ============================================================================
// Recovery function tests - these are the critical test suite
// ============================================================================

test('recover from server backup when IndexedDB is empty', async (t) => {
    // Reset mocks
    mockIndexedDBStore = null;
    mockApiClient = { getKeysResponse: null, getKeysError: null };

    const password = 'testpassword123';
    const keypair = await generateBackupableKeypair();
    const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
    const backup = await backupPrivateKey(keypair.privateKey, password);

    // Set up server response with backup
    mockApiClient.getKeysResponse = {
        public_key: publicKeyBase64,
        wrapped_private_key: backup.wrappedKey,
        key_salt: backup.salt,
        key_iv: backup.iv,
    };

    // Call recovery with empty IndexedDB
    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'restored', 'should restore from server backup');
    assert.strictEqual(result.localStored, true, 'should store locally');
    assert.strictEqual(result.partial, false, 'should not be partial');
    assert(mockIndexedDBStore, 'should have stored keypair');
});

test('preserve and rewrap matching extractable local key when server restore fails', async (t) => {
    const password = 'oldpass123';
    const newPassword = 'newpass456';

    // Create a matching keypair and store it locally
    const localKeypair = await generateBackupableKeypair();
    const publicKeyBase64 = await exportPublicKey(localKeypair.publicKey);
    mockIndexedDBStore = localKeypair;

    // Create a different server backup (with wrong password)
    const serverKeypair = await generateBackupableKeypair();
    const serverPublicKeyBase64 = await exportPublicKey(serverKeypair.publicKey);
    const serverBackup = await backupPrivateKey(serverKeypair.privateKey, password);

    // But set the server response to have the SAME public key as local (matching identity)
    mockApiClient.getKeysResponse = {
        public_key: publicKeyBase64, // Same as local
        wrapped_private_key: serverBackup.wrappedKey,
        key_salt: serverBackup.salt,
        key_iv: serverBackup.iv,
    };

    // Make server restore fail (wrong password)
    let restoreAttempted = false;
    const failingGetKeys = async () => {
        restoreAttempted = true;
        throw new Error('Cannot decrypt with supplied password');
    };

    let updateKeysCalled = false;
    const trackingUpdateKeys = async (data) => {
        updateKeysCalled = true;
    };

    // Call recovery
    const result = await recoverEncryptionAfterPasswordReset(newPassword, {
        getKeys: mockGetKeys, // This returns the setup above
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: trackingUpdateKeys,
    });

    // Manually trigger the restore failure by modifying the backup
    mockApiClient.getKeysResponse = {
        public_key: publicKeyBase64,
        wrapped_private_key: 'invalid_backup_data',
        key_salt: 'invalid_salt',
        key_iv: 'invalid_iv',
    };

    const result2 = await recoverEncryptionAfterPasswordReset(newPassword, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: trackingUpdateKeys,
    });

    assert.strictEqual(result2.status, 'preserved', 'should preserve matching extractable local key');
    assert.strictEqual(result2.localStored, true, 'local key should remain stored');
});

test('return regeneration-required when server backup fails and no matching local key', async (t) => {
    const password = 'testpass123';

    // Empty local storage
    mockIndexedDBStore = null;

    // Set up server with unrecoverable backup
    mockApiClient.getKeysResponse = {
        public_key: 'some_public_key_base64',
        wrapped_private_key: 'invalid_wrapped_key',
        key_salt: 'invalid_salt',
        key_iv: 'invalid_iv',
    };

    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'regeneration-required', 'should require explicit regeneration');
    assert.strictEqual(result.localStored, false, 'no local keys should be present');
    assert.strictEqual(result.partial, false, 'should not be partial');
});

test('return failure on auth error during server restore', async (t) => {
    const password = 'testpass123';
    mockIndexedDBStore = null;

    // Make getKeys throw auth error
    mockApiClient.getKeysError = new MockApiError('Unauthorized', 401);

    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'failure', 'should fail on auth error');
    assert.strictEqual(result.localStored, false, 'local keys should not be stored');
});

test('return regeneration-required when local key is non-extractable', async (t) => {
    const password = 'testpass123';

    // Create a non-extractable key simulation
    const keypair = await generateBackupableKeypair();
    const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
    const backup = await backupPrivateKey(keypair.privateKey, password);

    // Restore to get non-extractable key
    const restoredPrivateKey = await restorePrivateKey(
        backup.wrappedKey,
        backup.salt,
        backup.iv,
        password
    );

    // Store the non-extractable key
    mockIndexedDBStore = {
        publicKey: keypair.publicKey,
        privateKey: restoredPrivateKey, // This is non-extractable
    };

    // Create a mock getKeys that returns server backup with wrong password data
    const mockGetKeysForNonExtractable = async () => {
        return {
            public_key: publicKeyBase64,
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        };
    };

    // Call with wrong password so restore fails
    const result = await recoverEncryptionAfterPasswordReset('wrongpass', {
        getKeys: mockGetKeysForNonExtractable,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    // Should require regeneration because local key is non-extractable and can't be rewrapped
    assert.strictEqual(result.status, 'regeneration-required', 'should require regeneration for non-extractable key');
});

test('return partial success when storage fails after server restore', async (t) => {
    const password = 'testpass123';
    mockIndexedDBStore = null;

    const keypair = await generateBackupableKeypair();
    const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
    const backup = await backupPrivateKey(keypair.privateKey, password);

    // Create a mock getKeys that returns valid server backup
    const mockGetKeysForStorage = async () => {
        return {
            public_key: publicKeyBase64,
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        };
    };

    // Make storage fail
    const failingStore = async () => {
        throw new Error('Storage failure');
    };

    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeysForStorage,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: failingStore,
    });

    assert.strictEqual(result.status, 'restored', 'should still report as restored');
    assert.strictEqual(result.localStored, false, 'should not be stored locally');
    assert.strictEqual(result.partial, true, 'should mark as partial success');
});

test('regenerate keys: generate, upload to server, then store locally', async (t) => {
    const newPassword = 'newpass123';
    mockIndexedDBStore = null;

    let rotateKeysCalled = false;
    const trackingRotateKeys = async (data) => {
        rotateKeysCalled = true;
        assert(data.public_key, 'should have public key');
        assert(data.wrapped_private_key, 'should have wrapped private key');
        assert.strictEqual(data.current_password, newPassword, 'should send the password as current_password');
        assert.strictEqual(data.previous_public_key, PREVIOUS_BACKUP.public_key);
        assert.strictEqual(data.previous_wrapped_private_key, PREVIOUS_BACKUP.wrapped_private_key);
    };

    const result = await regenerateEncryptionKeysAfterReset(newPassword, {
        previousBackup: PREVIOUS_BACKUP,
        rotateKeys: trackingRotateKeys,
        generateBackupableKeypair: generateBackupableKeypair,
        exportPublicKey: exportPublicKey,
        backupPrivateKey: backupPrivateKey,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'rekey-pending', 'should report rekey-pending');
    assert.strictEqual(result.localStored, true, 'should store locally');
    assert.strictEqual(result.partial, false, 'should not be partial');
    assert(rotateKeysCalled, 'should call rotate on server');
    assert(mockIndexedDBStore, 'should have stored new keypair');
});

test('regenerate keys: without the previous backup, fail and send nothing', async (t) => {
    const oldKeypair = await generateBackupableKeypair();
    mockIndexedDBStore = oldKeypair;

    let sent = false;
    const result = await regenerateEncryptionKeysAfterReset('newpass123', {
        rotateKeys: async () => { sent = true; },
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'failure');
    assert.strictEqual(sent, false, 'must not call the server');
    assert.strictEqual(mockIndexedDBStore, oldKeypair, 'local key must be unchanged');
});

test('regenerate keys: a 409 from the server leaves local keys unchanged', async (t) => {
    const oldKeypair = await generateBackupableKeypair();
    mockIndexedDBStore = oldKeypair;

    const result = await regenerateEncryptionKeysAfterReset('newpass123', {
        previousBackup: PREVIOUS_BACKUP,
        rotateKeys: async () => {
            throw new MockApiError('key_backup_changed', 409, { error: 'key_backup_changed' });
        },
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'backup-changed');
    assert.strictEqual(result.message, 'Key backup changed; local keys unchanged');
    assert.strictEqual(mockIndexedDBStore, oldKeypair);
});

test('regenerate keys: return failure if server rotation fails, preserving old keys', async (t) => {
    const newPassword = 'newpass123';

    // Store old keypair
    const oldKeypair = await generateBackupableKeypair();
    mockIndexedDBStore = oldKeypair;

    // Make server rotation fail
    const failingRotateKeys = async () => {
        throw new MockApiError('Server error', 500);
    };

    const result = await regenerateEncryptionKeysAfterReset(newPassword, {
        previousBackup: PREVIOUS_BACKUP,
        rotateKeys: failingRotateKeys,
        generateBackupableKeypair: generateBackupableKeypair,
        exportPublicKey: exportPublicKey,
        backupPrivateKey: backupPrivateKey,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'failure', 'should fail');
    assert.strictEqual(result.localStored, true, 'should preserve old keys');
    assert.strictEqual(mockIndexedDBStore, oldKeypair, 'old keypair should be unchanged');
});

test('regenerate keys: return partial success if storage fails after server rotation', async (t) => {
    const newPassword = 'newpass123';
    mockIndexedDBStore = null;

    const failingStore = async () => {
        throw new Error('Storage failure');
    };

    const result = await regenerateEncryptionKeysAfterReset(newPassword, {
        previousBackup: PREVIOUS_BACKUP,
        rotateKeys: mockRotateKeys,
        generateBackupableKeypair: generateBackupableKeypair,
        exportPublicKey: exportPublicKey,
        backupPrivateKey: backupPrivateKey,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: failingStore,
    });

    assert.strictEqual(result.status, 'rekey-pending', 'should report rekey-pending');
    assert.strictEqual(result.localStored, false, 'should not be stored locally');
    assert.strictEqual(result.partial, true, 'should mark as partial success');
});

test('recovery: distinguish other-account local key from matching key', async (t) => {
    const password = 'testpass123';

    // Create two different keypairs
    const localKeypair = await generateBackupableKeypair();
    const otherKeypair = await generateBackupableKeypair();

    // Store local keypair
    mockIndexedDBStore = localKeypair;

    // Set up server with OTHER public key
    const otherPublicKeyBase64 = await exportPublicKey(otherKeypair.publicKey);
    const otherBackup = await backupPrivateKey(otherKeypair.privateKey, password);

    // Create a custom getKeys that returns server data with other account's public key
    const failingGetKeys = async () => {
        return {
            public_key: otherPublicKeyBase64, // Different from local
            wrapped_private_key: otherBackup.wrappedKey,
            key_salt: otherBackup.salt,
            key_iv: otherBackup.iv,
        };
    };

    // Try with wrong password so restore fails and we fall back to local key check
    const result = await recoverEncryptionAfterPasswordReset('wrong_password', {
        getKeys: failingGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'regeneration-required', 'should require regeneration for other-account key');
});

test('recovery: other-account local key is replaced when server backup decrypts', async (t) => {
    const password = 'testpass123';
    const otherLocal = await generateBackupableKeypair();
    mockIndexedDBStore = otherLocal;

    const serverKeypair = await generateBackupableKeypair();
    const serverBackup = await backupPrivateKey(serverKeypair.privateKey, password);
    const serverPub = await exportPublicKey(serverKeypair.publicKey);

    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: async () => ({
            public_key: serverPub,
            wrapped_private_key: serverBackup.wrappedKey,
            key_salt: serverBackup.salt,
            key_iv: serverBackup.iv,
        }),
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'restored');
    assert.notStrictEqual(mockIndexedDBStore, otherLocal);
    assert.strictEqual(await exportPublicKey(mockIndexedDBStore.publicKey), serverPub);
});

test('recovery: preserved rewrap sends a backup that decrypts with the new password', async (t) => {
    const newPassword = 'newpass456';
    const local = await generateBackupableKeypair();
    mockIndexedDBStore = local;
    const oldBackup = await backupPrivateKey(local.privateKey, 'oldpass123');
    let sent = null;

    const result = await recoverEncryptionAfterPasswordReset(newPassword, {
        getKeys: async () => ({
            public_key: await exportPublicKey(local.publicKey),
            wrapped_private_key: oldBackup.wrappedKey,
            key_salt: oldBackup.salt,
            key_iv: oldBackup.iv,
        }),
        updateKeys: async (d) => { sent = d; },
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'preserved');
    assert.strictEqual(mockIndexedDBStore, local);
    await restorePrivateKey(sent.wrapped_private_key, sent.key_salt, sent.key_iv, newPassword);
});

test('recovery: decryptable but identity-mismatched server backup falls back to matching local key', async (t) => {
    const password = 'resetpass123';
    const localKeypair = await generateBackupableKeypair();
    const localPublicBase64 = await exportPublicKey(localKeypair.publicKey);
    mockIndexedDBStore = localKeypair;

    // Server record: public key A, but the wrapped private key is an unrelated key B
    const otherKeypair = await generateBackupableKeypair();
    const otherBackup = await backupPrivateKey(otherKeypair.privateKey, password);
    mockApiClient.getKeysError = null;
    mockApiClient.getKeysResponse = {
        public_key: localPublicBase64,
        wrapped_private_key: otherBackup.wrappedKey,
        key_salt: otherBackup.salt,
        key_iv: otherBackup.iv,
    };

    let updated = null;
    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: async (data) => { updated = data; },
    });

    assert.strictEqual(result.status, 'preserved');
    assert.strictEqual(result.localStored, true);
    assert.ok(updated, 'updateKeys should rewrap the verified local key');
    assert.strictEqual(mockIndexedDBStore, localKeypair, 'local pair must be untouched');
});

test('recovery: decryptable but identity-mismatched server backup with no local key requires regeneration', async (t) => {
    const password = 'resetpass123';
    mockIndexedDBStore = null;

    const serverKeypair = await generateBackupableKeypair();
    const otherKeypair = await generateBackupableKeypair();
    const otherBackup = await backupPrivateKey(otherKeypair.privateKey, password);
    mockApiClient.getKeysError = null;
    mockApiClient.getKeysResponse = {
        public_key: await exportPublicKey(serverKeypair.publicKey),
        wrapped_private_key: otherBackup.wrappedKey,
        key_salt: otherBackup.salt,
        key_iv: otherBackup.iv,
    };

    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: async () => { throw new Error('must not be called'); },
    });

    assert.strictEqual(result.status, 'regeneration-required');
    assert.strictEqual(result.localStored, false);
    assert.strictEqual(mockIndexedDBStore, null);
});

test('recovery: the preserved rewrap names the password and the backup it replaces', async (t) => {
    const password = 'testpass123';

    const localKeypair = await generateBackupableKeypair();
    mockIndexedDBStore = localKeypair;
    const publicKeyBase64 = await exportPublicKey(localKeypair.publicKey);

    // The server backup has the local key's identity but cannot be decrypted.
    mockApiClient = {
        getKeysResponse: {
            public_key: publicKeyBase64,
            wrapped_private_key: 'invalid_backup_data',
            key_salt: 'invalid_salt',
            key_iv: 'invalid_iv',
        },
        getKeysError: null,
    };

    let sent = null;
    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: async (data) => { sent = data; },
    });

    assert.strictEqual(result.status, 'preserved');
    assert.strictEqual(sent.current_password, password);
    assert.strictEqual(sent.previous_wrapped_private_key, 'invalid_backup_data');
    assert.strictEqual(sent.public_key, undefined, 'the public key is never sent');
});

test('recovery: a refused rewrap (stale backup) reports failure and keeps local keys', async (t) => {
    const password = 'testpass123';

    const localKeypair = await generateBackupableKeypair();
    mockIndexedDBStore = localKeypair;
    const publicKeyBase64 = await exportPublicKey(localKeypair.publicKey);

    mockApiClient = {
        getKeysResponse: {
            public_key: publicKeyBase64,
            wrapped_private_key: 'invalid_backup_data',
            key_salt: 'invalid_salt',
            key_iv: 'invalid_iv',
        },
        getKeysError: null,
    };

    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: async () => { throw new MockApiError('key_backup_changed', 409, { error: 'key_backup_changed' }); },
    });

    assert.strictEqual(result.status, 'failure');
    assert.strictEqual(result.message, 'Key backup changed; local keys unchanged');
    assert.strictEqual(mockIndexedDBStore, localKeypair);
});

test('recovery keeps status failure and adds serverMessage when the rewrap is refused by the password check', async () => {
    const password = 'oldpass123';
    const localKeypair = await generateBackupableKeypair();
    mockIndexedDBStore = localKeypair;
    mockApiClient.getKeysResponse = {
        public_key: await exportPublicKey(localKeypair.publicKey),
        wrapped_private_key: 'invalid_backup_data',
        key_salt: 'invalid_salt',
        key_iv: 'invalid_iv',
    };
    const message = 'Too many incorrect passwords. Wait 15 minutes and try again.';
    const result = await recoverEncryptionAfterPasswordReset(password, {
        getKeys: mockGetKeys,
        userId: TEST_USER_ID,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
        updateKeys: async () => {
            throw new ApiError('password_attempts_exceeded', 429, { error: 'password_attempts_exceeded', message });
        },
    });
    assert.strictEqual(result.status, 'failure');
    assert.strictEqual(result.serverMessage, message);
});
