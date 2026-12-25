/**
 * Encrypted-link recovery after a password reset (Profile > Recover Encrypted Links).
 *
 * Everything here is real: registration and reset links come from emails the app sends to an
 * in-process SMTP sink, MFA codes are computed from the secret shown on the setup page, and
 * keys, rotation and re-keying go through the real API. The only intercepted request is one
 * deliberately failed key rotation, to show that a failed attempt changes nothing.
 *
 * Runs in CI (playwright job in .github/workflows/test.yml). To run locally against the
 * dev stack (`just seed-fixtures`, app on :3000), start the app with:
 *   MFA_REQUIRED=true EMAIL_ENABLED=true EMAIL_BACKEND=smtp SMTP_HOST=127.0.0.1 SMTP_PORT=2525
 *   EMAIL_VERIFICATION_URL=http://localhost:3000/verify-email RATE_LIMIT_ENABLED=false
 * then: npx playwright test tests/playwright/encryption-recovery.spec.js
 *
 * Cast:
 *   heidi  - fixture admin of Chicago Disaster Prep with keys; the second eligible member who
 *            re-shares access. Not a superuser, so she holds wrapped keys.
 *   olivia - fixture member of Chicago Disaster Prep with mfa_setup_required=false, so her
 *            login is the ordinary (non-MFA) path. Her password is reset every run.
 *   m1, m3 - registered per run (all new users must set up MFA); deleted in afterAll.
 *
 * Re-runnable: each run resets passwords to new per-run values and reuses one restricted chat.
 */
import { test, expect } from '@playwright/test';
import crypto from 'node:crypto';
import { startMailSink } from './mailSink.js';

const RUN = Date.now().toString(36);
const GROUP_ID = 'group-chicago-dp';
const GROUP_URL = `/groups/${GROUP_ID}`;
// One restricted chat, created by the first run and reused (a group allows at most five chats
// and there is no API to delete one). Members added by later runs get access through re-keying.
const CHAT_NAME = 'Recovery E2E';
const INVITE_LINK = 'https://signal.group/#recovery-e2e';
const KEY_PENDING_TEXT = /access is being set up by another member/i;
const PENDING_STATUS = /encrypted links? shared with you (is|are) not usable yet/;

const OLIVIA = { email: 'olivia@test.com', baseline: `olivia-baseline-${RUN}`, reset: `olivia-reset-${RUN}` };
const M1 = { email: `rec-${RUN}-m1@test.com`, username: `rec_${RUN}_m1`, initial: `m1-initial-${RUN}`, reset: `m1-reset-${RUN}` };
const M3 = { email: `rec-${RUN}-m3@test.com`, username: `rec_${RUN}_m3`, initial: `m3-initial-${RUN}`, reset: `m3-reset-${RUN}` };

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function base32Decode(input) {
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
    let bits = '';
    for (const c of input.replace(/[\s=]/g, '').toUpperCase()) {
        bits += alphabet.indexOf(c).toString(2).padStart(5, '0');
    }
    const bytes = [];
    for (let i = 0; i + 8 <= bits.length; i += 8) {
        bytes.push(parseInt(bits.slice(i, i + 8), 2));
    }
    return Buffer.from(bytes);
}

/** RFC 6238 TOTP (SHA-1, 30 s, 6 digits), as produced by authenticator apps. */
function totp(secret) {
    const counter = Buffer.alloc(8);
    counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)));
    const hmac = crypto.createHmac('sha1', base32Decode(secret)).update(counter).digest();
    const offset = hmac[hmac.length - 1] & 0xf;
    return String((hmac.readUInt32BE(offset) & 0x7fffffff) % 1000000).padStart(6, '0');
}

async function csrfHeaders(page) {
    const token = (await page.context().cookies()).find((c) => c.name === 'csrf_token')?.value;
    return { 'X-CSRF-Token': token };
}

async function submitLogin(page, email, password) {
    await page.goto('/login');
    await page.fill('#email', email);
    await page.fill('#password', password);
    await page.click('#submit-btn');
}

/** Ordinary login: no MFA step, lands on My Groups with a full session. */
async function loginOrdinary(page, email, password) {
    await submitLogin(page, email, password);
    await page.waitForURL('**/groups');
}

