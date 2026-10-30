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

// Mock API client
class MockApiError extends Error {
    constructor(message, status) {
        super(message);
        this.status = status;
    }
}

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

// Create recovery functions with injectable dependencies
async function recoverEncryptionAfterPasswordReset(password, deps = {}) {
    const getKeys = deps.getKeys || mockGetKeys;
    const updateKeys = deps.updateKeys || mockUpdateKeys;
    const loadFromIndexedDB = deps.loadFromIndexedDB || mockLoadFromIndexedDB;
    const storeInIndexedDB = deps.storeInIndexedDB || mockStoreInIndexedDB;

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
        localKeypair = await loadFromIndexedDB();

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
                return {
                    status: 'failure',
                    message: 'Restored keypair does not match server public key',
                    localStored: false,
                    partial: false
                };
            }

            // Store the restored keys (replace any local key)
            try {
                await storeInIndexedDB({ publicKey, privateKey });
                return {
                    status: 'restored',
                    message: 'Server backup restored to local',
                    localStored: true,
                    partial: false
                };
            } catch (storageErr) {
                return {
                    status: 'restored',
                    message: 'Server backup decrypted but local storage failed. Server backup is authoritative.',
                    localStored: false,
                    partial: true
                };
            }
        } catch (restoreErr) {
            // Check if error is transient (auth/network)
            if (restoreErr instanceof MockApiError && (restoreErr.status === 401 || restoreErr.status === 403)) {
                return {
                    status: 'failure',
                    message: 'Authentication failed; local keys unchanged',
                    localStored: false,
                    partial: false
                };
            }
            if (restoreErr instanceof MockApiError && restoreErr.status === 0) {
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
                });

                // Local storage update is not needed; key already exists
                return {
                    status: 'preserved',
                    message: 'Local extractable key matches server identity and has been rewrapped.',
                    localStored: true,
                    partial: false
                };
            } catch (rewrapErr) {
                // Check if error is transient (auth/network)
                if (rewrapErr instanceof MockApiError && (rewrapErr.status === 401 || rewrapErr.status === 403)) {
                    return {
                        status: 'failure',
                        message: 'Authentication failed; local keys unchanged',
                        localStored: true,
                        partial: false
                    };
                }
                if (rewrapErr instanceof MockApiError && rewrapErr.status === 0) {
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
        return {
            status: 'failure',
            message: 'Recovery failed; local keys unchanged',
            localStored: false,
            partial: false
        };
    }
}

async function regenerateEncryptionKeysAfterReset(newPassword, deps = {}) {
    const rotateKeys = deps.rotateKeys || mockRotateKeys;
    const generateBackupableKeypairFunc = deps.generateBackupableKeypair || generateBackupableKeypair;
    const exportPublicKeyFunc = deps.exportPublicKey || exportPublicKey;
    const backupPrivateKeyFunc = deps.backupPrivateKey || backupPrivateKey;
    const loadFromIndexedDB = deps.loadFromIndexedDB || mockLoadFromIndexedDB;
    const storeInIndexedDB = deps.storeInIndexedDB || mockStoreInIndexedDB;

    let oldKeypair = null;

    try {
        // Save the old keypair in case we need to recover
        oldKeypair = await loadFromIndexedDB();

        const keypair = await generateBackupableKeypairFunc();
        const publicKeyBase64 = await exportPublicKeyFunc(keypair.publicKey);
        const backup = await backupPrivateKeyFunc(keypair.privateKey, newPassword);

        // Upload new keypair to server first
        try {
            await rotateKeys({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });
        } catch (err) {
            // Check if error is transient
            if (err instanceof MockApiError && (err.status === 401 || err.status === 403)) {
                return {
                    status: 'failure',
                    message: 'Authentication failed; local keys unchanged',
                    localStored: !!oldKeypair,
                    partial: false
                };
            }
            if (err instanceof MockApiError && err.status === 0) {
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
            await storeInIndexedDB(keypair);
            return {
                status: 'rekey-pending',
                message: 'New keypair generated, stored locally, and uploaded to server. Re-keying of shared secrets pending.',
                localStored: true,
                partial: false
            };
        } catch (storageErr) {
            return {
                status: 'rekey-pending',
                message: 'New keypair uploaded to server but local update failed. Server will be authoritative until local recovery.',
                localStored: false,
                partial: true
            };
        }
    } catch (err) {
        return {
            status: 'failure',
            message: 'Key generation failed',
            localStored: !!oldKeypair,
            partial: false
        };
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

// Verify account key identity - same as in index.js
async function verifyAccountKeyIdentity(localPublicKey, localPrivateKey, serverPublicKeyBase64) {
    try {
        // First verify the public keys match
        const localPublicKeyBase64 = await exportPublicKey(localPublicKey);
        if (localPublicKeyBase64 !== serverPublicKeyBase64) {
            return false;
        }

        // Cryptographically verify that the private key is the matching half
        const testMessage = new TextEncoder().encode('identity-verification-test');
        const encrypted = await crypto.subtle.encrypt('RSA-OAEP', localPublicKey, testMessage);
        const decrypted = await crypto.subtle.decrypt('RSA-OAEP', localPrivateKey, encrypted);
        const decryptedText = new TextDecoder().decode(decrypted);
        return decryptedText === 'identity-verification-test';
    } catch {
        return false;
    }
}

// Check if a CryptoKey is extractable
async function isKeyExtractable(key) {
    try {
        await crypto.subtle.exportKey('jwk', key);
        return true;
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
    };

    const result = await regenerateEncryptionKeysAfterReset(newPassword, {
        rotateKeys: trackingRotateKeys,
        generateBackupableKeypair: generateBackupableKeypair,
        exportPublicKey: exportPublicKey,
        backupPrivateKey: backupPrivateKey,
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'rekey-pending', 'should report rekey-pending');
    assert.strictEqual(result.localStored, true, 'should store locally');
    assert.strictEqual(result.partial, false, 'should not be partial');
    assert(rotateKeysCalled, 'should call rotate on server');
    assert(mockIndexedDBStore, 'should have stored new keypair');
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
        rotateKeys: failingRotateKeys,
        generateBackupableKeypair: generateBackupableKeypair,
        exportPublicKey: exportPublicKey,
        backupPrivateKey: backupPrivateKey,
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
        rotateKeys: mockRotateKeys,
        generateBackupableKeypair: generateBackupableKeypair,
        exportPublicKey: exportPublicKey,
        backupPrivateKey: backupPrivateKey,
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
        loadFromIndexedDB: mockLoadFromIndexedDB,
        storeInIndexedDB: mockStoreInIndexedDB,
    });

    assert.strictEqual(result.status, 'regeneration-required', 'should require regeneration for other-account key');
});
