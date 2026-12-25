/**
 * Profile "Encryption Key Recovery" action (after a password reset).
 *
 * NOT RUN by the authoring agent (no dev stack / browser in the worker environment), and
 * CI does not run tests/playwright (CI runs `npm test`, which covers the outcome mapping
 * and pending-marker reconciliation in static/js/crypto/*.test.js). A human must run this
 * against the dev stack (`just seed-fixtures`, app on :3000) before merge.
 *
 * Authentication is the real alice@test.com session. Email is not needed: the reset
 * endpoints are mocked and the test drives the real reset page, then the real login page.
 * For the MFA paths the login/MFA endpoints are mocked to return the real full-session body
 * and Set-Cookie only at the final step, so the Profile action is reached through
 * login.js -> mfaVerify.js / mfaSetup.js exactly as a user would. The server key endpoints
 * are mocked per test so each outcome is deterministic: the server backup is built in Node
 * with the real keyManager (wrapped under an "old" password, as after a reset).
 *
 * Server-side session invalidation after a reset is backend behavior and is covered by
 * TestE2E_PasswordReset in tests/e2e_test.go; here we only assert the UI does not depend
 * on or alter it (the reset page never receives a session, and the old cookie is untouched).
 */
import { test, expect } from '@playwright/test';
import { generateBackupableKeypair, exportPublicKey, backupPrivateKey } from '../../static/js/crypto/keyManager.js';

const OLD_PASSWORD = 'OldPassword123456';
const NEW_PASSWORD = 'NewPassword123456';
const JSON_HEADERS = { 'content-type': 'application/json' };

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

/**
 * Real full-session login body plus its Set-Cookie headers, to replay from mocked endpoints.
 * Uses an isolated request context so the Set-Cookie never reaches the browser's cookie jar;
 * the page stays logged out until the staged UI flow replays the session itself.
 */
async function realSession(playwright) {
    const request = await playwright.request.newContext({ baseURL: 'http://localhost:3000' });
    try {
        return await loginForSession(request);
    } finally {
        await request.dispose();
    }
}

async function loginForSession(request) {
    const response = await request.post('/api/v1/auth/login', { data: { email: 'alice@test.com', password: 'password' } });
    const body = await response.json();
    const cookies = response.headersArray().filter((h) => h.name.toLowerCase() === 'set-cookie').map((h) => h.value);
    return { body, cookies };
}

function fullSessionResponse(session, extra = {}) {
    // Playwright joins repeated headers with \n, which the browser splits into separate Set-Cookie values
    return {
        status: 200,
        headers: { ...JSON_HEADERS, 'set-cookie': session.cookies.join('\n') },
        body: JSON.stringify({ ...session.body, ...extra }),
    };
}

async function mockKeys(page, backup) {
    const calls = { get: 0, put: 0, rotate: 0 };
    await page.route('**/api/v1/encryption/keys', async (route) => {
        const method = route.request().method();
        if (method === 'GET') {
            calls.get += 1;
            await route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify(backup) });
        } else if (method === 'PUT') {
            calls.put += 1;
            await route.fulfill({ status: 200, headers: JSON_HEADERS, body: '{}' });
        } else {
            await route.continue();
        }
    });
    await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
        calls.rotate += 1;
        await route.fulfill({ status: 200, headers: JSON_HEADERS, body: '{}' });
    });
    return calls;
}

async function mockReset(page) {
    const state = { resetBody: null };
    await page.route('**/api/v1/auth/validate-reset-token?*', (route) =>
        route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ valid: true }) }));
    await page.route('**/api/v1/auth/reset-password', (route) => {
        state.resetBody = route.request().postDataJSON();
        return route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ success: true }) });
    });
    return state;
}

/** Drive the real reset page and follow its Sign In link. */
async function completeReset(page, state) {
    await page.goto('/reset-password?token=reset-token');
    await page.fill('#new-password', NEW_PASSWORD);
    await page.fill('#confirm-password', NEW_PASSWORD);
    await page.click('button[type="submit"]');
    await expect(page.getByText(/open Profile and use Encryption Key Recovery/)).toBeVisible();
    expect(state.resetBody.token).toBe('reset-token');
    // No password travels through navigation: the sign-in link is a plain /login link
    const href = await page.getByRole('link', { name: 'Sign In' }).getAttribute('href');
    expect(href).toBe('/login');
    await page.getByRole('link', { name: 'Sign In' }).click();
    await expect(page).toHaveURL(/\/login$/);
}

