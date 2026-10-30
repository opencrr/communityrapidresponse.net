/**
 * Tests for encryption recovery after password reset
 * Tests account/key identity matching, extractability, storage failures, and explicit regeneration
 */

import {
    recoverEncryptionAfterPasswordReset,
    regenerateEncryptionKeysAfterReset,
} from './index.js';

import {
    generateBackupableKeypair,
    storeInIndexedDB,
    loadFromIndexedDB,
    clearLocalKeys,
    exportPublicKey,
    restorePrivateKey,
    backupPrivateKey,
    importPublicKey,
} from './keyManager.js';

import * as encryptionAPI from '../api/encryption.js';

// Mock the encryption API
const mockEncryptionAPI = {
    getKeys: async () => null,
    updateKeys: async () => ({}),
    rotateKeys: async () => ({}),
};

// Helper to restore mocks between tests
function setupMocks() {
    Object.assign(encryptionAPI, mockEncryptionAPI);
}

describe('Encryption Recovery After Password Reset', () => {
    beforeEach(async () => {
        await clearLocalKeys();
        setupMocks();
    });

    afterEach(async () => {
        await clearLocalKeys();
    });

    describe('recoverEncryptionAfterPasswordReset', () => {
        test('restores from server backup when no local key exists', async () => {
            const password = 'testpass123';
            const keypair = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
            const backup = await backupPrivateKey(keypair.privateKey, password);

            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            const result = await recoverEncryptionAfterPasswordReset(password);

            expect(result.status).toBe('restored');
            const recovered = await loadFromIndexedDB();
            expect(recovered).not.toBeNull();
            expect(recovered.publicKey).not.toBeNull();
            expect(recovered.privateKey).not.toBeNull();
        });

        test('preserves matching extractable local key', async () => {
            const password = 'testpass123';
            const newPassword = 'newpass456';

            // Setup: generate and store initial keypair
            const keypair = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
            await storeInIndexedDB(keypair);

            // Mock server backup with same public key
            const backup = await backupPrivateKey(keypair.privateKey, password);
            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            let updateKeysCalled = false;
            encryptionAPI.updateKeys = async (data) => {
                updateKeysCalled = true;
                return {};
            };

            const result = await recoverEncryptionAfterPasswordReset(newPassword);

            expect(result.status).toBe('preserved');
            expect(updateKeysCalled).toBe(true);

            // Verify local keys still exist
            const recovered = await loadFromIndexedDB();
            expect(recovered).not.toBeNull();
        });

        test('requires regeneration for non-matching local key', async () => {
            const password = 'testpass123';

            // Setup: generate and store initial keypair
            const keypair1 = await generateBackupableKeypair();
            await storeInIndexedDB(keypair1);

            // Mock server backup with different public key
            const keypair2 = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair2.publicKey);
            const backup = await backupPrivateKey(keypair2.privateKey, password);

            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            const result = await recoverEncryptionAfterPasswordReset(password);

            expect(result.status).toBe('regeneration-required');
            expect(result.message).toContain('account identity does not match');
        });

        test('requires regeneration for non-extractable local key', async () => {
            const password = 'testpass123';

            // Mock a non-extractable local key by storing a restored key
            const keypair = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
            const backup = await backupPrivateKey(keypair.privateKey, password);

            // Restore creates non-extractable key
            const restoredPrivateKey = await restorePrivateKey(
                backup.wrappedKey,
                backup.salt,
                backup.iv,
                password
            );
            const publicKey = await importPublicKey(publicKeyBase64);

            await storeInIndexedDB({
                publicKey,
                privateKey: restoredPrivateKey,
            });

            // Mock server backup with matching public key
            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            const result = await recoverEncryptionAfterPasswordReset(password);

            expect(result.status).toBe('regeneration-required');
            expect(result.message).toContain('non-extractable');
        });

        test('leaves local keys intact on password mismatch', async () => {
            const correctPassword = 'testpass123';
            const wrongPassword = 'wrongpass456';

            // Setup: generate and store initial keypair
            const keypair = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
            const backup = await backupPrivateKey(keypair.privateKey, correctPassword);
            await storeInIndexedDB(keypair);

            // Mock server backup with correct password
            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            // Attempt recovery with wrong password
            const result = await recoverEncryptionAfterPasswordReset(wrongPassword);

            expect(result.status).toBe('failure');

            // Verify local keys unchanged
            const original = await loadFromIndexedDB();
            expect(original).not.toBeNull();
        });

        test('handles server update failure while preserving local keys', async () => {
            const password = 'testpass123';

            // Setup: generate and store initial keypair
            const keypair = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
            const backup = await backupPrivateKey(keypair.privateKey, password);
            await storeInIndexedDB(keypair);

            // Mock server backup
            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            // Mock server update to fail with auth error
            encryptionAPI.updateKeys = async () => {
                const err = new Error('Unauthorized');
                err.status = 401;
                throw err;
            };

            const result = await recoverEncryptionAfterPasswordReset(password);

            expect(result.status).toBe('failure');
            expect(result.message).toContain('Authentication failed');

            // Verify local keys still exist
            const localKey = await loadFromIndexedDB();
            expect(localKey).not.toBeNull();
        });

        test('handles local storage failure post-server-success as partial success', async () => {
            const password = 'testpass123';

            // Setup: generate and store initial keypair
            const keypair = await generateBackupableKeypair();
            const publicKeyBase64 = await exportPublicKey(keypair.publicKey);
            const backup = await backupPrivateKey(keypair.privateKey, password);
            await storeInIndexedDB(keypair);

            // Mock server backup
            encryptionAPI.getKeys = async () => ({
                public_key: publicKeyBase64,
                wrapped_private_key: backup.wrappedKey,
                key_salt: backup.salt,
                key_iv: backup.iv,
            });

            // Mock successful server update
            let updateKeysCalled = false;
            encryptionAPI.updateKeys = async () => {
                updateKeysCalled = true;
                return {};
            };

            // Mock local storage failure (simulate IndexedDB write failure)
            const originalStore = storeInIndexedDB;
            let callCount = 0;
            storeInIndexedDB = async (keypair) => {
                callCount++;
                if (callCount > 1) {
                    // First call succeeds (in recovery function), second would fail
                    throw new Error('IndexedDB write failed');
                }
                return originalStore(keypair);
            };

            const result = await recoverEncryptionAfterPasswordReset(password);

            expect(result.status).toBe('preserved');
            expect(result.message).toContain('local storage update failed');
            expect(result.message).toContain('Server backup is available');
            expect(updateKeysCalled).toBe(true);

            storeInIndexedDB = originalStore;
        });

        test('returns failure when no server backup exists', async () => {
            encryptionAPI.getKeys = async () => null;

            const result = await recoverEncryptionAfterPasswordReset('any-password');

            expect(result.status).toBe('failure');
            expect(result.message).toContain('No server backup');
        });
    });

    describe('regenerateEncryptionKeysAfterReset', () => {
        test('generates new keypair and rotates on server', async () => {
            const password = 'newpass456';

            let rotateCalled = false;
            let rotateData = null;
            encryptionAPI.rotateKeys = async (data) => {
                rotateCalled = true;
                rotateData = data;
                return {};
            };

            const result = await regenerateEncryptionKeysAfterReset(password);

            expect(result.status).toBe('rekey-pending');
            expect(rotateCalled).toBe(true);
            expect(rotateData.public_key).toBeDefined();
            expect(rotateData.wrapped_private_key).toBeDefined();

            // Verify new keys stored locally
            const stored = await loadFromIndexedDB();
            expect(stored).not.toBeNull();
        });

        test('leaves local keys unchanged if server rotation fails', async () => {
            const password = 'newpass456';

            // Mock initial local keys
            const initialKeypair = await generateBackupableKeypair();
            await storeInIndexedDB(initialKeypair);

            // Mock server rotation to fail
            encryptionAPI.rotateKeys = async () => {
                throw new Error('Server error');
            };

            const result = await regenerateEncryptionKeysAfterReset(password);

            expect(result.status).toBe('failure');
            expect(result.message).toContain('local keys unchanged');

            // Verify original local keys still exist
            const stored = await loadFromIndexedDB();
            expect(stored).not.toBeNull();
            expect(stored.publicKey).toEqual(initialKeypair.publicKey);
        });

        test('handles local storage failure post-server-rotation', async () => {
            const password = 'newpass456';

            let rotateCalled = false;
            encryptionAPI.rotateKeys = async () => {
                rotateCalled = true;
                return {};
            };

            // Mock clearLocalKeys to fail
            const originalClear = clearLocalKeys;
            clearLocalKeys = async () => {
                throw new Error('IndexedDB error');
            };

            const result = await regenerateEncryptionKeysAfterReset(password);

            // Note: the error happens during clear, so status reflects server acceptance but local update issue
            expect(result.status).toBe('rekey-pending');
            expect(result.message).toContain('local update failed');

            clearLocalKeys = originalClear;
            await clearLocalKeys();
        });
    });

    describe('WebCrypto Integration', () => {
        test('correctly identifies extractable vs non-extractable keys', async () => {
            // Extractable key
            const extractableKeypair = await generateBackupableKeypair();
            const password = 'test';
            const backup = await backupPrivateKey(extractableKeypair.privateKey, password);

            // Try to export the extractable key (should succeed)
            let exportSucceeded = false;
            try {
                await crypto.subtle.exportKey('jwk', extractableKeypair.privateKey);
                exportSucceeded = true;
            } catch {
                exportSucceeded = false;
            }
            expect(exportSucceeded).toBe(true);

            // Restore to non-extractable key
            const nonExtractableKey = await restorePrivateKey(
                backup.wrappedKey,
                backup.salt,
                backup.iv,
                password
            );

            // Try to export the non-extractable key (should fail)
            exportSucceeded = false;
            try {
                await crypto.subtle.exportKey('jwk', nonExtractableKey);
                exportSucceeded = true;
            } catch {
                exportSucceeded = false;
            }
            expect(exportSucceeded).toBe(false);
        });

        test('verifies public key identity matching', async () => {
            const password = 'test';

            // Generate keypair A
            const keypairA = await generateBackupableKeypair();
            const publicKeyBaselineA = await exportPublicKey(keypairA.publicKey);

            // Generate keypair B
            const keypairB = await generateBackupableKeypair();
            const publicKeyBaselineB = await exportPublicKey(keypairB.publicKey);

            // Restore keypair A from backup and export its public key
            const backupA = await backupPrivateKey(keypairA.privateKey, password);
            const restoredPrivateKeyA = await restorePrivateKey(
                backupA.wrappedKey,
                backupA.salt,
                backupA.iv,
                password
            );
            const publicKeyA = await importPublicKey(publicKeyBaselineA);
            const exportedA = await exportPublicKey(publicKeyA);

            // Verify A matches A
            expect(exportedA).toBe(publicKeyBaselineA);

            // Verify A doesn't match B
            expect(exportedA).not.toBe(publicKeyBaselineB);
        });
    });
});
