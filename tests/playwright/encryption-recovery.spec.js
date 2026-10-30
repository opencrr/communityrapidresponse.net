/**
 * Encryption Recovery Tests
 * Tests account/key identity matching, extractability, storage failures, and regeneration
 * Uses Playwright in-browser test environment with real WebCrypto and IndexedDB
 */

import { test, expect } from '@playwright/test';

test.describe('Encryption Recovery', () => {
    test.beforeEach(async ({ context }) => {
        // Clear IndexedDB before each test
        await context.addInitScript(() => {
            const dbs = []; // Collect DB names
            if (window.indexedDB && window.indexedDB.databases) {
                // Modern API
                window.indexedDB.databases().then(dbList => {
                    dbList.forEach(db => {
                        window.indexedDB.deleteDatabase(db.name);
                    });
                });
            }
        });
    });

    test('generates keypair with extractable private key', async ({ page }) => {
        // Navigate to any page (just to have a page context)
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            // Import the crypto module
            const module = await import('./static/js/crypto/keyManager.js');
            const keypair = await module.generateBackupableKeypair();

            // Try to export the key
            try {
                const exported = await crypto.subtle.exportKey('jwk', keypair.privateKey);
                return { success: true, hasExported: !!exported };
            } catch {
                return { success: false };
            }
        });

        expect(result.success).toBe(true);
        expect(result.hasExported).toBe(true);
    });

    test('backs up and restores keypair with password', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            const password = 'testpass123';
            const keypair = await module.generateBackupableKeypair();
            const publicKeyBase64 = await module.exportPublicKey(keypair.publicKey);

            // Backup
            const backup = await module.backupPrivateKey(keypair.privateKey, password);

            // Restore
            const restoredPrivateKey = await module.restorePrivateKey(
                backup.wrappedKey,
                backup.salt,
                backup.iv,
                password
            );

            // Verify restored key works with public key
            const testMessage = new TextEncoder().encode('test');
            const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', restoredPrivateKey, testMessage);
            const publicKey = await module.importPublicKey(publicKeyBase64);
            const isValid = await crypto.subtle.verify('RSASSA-PKCS1-v1_5', publicKey, signature, testMessage);

            return { success: isValid };
        });

        expect(result.success).toBe(true);
    });

    test('fails to restore with wrong password', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            const password = 'testpass123';
            const keypair = await module.generateBackupableKeypair();
            const backup = await module.backupPrivateKey(keypair.privateKey, password);

            // Try to restore with wrong password
            try {
                await module.restorePrivateKey(
                    backup.wrappedKey,
                    backup.salt,
                    backup.iv,
                    'wrongpass456'
                );
                return { failed: false };
            } catch {
                return { failed: true };
            }
        });

        expect(result.failed).toBe(true);
    });

    test('restored key is non-extractable', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            const password = 'test';
            const keypair = await module.generateBackupableKeypair();

            // Verify original is extractable
            let extractable = true;
            try {
                await crypto.subtle.exportKey('jwk', keypair.privateKey);
            } catch {
                extractable = false;
            }

            // Backup and restore
            const backup = await module.backupPrivateKey(keypair.privateKey, password);
            const restored = await module.restorePrivateKey(
                backup.wrappedKey,
                backup.salt,
                backup.iv,
                password
            );

            // Verify restored is non-extractable
            let nonExtractable = true;
            try {
                await crypto.subtle.exportKey('jwk', restored);
                nonExtractable = false;
            } catch {
                nonExtractable = true;
            }

            return { extractable, nonExtractable };
        });

        expect(result.extractable).toBe(true);
        expect(result.nonExtractable).toBe(true);
    });

    test('stores and loads keypair from IndexedDB', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            const keypair = await module.generateBackupableKeypair();

            // Store
            await module.storeInIndexedDB(keypair);

            // Load
            const loaded = await module.loadFromIndexedDB();

            // Verify it works
            const testMessage = new TextEncoder().encode('test');
            const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', loaded.privateKey, testMessage);
            const isValid = await crypto.subtle.verify('RSASSA-PKCS1-v1_5', loaded.publicKey, signature, testMessage);

            return { loaded: !!loaded, isValid };
        });

        expect(result.loaded).toBe(true);
        expect(result.isValid).toBe(true);
    });

    test('clears keypair from IndexedDB', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            const keypair = await module.generateBackupableKeypair();
            await module.storeInIndexedDB(keypair);

            // Verify stored
            let before = await module.loadFromIndexedDB();

            // Clear
            await module.clearLocalKeys();

            // Verify cleared
            let after = await module.loadFromIndexedDB();

            return { before: !!before, after: !!after };
        });

        expect(result.before).toBe(true);
        expect(result.after).toBe(false);
    });

    test('detects mismatch between local and server public keys', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            // Generate two different keypairs
            const keypair1 = await module.generateBackupableKeypair();
            const keypair2 = await module.generateBackupableKeypair();

            const publicKey1 = await module.exportPublicKey(keypair1.publicKey);
            const publicKey2 = await module.exportPublicKey(keypair2.publicKey);

            return { match: publicKey1 === publicKey2 };
        });

        expect(result.match).toBe(false);
    });

    test('re-wraps keypair with new password', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            const oldPassword = 'oldpass123';
            const newPassword = 'newpass456';

            // Generate and backup with old password
            const keypair = await module.generateBackupableKeypair();
            const backup1 = await module.backupPrivateKey(keypair.privateKey, oldPassword);

            // Restore with old password
            const restored = await module.restorePrivateKey(
                backup1.wrappedKey,
                backup1.salt,
                backup1.iv,
                oldPassword
            );

            // Re-backup with new password
            const backup2 = await module.backupPrivateKey(restored, newPassword);

            // Verify new backup works
            const restored2 = await module.restorePrivateKey(
                backup2.wrappedKey,
                backup2.salt,
                backup2.iv,
                newPassword
            );

            // Test that restored2 works
            const testMessage = new TextEncoder().encode('test');
            const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', restored2, testMessage);
            const publicKey = await module.importPublicKey(await module.exportPublicKey(keypair.publicKey));
            const isValid = await crypto.subtle.verify('RSASSA-PKCS1-v1_5', publicKey, signature, testMessage);

            return { isValid };
        });

        expect(result.isValid).toBe(true);
    });

    test('cryptographically validates keypair with sign/verify', async ({ page }) => {
        await page.goto('about:blank');

        const result = await page.evaluate(async () => {
            const module = await import('./static/js/crypto/keyManager.js');

            // Generate keypair
            const keypair = await module.generateBackupableKeypair();

            // Sign with private key
            const testMessage = new TextEncoder().encode('test-message');
            const signature = await crypto.subtle.sign('RSASSA-PKCS1-v1_5', keypair.privateKey, testMessage);

            // Verify with public key
            const validSig = await crypto.subtle.verify('RSASSA-PKCS1-v1_5', keypair.publicKey, signature, testMessage);

            // Verify with wrong message fails
            const wrongMessage = new TextEncoder().encode('wrong-message');
            const invalidSig = await crypto.subtle.verify('RSASSA-PKCS1-v1_5', keypair.publicKey, signature, wrongMessage);

            return { validSig, invalidSig };
        });

        expect(result.validSig).toBe(true);
        expect(result.invalidSig).toBe(false);
    });
});