/** MFA verification login: a pending_mfa session until the TOTP code is accepted. */
async function loginWithMfaVerify(page, user, password, beforeVerify) {
    await submitLogin(page, user.email, password);
    await page.waitForURL('**/mfa/verify');
    if (beforeVerify) await beforeVerify();
    if (!page.url().endsWith('/mfa/verify')) await page.goto('/mfa/verify');
    await page.fill('#mfa-code', totp(user.mfaSecret));
    await page.click('#verify-btn');
    await page.waitForURL('**/groups');
}

/** First login for a new user: an mfa_setup session until setup completes. */
async function loginWithMfaSetup(page, user, password, beforeSetup) {
    await submitLogin(page, user.email, password);
    await page.waitForURL('**/mfa/setup');
    if (beforeSetup) {
        await beforeSetup();
        await page.goto('/mfa/setup');
    }
    const secret = (await page.locator('#mfa-secret').textContent()).replace(/\s/g, '');
    user.mfaSecret = secret;
    await page.fill('#mfa-code', totp(secret));
    await page.click('#verify-btn');
    await page.check('#codes-saved-checkbox');
    await page.click('#continue-btn');
    await page.waitForURL('**/groups');
}

async function registerAndVerifyEmail(browser, mail, user) {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    const since = Date.now();
    await page.goto('/register');
    await page.fill('#username', user.username);
    await page.fill('#email', user.email);
    await page.fill('#password', user.initial);
    await page.fill('#password-confirm', user.initial);
    await page.click('#submit-btn');
    const token = await mail.waitFor(user.email, /verify-email\?token=([A-Za-z0-9_\-.%]+)/, { since });
    await page.goto(`/verify-email?token=${token}`);
    await expect(page.getByText(/verified/i).first()).toBeVisible();
    await ctx.close();
}

/**
 * Reset a password through the real forgot-password email, in its own logged-out browser.
 * Checks that the completion message points to the Profile recovery action.
 */
async function resetPasswordViaEmail(browser, mail, email, newPassword) {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    const since = Date.now();
    await page.goto('/forgot-password');
    await page.fill('#email', email);
    await page.click('#submit-btn');
    const token = await mail.waitFor(email, /reset-password\?token=([A-Za-z0-9_\-.%]+)/, { since });

    await page.goto(`/reset-password?token=${token}`);
    await page.fill('#new-password', newPassword);
    await page.fill('#confirm-password', newPassword);
    await page.click('#submit-btn');
    await expect(page.getByText('Password reset successful')).toBeVisible();
    await expect(page.locator('#reset-encryption-instructions')).toContainText('Recover Encrypted Links');
    // Reset revokes tokens issued up to token_invalidated_at, compared at one-second JWT
    // granularity; a login within the same second would be revoked as well.
    await page.waitForTimeout(1100);
    return { ctx, page };
}

/** The user's current public key on the server (null when no backup exists). */
async function serverPublicKey(page) {
    const resp = await page.request.get('/api/v1/encryption/keys');
    if (resp.status() === 404) return null;
    expect(resp.ok()).toBeTruthy();
    return (await resp.json()).public_key;
}

/** The public key of the keypair stored in this browser's IndexedDB (null if none). */
async function localPublicKey(page) {
    return page.evaluate(async () => {
        const km = await import('/static/js/crypto/keyManager.js');
        const { getUser } = await import('/static/js/utils/store.js');
        const keypair = await km.loadFromIndexedDB(getUser()?.id);
        return keypair ? km.exportPublicKey(keypair.publicKey) : null;
    });
}

/** Test setup only: give a user a fresh key backup using the app's own crypto module. */
async function establishKeys(page, password) {
    return page.evaluate(async (pw) => {
        const cryptoApi = await import('/static/js/crypto/index.js');
        const encryptionApi = await import('/static/js/api/encryption.js');
        const km = await import('/static/js/crypto/keyManager.js');
        const { getUser } = await import('/static/js/utils/store.js');
        const counter = await km.getKeyCounter();
        let hasBackup = true;
        try {
            await encryptionApi.getKeys();
        } catch (err) {
            if (err.status !== 404) throw err;
            hasBackup = false;
        }
        if (hasBackup) {
            const previousBackup = await encryptionApi.getKeys();
            return (await cryptoApi.regenerateEncryptionKeysAfterReset(pw, { previousBackup, counter })).status;
        }
        return (await cryptoApi.initializeEncryption(pw, { userId: getUser()?.id, counter })).status === 'created' ? 'initialized' : 'failed';
    }, password);
}

