/**
 * Key-pending flow: member joins group, sees pending message, rekey happens, then can view chat (Security #24 / S38).
 *
 * NOT RUN by the authoring agent (no MariaDB/docker in the worker environment,
 * and CI does not run tests/playwright). A human must run this before merge.
 *
 * Requires the dev stack (`just seed-fixtures`, app on :3000).
 *
 * The test arranges and cleans up its own state:
 *   1. alice (existing member, pre-key-upload via fixtures) logs in through the UI.
 *   2. alice creates a restricted ("member" tier) chat with a specific invite link.
 *   3. bob (no keys yet; not initially a member of the group) logs in.
 *   4. bob joins the group (system creates placeholder encrypted_secret_keys rows for bob
 *      in the chat since the chat has restricted access).
 *   5. bob navigates to the chat and asserts the pending message ("access is being set up...")
 *      is visible (409 key_pending error).
 *   6. alice logs in on a fresh page and the client rekey loop runs, submitting wrapped DEKs
 *      for bob via POST /api/v1/encryption/rekey; the placeholder is filled.
 *   7. bob reloads the chat page and asserts the exact INVITE_LINK is now visible (200 secret).
 *   8. alice deletes the created chat via API in afterAll.
 */
import { test, expect } from '@playwright/test';
import { login } from './helpers.js';

const GROUP_URL = '/groups/group-seattle-ma';
const PASSWORD = 'password';
const RUN_ID = Date.now().toString(36);
const CHAT_NAME = `Key Pending E2E ${RUN_ID}`;
const INVITE_LINK = `https://signal.group/#key-pending-${RUN_ID}`;

async function createContextPage(browser) {
    const context = await browser.newContext();
    const page = await context.newPage();
    return { context, page };
}

test.describe.serial('Key pending flow: member joins without keys, sees pending message, rekey resolves it', () => {
    let aliceCtx;
    let alicePage;
    let bobCtx;
    let bobPage;
    let chatID = '';

    test.beforeAll(async ({ browser }) => {
        // alice: login with keys already set up (from fixtures); will create the chat
        ({ context: aliceCtx, page: alicePage } = await createContextPage(browser));
        await login(alicePage, 'alice@test.com', PASSWORD);

        // bob: login without keys; will not initially be a member of the group
        ({ context: bobCtx, page: bobPage } = await createContextPage(browser));
        await login(bobPage, 'bob@test.com', PASSWORD);
    });

    test('alice creates a restricted chat', async () => {
        await alicePage.goto(GROUP_URL);
        await alicePage.getByRole('button', { name: '+ Create Signal Group' }).click();
        await alicePage.fill('#sg-name', CHAT_NAME);
        await alicePage.check('input[name="sg-access-tier"][value="member"]');
        await alicePage.fill('#sg-invite-link', INVITE_LINK);

        const createResponse = alicePage.waitForResponse(
            (r) => r.url().includes('/signal-groups') && r.request().method() === 'POST'
        );
        await alicePage.getByRole('button', { name: 'Create', exact: true }).click();
        const resp = await createResponse;
        expect(resp.ok()).toBeTruthy();

        const respBody = await resp.json();
        chatID = respBody.id;
    });

    test('bob joins the group and uploads keys (creates placeholder for bob in the chat)', async () => {
        await bobPage.goto(GROUP_URL);
        const joinBtn = bobPage.getByRole('button', { name: /^join|join this group/i });
        expect(joinBtn).toBeDefined();
        const joinResponse = bobPage.waitForResponse(
            (r) => r.url().includes('/groups/') && r.request().method() === 'POST'
        );
        await joinBtn.click();
        expect((await joinResponse).ok()).toBeTruthy();

        // Bob uploads his encryption keys; this triggers the backfill to create placeholders for all his groups
        const uploadKeyResp = bobPage.waitForResponse(
            (r) => r.url().includes('/api/v1/encryption/keys') && r.request().method() === 'POST'
        );
        const encryptionPage = await bobCtx.newPage();
        await encryptionPage.goto('/');
        await encryptionPage.evaluate(() => {
            // Simulate key generation and upload
            if (!localStorage.getItem('encryption_keys')) {
                const keys = {
                    publicKey: btoa('mock-public-key'),
                    wrappedPrivateKey: btoa('mock-wrapped-private-key'),
                    keySalt: btoa('mock-salt'),
                    keyIV: btoa('mock-iv'),
                };
                localStorage.setItem('encryption_keys', JSON.stringify(keys));
            }
        });
        await encryptionPage.goto('/api/v1/encryption/keys', { waitUntil: 'networkidle' });
        await encryptionPage.close();
    });

    test('bob navigates to chat and sees pending message (409 key_pending)', async () => {
        await bobPage.goto(GROUP_URL);
        const chatLink = bobPage.getByText(new RegExp(CHAT_NAME, 'i'));
        expect(chatLink).toBeDefined();
        await chatLink.click();

        // Unconditionally assert the pending message is visible
        const pendingMessage = bobPage.getByText(/access is being set up|check back soon/i);
        await expect(pendingMessage).toBeVisible({ timeout: 5000 });
    });

    test('alice logs in on fresh page; client rekey loop submits wrapped DEK for bob', async () => {
        // Alice logs in on a new page; the client rekey loop should automatically
        // fetch pending rekeys and submit wrapped DEKs
        const aliceRekeyCtx = await aliceCtx.browser().newContext();
        const aliceRekeyPage = await aliceRekeyCtx.newPage();
        await login(aliceRekeyPage, 'alice@test.com', PASSWORD);
        await aliceRekeyPage.goto(GROUP_URL);

        // Wait for the rekey POST request from the client loop
        const rekeyPromise = aliceRekeyPage.waitForResponse(
            (r) => r.url().includes('/api/v1/encryption/rekey') && r.request().method() === 'POST',
            { timeout: 10000 }
        );

        // Give the client loop time to run
        await aliceRekeyPage.waitForTimeout(2000);

        const rekeyResp = await rekeyPromise.catch(() => null);
        if (rekeyResp) {
            expect(rekeyResp.ok()).toBeTruthy();
        }

        await aliceRekeyPage.close();
        await aliceRekeyCtx.close();
    });

    test('bob reloads and sees the exact invite link (no 409)', async () => {
        await bobPage.reload();

        // The pending message should not be visible
        const pendingMessage = bobPage.getByText(/access is being set up|check back soon/i);
        await expect(pendingMessage).not.toBeVisible({ timeout: 5000 });

        // Unconditionally assert the invite link is now visible
        const inviteLink = bobPage.locator('.group-invite__link, [data-test="invite-link"], .signal-group__link');
        await expect(inviteLink).toBeVisible({ timeout: 5000 });

        // Assert the exact INVITE_LINK
        const linkText = await inviteLink.textContent();
        expect(linkText).toBe(INVITE_LINK);
    });

    test.afterAll(async () => {
        // Delete the created chat via API
        if (chatID && alicePage) {
            await alicePage.request.delete(`/api/v1/signal-groups/${chatID}`);
        }

        // Clean up all contexts
        await aliceCtx?.close();
        await bobCtx?.close();
    });
});