async function loginUi(page) {
    await page.fill('#email', 'alice@test.com');
    await page.fill('#password', NEW_PASSWORD);
    await page.click('button[type="submit"]');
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

/** Opens the app's own DB (same name/version/store as keyManager.js) so it is created correctly. */
const IDB = `
    const openDb = () => new Promise((resolve, reject) => {
        const req = indexedDB.open('crr-crypto', 1);
        req.onupgradeneeded = () => {
            if (!req.result.objectStoreNames.contains('keys')) req.result.createObjectStore('keys', { keyPath: 'id' });
        };
        req.onsuccess = () => resolve(req.result);
        req.onerror = () => reject(req.error);
    });
    const b64 = async (key) => btoa(String.fromCharCode(...new Uint8Array(await crypto.subtle.exportKey('spki', key))));
`;

async function readLocalPublicKey(page) {
    return page.evaluate(`(async () => {
        ${IDB}
        const db = await openDb();
        const kp = await new Promise((resolve, reject) => {
            const get = db.transaction('keys', 'readonly').objectStore('keys').get('user-keypair');
            get.onsuccess = () => resolve(get.result);
            get.onerror = () => reject(get.error);
        });
        db.close();
        return kp ? await b64(kp.publicKey) : null;
    })()`);
}

async function seedLocalKey(page) {
    return page.evaluate(`(async () => {
        ${IDB}
        const kp = await crypto.subtle.generateKey(
            { name: 'RSA-OAEP', modulusLength: 2048, publicExponent: new Uint8Array([1, 0, 1]), hash: 'SHA-256' },
            true, ['encrypt', 'decrypt', 'wrapKey', 'unwrapKey']);
        const db = await openDb();
        await new Promise((resolve, reject) => {
            const tx = db.transaction('keys', 'readwrite');
            tx.objectStore('keys').put({ id: 'user-keypair', publicKey: kp.publicKey, privateKey: kp.privateKey });
            tx.oncomplete = resolve;
            tx.onerror = () => reject(tx.error);
        });
        db.close();
        return await b64(kp.publicKey);
    })()`);
}

test.describe('Encryption key recovery: availability', () => {
    test('is unavailable before full authentication', async ({ page, request }) => {
        for (const [method, url] of [['get', '/api/v1/encryption/keys'], ['put', '/api/v1/encryption/keys'], ['post', '/api/v1/encryption/keys/rotate']]) {
            const response = await request[method](url, { data: {} });
            expect([401, 403]).toContain(response.status());
        }
        await page.goto('/profile');
        await expect(page).toHaveURL(/\/login/);
        await expect(page.locator('#recovery-form')).toHaveCount(0);
    });

    test('reset completion points to Profile recovery and does not sign the user in', async ({ page }) => {
        const state = await mockReset(page);
        await completeReset(page, state);
        const cookies = await page.context().cookies();
        expect(cookies.find((c) => c.name === 'token')).toBeUndefined();
        await page.goto('/profile');
        await expect(page).toHaveURL(/\/login/);
    });

    test('MFA verification stops short of the Profile action until the full session exists', async ({ page, playwright }) => {
        const session = await realSession(playwright);
        const state = await mockReset(page);
        await page.route('**/api/v1/auth/login', (route) =>
            route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ mfa_action: 'verify' }) }));
        await completeReset(page, state);
        await loginUi(page);
        await expect(page).toHaveURL(/\/mfa\/verify/);
        expect((await page.context().cookies()).find((c) => c.name === 'token')).toBeUndefined();
        await page.goto('/profile');
        await expect(page.locator('#recovery-form')).toHaveCount(0);
        // Completing MFA grants the full session
        await page.route('**/api/v1/mfa/verify', (route) => route.fulfill(fullSessionResponse(session, { backup_codes_count: 8 })));
        await page.goto('/mfa/verify');
        await page.fill('#mfa-code', '123456');
        await page.click('#verify-btn');
        await expect(page).toHaveURL(/\/groups/);
        await page.goto('/profile');
        await expect(page.locator('#show-recovery-form-btn')).toBeVisible();
    });
});