async function openRecoveryForm(page) {
    await page.goto('/profile');
    await page.click('#show-recovery-form-btn');
    await expect(page.locator('#recovery-form')).toBeVisible();
}

async function submitRecovery(page, password, confirmation = password) {
    await page.fill('#recovery-password', password);
    await page.fill('#recovery-password-confirm', confirmation);
    await page.click('#recovery-btn');
}

function chatCard(page) {
    return page.locator('.group-card', { hasText: CHAT_NAME });
}

/** Assert a pre-full-auth session can reach neither the Profile action nor the key API. */
async function expectNoRecoveryBeforeFullAuth(page) {
    await page.goto('/profile');
    await expect(page).toHaveURL(/\/login$/);
    await expect(page.locator('#show-recovery-form-btn')).toHaveCount(0);

    const headers = await csrfHeaders(page);
    const calls = [
        page.request.get('/api/v1/encryption/keys'),
        page.request.get('/api/v1/encryption/key-status'),
        page.request.put('/api/v1/encryption/keys', { headers, data: { wrapped_private_key: 'x', key_salt: 'y', key_iv: 'z' } }),
        page.request.post('/api/v1/encryption/keys/rotate', { headers, data: {} }),
    ];
    for (const resp of await Promise.all(calls)) {
        expect(resp.status(), resp.url()).toBe(403);
        expect((await resp.json()).error).toBe('mfa_required');
    }
}

// ---------------------------------------------------------------------------
// Flow
// ---------------------------------------------------------------------------

