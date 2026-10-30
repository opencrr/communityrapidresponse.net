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