test.describe('Encryption key recovery: reset -> login -> recovery', () => {
    test('logged-out reset, fresh browser: restores the backup, clears fields, no password in URL', async ({ page, playwright }) => {
        const state = await mockReset(page);
        await completeReset(page, state);
        const session = await realSession(playwright);
        await page.route('**/api/v1/auth/login', (route) => route.fulfill(fullSessionResponse(session)));
        // Key mocks go in before login so login.js never touches the real key endpoints
        const calls = await mockKeys(page, await serverBackup(NEW_PASSWORD));
        await loginUi(page);
        await expect(page).toHaveURL(/\/groups/);
        await openRecovery(page);
        expect(page.url()).not.toContain(NEW_PASSWORD);
        await fillAndSubmit(page, NEW_PASSWORD);
        await expect(page.locator('#recovery-result')).toContainText('restored to this browser');
        await expect(page.locator('#recovery-password')).toHaveValue('');
        await expect(page.locator('#recovery-password-confirm')).toHaveValue('');
        expect(calls.rotate).toBe(0);
        expect(await readLocalPublicKey(page)).not.toBeNull();
    });

    test('prior-session reset: the stale session is replaced by a new login before recovery', async ({ page, playwright }) => {
        // Session before the reset (invalidated server-side; see header note)
        await page.context().addCookies([{ name: 'token', value: 'stale-pre-reset-token', domain: 'localhost', path: '/' }]);
        const state = await mockReset(page);
        await completeReset(page, state);
        const session = await realSession(playwright);
        await page.route('**/api/v1/auth/login', (route) => route.fulfill(fullSessionResponse(session)));
        await mockKeys(page, await serverBackup(NEW_PASSWORD));
        await loginUi(page);
        await expect(page).toHaveURL(/\/groups/);
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        await expect(page.locator('#recovery-result')).toContainText('restored to this browser');
    });

    test('MFA setup login reaches the recovery action', async ({ page, playwright }) => {
        const session = await realSession(playwright);
        const state = await mockReset(page);
        await page.route('**/api/v1/auth/login', (route) =>
            route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ mfa_action: 'setup' }) }));
        await page.route('**/api/v1/mfa/setup', (route) =>
            route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ qr_code: '', secret: 'ABCDEFGHIJKLMNOP' }) }));
        await page.route('**/api/v1/mfa/setup/complete', (route) =>
            route.fulfill(fullSessionResponse(session, { backup_codes: ['aaaa-1111', 'bbbb-2222'] })));
        await mockKeys(page, await serverBackup(NEW_PASSWORD));
        await completeReset(page, state);
        await loginUi(page);
        await expect(page).toHaveURL(/\/mfa\/setup/);
        await page.fill('#mfa-code', '123456');
        await page.click('#verify-btn');
        await page.check('#codes-saved-checkbox');
        await page.click('#continue-btn');
        await expect(page).toHaveURL(/\/groups/);
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        await expect(page.locator('#recovery-result')).toContainText('restored to this browser');
    });
});