test.describe.serial('Encrypted-link recovery after password reset', () => {
    test.setTimeout(90000);

    let mail;
    let heidiCtx;
    let heidiPage;
    let inviteToken;
    let oliviaPriorCtx;
    let oliviaPriorPage;
    let m1PriorCtx;
    let m1PriorPage;
    let m1KeyBeforeReset;
    const cleanupPages = [];

    test.beforeAll(async ({ browser }) => {
        mail = await startMailSink();
        heidiCtx = await browser.newContext();
        heidiPage = await heidiCtx.newPage();
        await loginOrdinary(heidiPage, 'heidi@test.com', 'password');

        const resp = await heidiPage.request.post(`/api/v1/groups/${GROUP_ID}/invite-links`, {
            data: {},
            headers: await csrfHeaders(heidiPage),
        });
        expect(resp.status()).toBe(201);
        inviteToken = (await resp.json()).token;
    });

    test.afterAll(async () => {
        for (const { page, password } of cleanupPages) {
            await page.request.delete('/api/v1/users/me', {
                headers: await csrfHeaders(page),
                data: { password },
            }).catch(() => {});
            await page.context().close();
        }
        await heidiCtx?.close();
        await mail?.close();
    });

    test('olivia (ordinary login) starts from a known key backup', async ({ browser }) => {
        const { ctx, page } = await resetPasswordViaEmail(browser, mail, OLIVIA.email, OLIVIA.baseline);
        await loginOrdinary(page, OLIVIA.email, OLIVIA.baseline);
        expect(['rekey-pending', 'initialized']).toContain(await establishKeys(page, OLIVIA.baseline));
        oliviaPriorCtx = ctx;
        oliviaPriorPage = page;
    });

    test('a new member cannot reach recovery until MFA setup completes', async ({ browser }) => {
        await registerAndVerifyEmail(browser, mail, M1);

        m1PriorCtx = await browser.newContext();
        m1PriorPage = await m1PriorCtx.newPage();
        await loginWithMfaSetup(m1PriorPage, M1, M1.initial, () => expectNoRecoveryBeforeFullAuth(m1PriorPage));

        // Full session after MFA setup: the Profile action is available.
        await m1PriorPage.goto('/profile');
        await expect(m1PriorPage.locator('#show-recovery-form-btn')).toBeVisible();

        expect(await establishKeys(m1PriorPage, M1.initial)).toBe('initialized');
        await m1PriorPage.goto(GROUP_URL);
        await m1PriorPage.fill('#invite-token-input', inviteToken);
        const joined = m1PriorPage.waitForResponse(
            (r) => r.url().endsWith('/api/v1/groups/join') && r.request().method() === 'POST'
        );
        await m1PriorPage.click('#join-via-link-btn');
        expect((await joined).ok()).toBeTruthy();
    });

    test('heidi shares a restricted chat that both members can open', async () => {
        // heidiPage is still on the page loaded at login (its background re-key pass has long
        // finished). Navigating now would start another pass racing the explicit one below.

        // Same calls as groupDetail.js handleCreateSignalGroup: encrypt the invite link for every
        // current member's public key, then create the chat. (The page's create button cannot
        // be used: it calls modal.show, which components/modal.js does not export.)
        const createdFor = await heidiPage.evaluate(async ({ groupId, name, link }) => {
            const { getOwnerGroupPublicKeys } = await import('/static/js/api/encryption.js');
            const { encryptForMembers } = await import('/static/js/crypto/index.js');
            const { createSignalGroup, listSignalGroups } = await import('/static/js/api/groups.js');
            const existing = (await listSignalGroups(groupId)).signal_groups || [];
            if (existing.some((sg) => sg.name === name)) return 0;
            const keys = (await getOwnerGroupPublicKeys(groupId, 'member')).keys || [];
            const encrypted = await encryptForMembers(link, keys);
            await createSignalGroup(groupId, {
                group_name: name,
                access_tier: 'member',
                encrypted_payload: encrypted.ciphertext,
                encryption_iv: encrypted.iv,
                wrapped_keys: encrypted.wrappedKeys,
                recipient_public_keys: Object.fromEntries(keys.map((k) => [k.user_id, k.public_key])),
            });
            return keys.length;
        }, { groupId: GROUP_ID, name: CHAT_NAME, link: INVITE_LINK });
        expect(createdFor === 0 || createdFor >= 3).toBeTruthy(); // reused, or heidi + olivia + m1

        // Heidi's client re-shares access with anyone still pending (this run's new keys and
        // join placeholders when the chat already existed), so later pending-status
        // assertions only see what the recovery itself causes.
        const settled = await heidiPage.evaluate(async () => {
            const { checkAndPerformRekeys } = await import('/static/js/crypto/rekey.js');
            return checkAndPerformRekeys();
        });
        expect(settled.failed).toBe(0);

        for (const page of [oliviaPriorPage, m1PriorPage]) {
            await page.goto(GROUP_URL);
            await expect(chatCard(page).getByText(INVITE_LINK, { exact: true })).toBeVisible();
        }
    });

    test('logged-out reset, fresh browser, ordinary login: regeneration is confirmed, failures change nothing, links stay pending until a second member re-shares', async ({ browser }) => {
        const { ctx, page } = await resetPasswordViaEmail(browser, mail, OLIVIA.email, OLIVIA.reset);

        // Session invalidation on reset is unchanged: the earlier session is rejected.
        const stale = await oliviaPriorPage.request.get('/api/v1/users/me');
        expect(stale.status()).toBe(401);
        await oliviaPriorCtx.close();

        // Sign In from the reset page, in this browser that has never held her key.
        await page.getByRole('link', { name: 'Sign In' }).click();
        await page.waitForURL('**/login');
        await page.fill('#email', OLIVIA.email);
        await page.fill('#password', OLIVIA.reset);
        await page.click('#submit-btn');
        await page.waitForURL('**/groups');
        expect(await localPublicKey(page)).toBeNull();
        const keyBefore = await serverPublicKey(page);

        let rotateCalls = 0;
        page.on('request', (r) => {
            if (r.url().endsWith('/api/v1/encryption/keys/rotate')) rotateCalls += 1;
        });

        await openRecoveryForm(page);
        await expect(page.locator('#encryption-pending-status')).toBeHidden();

        // A mismatched confirmation is rejected before any key request, and fields are cleared.
        const keyReads = [];
        page.on('request', (r) => {
            if (r.url().endsWith('/api/v1/encryption/keys')) keyReads.push(r.method());
        });
        await submitRecovery(page, OLIVIA.reset, `${OLIVIA.reset}x`);
        await expect(page.locator('#recovery-error')).toHaveText(/do not match/);
        await expect(page.locator('#recovery-password')).toHaveValue('');
        await expect(page.locator('#recovery-password-confirm')).toHaveValue('');
        expect(keyReads).toHaveLength(0);

        // The backup is still protected by the pre-reset password: explicit confirmation needed.
        await submitRecovery(page, OLIVIA.reset);
        const dialog = page.locator('#regenerate-keys-dialog');
        await expect(dialog).toBeVisible();
        await expect(dialog).toContainText("If you're sure the password is correct");
        await expect(dialog).toContainText('stay unavailable until another eligible member');
        await expect(page.locator('#recovery-password')).toHaveValue('');

        // Cancel: nothing changes and the user can retry.
        await page.getByRole('dialog').getByRole('button', { name: 'Cancel', exact: true }).click();
        await expect(page.getByRole('dialog')).toHaveCount(0);
        await expect(page.locator('#recovery-result')).toContainText('Nothing was changed');
        await expect(page.locator('#recovery-btn')).toBeEnabled();
        expect(rotateCalls).toBe(0);
        expect(await serverPublicKey(page)).toBe(keyBefore);

        // A failed rotation reports failure, not success, and leaves every key as it was.
        await page.route('**/api/v1/encryption/keys/rotate', (route) => route.fulfill({
            status: 500,
            contentType: 'application/json',
            body: JSON.stringify({ error: 'internal_error', message: 'boom' }),
        }), { times: 1 });
        await submitRecovery(page, OLIVIA.reset);
        await page.getByRole('dialog').getByRole('button', { name: 'Generate New Keys' }).click();
        const result = page.locator('#recovery-result');
        await expect(result).toHaveAttribute('data-tone', 'error');
        await expect(result).toContainText('New keys were not created');
        await expect(result).toContainText('were not changed');
        await expect(result).toContainText('password is unaffected');
        expect(rotateCalls).toBe(1);
        expect(await serverPublicKey(page)).toBe(keyBefore);
        expect(await localPublicKey(page)).toBeNull();

        // Retry with the real server and confirm regeneration.
        await expect(page.locator('#recovery-btn')).toBeEnabled();
        await submitRecovery(page, OLIVIA.reset);
        await page.getByRole('dialog').getByRole('button', { name: 'Generate New Keys' }).click();
        await expect(result).toHaveAttribute('data-tone', 'success');
        await expect(result).toContainText('New encryption keys created');
        await expect(result).toContainText('stay unavailable until another eligible member');
        const newKey = await serverPublicKey(page);
        expect(newKey).not.toBe(keyBefore);
        expect(await localPublicKey(page)).toBe(newKey);

        // Pending status comes from the server and survives reloads until links are usable.
        await expect(page.locator('#encryption-pending-status')).toBeVisible();
        await expect(page.locator('#encryption-pending-text')).toHaveText(PENDING_STATUS);
        await page.reload();
        await expect(page.locator('#encryption-pending-text')).toHaveText(PENDING_STATUS);
        await page.goto(GROUP_URL);
        await expect(chatCard(page).getByText(KEY_PENDING_TEXT)).toBeVisible();
        await expect(page.getByText(INVITE_LINK)).toHaveCount(0);

        // The second eligible member opens the app; her client re-shares access.
        const rekey = heidiPage.waitForResponse(
            (r) => r.url().endsWith('/api/v1/encryption/rekey') && r.request().method() === 'POST',
            { timeout: 20000 }
        );
        await heidiPage.goto(GROUP_URL);
        expect((await rekey).ok()).toBeTruthy();

        await page.goto('/profile');
        await expect(page.locator('#show-recovery-form-btn')).toBeVisible();
        await expect(page.locator('#encryption-pending-status')).toBeHidden();
        await page.goto(GROUP_URL);
        await expect(chatCard(page).getByText(INVITE_LINK, { exact: true })).toBeVisible();
        await ctx.close();
    });

    test('prior-session reset with a matching local key: MFA verification, key kept and backup re-protected', async ({ browser }) => {
        m1KeyBeforeReset = await localPublicKey(m1PriorPage);
        expect(m1KeyBeforeReset).toBe(await serverPublicKey(m1PriorPage));

        // Reset from another browser while this one is still signed in.
        const { ctx: resetCtx } = await resetPasswordViaEmail(browser, mail, M1.email, M1.reset);
        await resetCtx.close();

        // Session invalidation on reset is unchanged.
        const stale = await m1PriorPage.request.get('/api/v1/users/me');
        expect(stale.status()).toBe(401);
        await m1PriorPage.goto('/profile');
        await expect(m1PriorPage).toHaveURL(/\/login$/);

        // Same browser, MFA verification: no recovery while the session is pending_mfa.
        await loginWithMfaVerify(m1PriorPage, M1, M1.reset, () => expectNoRecoveryBeforeFullAuth(m1PriorPage));

        await openRecoveryForm(m1PriorPage);
        await submitRecovery(m1PriorPage, M1.reset);
        const result = m1PriorPage.locator('#recovery-result');
        await expect(result).toHaveAttribute('data-tone', 'success');
        await expect(result).toContainText('Encryption key kept and backup updated');
        await expect(m1PriorPage.locator('#regenerate-keys-dialog')).toHaveCount(0);
        await expect(m1PriorPage.locator('#encryption-pending-status')).toBeHidden();

        // The key itself did not change, locally or on the server, so links open immediately.
        expect(await localPublicKey(m1PriorPage)).toBe(m1KeyBeforeReset);
        expect(await serverPublicKey(m1PriorPage)).toBe(m1KeyBeforeReset);
        await m1PriorPage.goto(GROUP_URL);
        await expect(chatCard(m1PriorPage).getByText(INVITE_LINK, { exact: true })).toBeVisible();
    });

    test('fresh browser after the reset: MFA verification, backup restored with the new password', async ({ browser }) => {
        const ctx = await browser.newContext();
        const page = await ctx.newPage();
        await loginWithMfaVerify(page, M1, M1.reset);
        cleanupPages.push({ page, password: M1.reset });
        expect(await localPublicKey(page)).toBeNull();

        await openRecoveryForm(page);
        await submitRecovery(page, M1.reset);
        const result = page.locator('#recovery-result');
        await expect(result).toHaveAttribute('data-tone', 'success');
        await expect(result).toContainText('Encryption key restored to this browser');
        expect(await localPublicKey(page)).toBe(m1KeyBeforeReset);

        await page.goto(GROUP_URL);
        await expect(chatCard(page).getByText(INVITE_LINK, { exact: true })).toBeVisible();
        await m1PriorCtx.close();
    });

    test('reset before MFA setup: recovery is reachable after setup and reports that there is no backup', async ({ browser }) => {
        await registerAndVerifyEmail(browser, mail, M3);
        const { ctx, page } = await resetPasswordViaEmail(browser, mail, M3.email, M3.reset);

        await page.getByRole('link', { name: 'Sign In' }).click();
        await page.waitForURL('**/login');
        await loginWithMfaSetup(page, M3, M3.reset, () => expectNoRecoveryBeforeFullAuth(page));
        cleanupPages.push({ page, password: M3.reset });

        await openRecoveryForm(page);
        await submitRecovery(page, M3.reset);
        const result = page.locator('#recovery-result');
        await expect(result).toHaveAttribute('data-tone', 'error');
        await expect(result).toContainText('no encryption key backup on the server');
        await expect(result).toContainText('were not changed');
        await expect(page.locator('#regenerate-keys-dialog')).toHaveCount(0);
        expect(await serverPublicKey(page)).toBeNull();
        expect(await localPublicKey(page)).toBeNull();
        // The form stays open for another attempt.
        await expect(page.locator('#recovery-form')).toBeVisible();
        expect(ctx).toBe(page.context());
    });
});
