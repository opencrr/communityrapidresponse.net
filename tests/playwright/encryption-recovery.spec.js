/**
 * Profile "Encryption Key Recovery" action (after a password reset).
 *
 * NOT RUN by the authoring agent (no dev stack / browser in the worker environment) and
 * CI does not run tests/playwright (CI runs `npm test`, which covers the outcome mapping
 * in static/js/crypto/recoveryOutcome.test.js and the helper in recovery.test.js).
 * A human must run this against the dev stack (`just seed-fixtures`, app on :3000) before merge.
 *
 * The server key endpoints are mocked per test so each outcome is deterministic: the
 * server backup is built in Node with the real keyManager (wrapped under an "old"
 * password, as after a reset). Authentication itself is the real alice@test.com session.
 *
 * NOT covered here (needs email/TOTP infrastructure; verify manually): a real emailed
 * reset token, prior-session reset invalidation, MFA verify/setup login, and a second
 * eligible member completing the rekey (see encryption-key-pending.spec.js for that loop).
 */
import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';
import { generateBackupableKeypair, exportPublicKey, backupPrivateKey } from '../../static/js/crypto/keyManager.js';

const OLD_PASSWORD = 'OldPassword123456';
const NEW_PASSWORD = 'NewPassword123456';

async function serverBackup(password) {
    const keypair = await generateBackupableKeypair();
    const backup = await backupPrivateKey(keypair.privateKey, password);
    return {
        public_key: await exportPublicKey(keypair.publicKey),
        wrapped_private_key: backup.wrappedKey,
        key_salt: backup.salt,
        key_iv: backup.iv,
    };
}

async function mockKeys(page, backup) {
    const calls = { put: 0, rotate: 0 };
    await page.route('**/api/v1/encryption/keys', async (route) => {
        const method = route.request().method();
        if (method === 'GET') {
            await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(backup) });
        } else if (method === 'PUT') {
            calls.put += 1;
            await route.fulfill({ status: 200, contentType: 'application/json', body: '{}' });
        } else {
            await route.continue();
        }
    });
    return calls;
}

async function openRecovery(page) {
    await page.goto('/profile');
    await page.click('#show-recovery-form-btn');
}

async function fillAndSubmit(page, password, confirm = password) {
    await page.fill('#recovery-password', password);
    await page.fill('#recovery-password-confirm', confirm);
    await page.click('#recovery-btn');
}

async function readLocalPublicKey(page) {
    return page.evaluate(() => new Promise((resolve) => {
        const req = indexedDB.open('crr-crypto');
        req.onsuccess = () => {
            const get = req.result.transaction('keys', 'readonly').objectStore('keys').get('user-keypair');
            get.onsuccess = async () => {
                const kp = get.result;
                if (!kp) return resolve(null);
                const spki = await crypto.subtle.exportKey('spki', kp.publicKey);
                resolve(btoa(String.fromCharCode(...new Uint8Array(spki))));
            };
        };
    }));
}