test.describe('Encryption key recovery: outcomes', () => {
    test('mismatched backup password entries are rejected before any request', async ({ page }) => {
        await page.request.post('/api/v1/auth/login', { data: { email: 'alice@test.com', password: 'password' } });
        const calls = await mockKeys(page, await serverBackup(NEW_PASSWORD));
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD, `${NEW_PASSWORD}x`);
        await expect(page.locator('#recovery-error')).toContainText('do not match');
        expect(calls.get + calls.put + calls.rotate).toBe(0);
    });

    test('existing matching local key is preserved and the backup is rewrapped', async ({ page }) => {
        await page.request.post('/api/v1/auth/login', { data: { email: 'alice@test.com', password: 'password' } });
        await page.goto('/profile');
        const localPublic = await seedLocalKey(page);
        // Server backup is wrapped under the OLD password, but reports the local key as current
        const calls = await mockKeys(page, { ...(await serverBackup(OLD_PASSWORD)), public_key: localPublic });
        await page.reload();
        await page.click('#show-recovery-form-btn');
        await fillAndSubmit(page, NEW_PASSWORD);
        await expect(page.locator('#recovery-result')).toContainText('local key was kept');
        expect(calls.put).toBe(1);
        expect(calls.rotate).toBe(0);
        expect(await readLocalPublicKey(page)).toBe(localPublic);
    });

    test('cancelling regeneration changes nothing and allows retry', async ({ page }) => {
        await page.request.post('/api/v1/auth/login', { data: { email: 'alice@test.com', password: 'password' } });
        const calls = await mockKeys(page, await serverBackup(OLD_PASSWORD));
        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        const dialog = page.getByRole('dialog');
        await expect(dialog).toContainText('not guaranteed');
        await expect(dialog).toContainText('First check that the password is correct');
        await dialog.getByRole('button', { name: 'Cancel' }).click();
        await expect(page.locator('#recovery-result')).toContainText('Nothing was changed');
        expect(calls.rotate).toBe(0);
        expect(calls.put).toBe(0);
        await expect(page.locator('#recovery-password')).toHaveValue('');
        await expect(page.locator('#recovery-btn')).toBeEnabled();
        await expect(page.locator('#recovery-status')).toBeHidden();
    });

    test('failed rotation keeps local keys, reports an error, and permits retry', async ({ page }) => {
        await page.request.post('/api/v1/auth/login', { data: { email: 'alice@test.com', password: 'password' } });
        await page.goto('/profile');
        const localPublic = await seedLocalKey(page);
        // Local key does not match the server public key, so regeneration is offered
        const calls = await mockKeys(page, await serverBackup(OLD_PASSWORD));
        await page.route('**/api/v1/encryption/keys/rotate', (route) => {
            calls.rotate += 1;
            return route.fulfill({ status: 500, headers: JSON_HEADERS, body: JSON.stringify({ error: 'boom' }) });
        });
        await page.reload();
        await page.click('#show-recovery-form-btn');
        await fillAndSubmit(page, NEW_PASSWORD);
        await page.getByRole('dialog').getByRole('button', { name: 'Generate New Keys' }).click();
        await expect(page.locator('#recovery-error')).toContainText('did not complete');
        expect(calls.rotate).toBe(1);
        expect(await readLocalPublicKey(page)).toBe(localPublic);
        await expect(page.locator('#recovery-status')).toBeHidden();
        await expect(page.locator('#recovery-btn')).toBeEnabled();
    });

    test('accepted regeneration stays pending across reload until a second member rekeys every group', async ({ page }) => {
        await page.request.post('/api/v1/auth/login', { data: { email: 'alice@test.com', password: 'password' } });
        await mockKeys(page, await serverBackup(OLD_PASSWORD));

        // Two groups with restricted chats; the second member's rekeys land one group at a time
        const pending = { g1: true, g2: true };
        await page.route('**/api/v1/groups', (route) =>
            route.request().method() === 'GET'
                ? route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ groups: [{ id: 'g1' }, { id: 'g2' }] }) })
                : route.continue());
        await page.route('**/api/v1/groups/*/signal-groups', (route) => {
            const gid = route.request().url().match(/groups\/([^/]+)\//)[1];
            return route.fulfill({ status: 200, headers: JSON_HEADERS, body: JSON.stringify({ signal_groups: [{ id: `${gid}-chat`, access_tier: 'member' }] }) });
        });
        await page.route('**/api/v1/groups/*/signal-groups/*/secret', (route) => {
            const gid = route.request().url().match(/groups\/([^/]+)\//)[1];
            return pending[gid]
                ? route.fulfill({ status: 409, headers: JSON_HEADERS, body: JSON.stringify({ error: 'key_pending' }) })
                : route.fulfill({ status: 200, headers: JSON_HEADERS, body: '{}' });
        });

        await openRecovery(page);
        await fillAndSubmit(page, NEW_PASSWORD);
        await page.getByRole('dialog').getByRole('button', { name: 'Generate New Keys' }).click();
        await expect(page.locator('#recovery-result')).toContainText('unavailable until another eligible member');
        await expect(page.locator('#recovery-status')).toContainText('Encrypted links pending');
        await expect(page.locator('#dismiss-recovery-status-btn')).toHaveCount(0);

        await page.reload();
        await expect(page.locator('#recovery-status')).toContainText('Encrypted links pending');

        pending.g1 = false; // eligible member rekeys group 1 only: still pending
        await page.reload();
        await page.waitForLoadState('networkidle');
        await expect(page.locator('#recovery-status')).toContainText('Encrypted links pending');

        pending.g2 = false; // eligible member rekeys group 2: every link usable
        await page.reload();
        await expect(page.locator('#recovery-status')).toBeHidden();
    });
});