test.describe('Encryption key recovery', () => {
    test('is unavailable before full authentication', async ({ page, request }) => {
        const keys = await request.get('/api/v1/encryption/keys');
        expect(keys.status()).toBe(401);
        await page.goto('/profile');
        await expect(page).toHaveURL(/\/login/);
        await expect(page.locator('#recovery-form')).toHaveCount(0);
    });

    test('reset completion page points users to Profile recovery', async ({ page }) => {
        await page.route('**/api/v1/auth/validate-reset-token?*', (route) =>
            route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ valid: true }) }));
        await page.route('**/api/v1/auth/reset-password', (route) =>
            route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true }) }));
        await page.goto('/reset-password?token=t');
        await page.fill('#new-password', NEW_PASSWORD);
        await page.fill('#confirm-password', NEW_PASSWORD);
        await page.click('button[type="submit"]');
        await expect(page.getByText('Encryption Key Recovery')).toBeVisible();
        await expect(page.getByText(/multi-factor authentication if prompted/)).toBeVisible();
    });

    test('fresh browser: restores the backup with the new password and clears fields', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await mockKeys(page, await serverBackup(NEW_PASSWORD));
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        await expect(page.locator('#recovery-result')).toContainText('restored to this browser');
        await expect(page.locator('#recovery-password')).toHaveValue('');
        await expect(page.locator('#recovery-password-confirm')).toHaveValue('');
        expect(await readLocalPublicKey(page)).not.toBeNull();
    });

    test('mismatched backup password entries are rejected before any request', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        let keyRequests = 0;
        await page.route('**/api/v1/encryption/keys', async (route) => { keyRequests += 1; await route.continue(); });
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD, `${NEW_PASSWORD}x`);
        await expect(page.locator('#recovery-error')).toContainText('do not match');
        expect(keyRequests).toBe(0);
    });

    test('existing matching local key is preserved and the backup is rewrapped', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/profile');
        // Local extractable key whose public half is what the server reports; the server
        // backup is still wrapped under the OLD password so the new password cannot open it.
        const localPublic = await page.evaluate(() => new Promise((resolve, reject) => {
            crypto.subtle.generateKey(
                { name: 'RSA-OAEP', modulusLength: 2048, publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256' },
                true, ['encrypt', 'decrypt', 'wrapKey', 'unwrapKey']
            ).then(async (kp) => {
                const open = indexedDB.open('crr-crypto');
                open.onsuccess = () => {
                    const store = open.result.transaction('keys', 'readwrite').objectStore('keys');
                    store.put({ id: 'user-keypair', publicKey: kp.publicKey, privateKey: kp.privateKey });
                };
                const spki = await crypto.subtle.exportKey('spki', kp.publicKey);
                resolve(btoa(String.fromCharCode(...new Uint8Array(spki))));
            }, reject);
        }));
        const backup = await serverBackup(OLD_PASSWORD);
        const calls = await mockKeys(page, { ...backup, public_key: localPublic });
        await page.reload();
        await page.click('#show-recovery-form-btn');
        await fillAndSubmit(page, NEW_PASSWORD);
        await expect(page.locator('#recovery-result')).toContainText('local key was kept');
        expect(calls.put).toBe(1);
        expect(await readLocalPublicKey(page)).toBe(localPublic);
    });

    test('no usable key: cancelling regeneration changes nothing and allows retry', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        const calls = await mockKeys(page, await serverBackup(OLD_PASSWORD));
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        const dialog = page.getByRole('dialog');
        await expect(dialog).toContainText('not guaranteed');
        await expect(dialog).toContainText('check that the password is correct');
        await dialog.getByRole('button', { name: 'Cancel' }).click();
        await expect(page.locator('#recovery-result')).toContainText('Nothing was changed');
        expect(calls.rotate).toBe(0);
        await expect(page.locator('#recovery-password')).toHaveValue('');
        await expect(page.locator('#recovery-btn')).toBeEnabled();
    });

    test('failed rotation keeps local keys, reports an error, and permits retry', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await mockKeys(page, await serverBackup(OLD_PASSWORD));
        await page.route('**/api/v1/encryption/keys/rotate', (route) =>
            route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: 'boom' }) }));
        await openRecovery(page);
        const before = await readLocalPublicKey(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        await page.getByRole('dialog').getByRole('button', { name: 'Generate New Keys' }).click();
        await expect(page.locator('#recovery-error')).toContainText('did not complete');
        expect(await readLocalPublicKey(page)).toBe(before);
        await expect(page.locator('#recovery-status')).toBeHidden();
        await expect(page.locator('#recovery-btn')).toBeEnabled();
    });

    test('accepted regeneration shows pending status that survives reload and can be dismissed', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await mockKeys(page, await serverBackup(OLD_PASSWORD));
        await page.route('**/api/v1/encryption/keys/rotate', (route) =>
            route.fulfill({ status: 200, contentType: 'application/json', body: '{}' }));
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        await page.getByRole('dialog').getByRole('button', { name: 'Generate New Keys' }).click();
        await expect(page.locator('#recovery-result')).toContainText('unavailable until another eligible member');
        await expect(page.locator('#recovery-status')).toContainText('Encrypted links pending');
        await page.reload();
        await expect(page.locator('#recovery-status')).toContainText('Encrypted links pending');
        await page.click('#dismiss-recovery-status-btn');
        await expect(page.locator('#recovery-status')).toBeHidden();
    });
});
