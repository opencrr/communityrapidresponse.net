/**
 * Key-pending flow: member joins group, sees pending message, rekey happens, then can view chat (Security #24 / S38).
 *
 * NOT RUN by the authoring agent (no MariaDB/docker in the worker environment,
 * and CI does not run tests/playwright). A human must run this before merge.
 *
 * Requires the dev stack (`just seed-fixtures`, app on :3000).
 *
 * The test arranges and cleans up its own state:
 *   1. alice (existing member with keys) logs in through the UI.
 *   2. alice creates a restricted ("member" tier) chat with a specific invite link.
 *   3. grace (verified user; not initially a member) logs in and uploads encryption keys.
 *   4. grace joins the group (system creates placeholder encrypted_secret_keys rows for grace
 *      in the chat since the chat has restricted access, even though grace has keys).
 *   5. grace navigates to the chat and asserts the pending message ("access is being set up...")
 *      is visible (409 key_pending error).
 *   6. alice logs in on a fresh page and the client rekey loop runs, submitting wrapped DEKs
 *      for grace via POST /api/v1/encryption/rekey; the placeholder is filled.
 *   7. grace reloads the chat page and asserts the exact INVITE_LINK is now visible (200 secret).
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

test.describe.serial('Key pending flow: member joins without placeholder resolution, sees pending message, rekey resolves it', () => {
    let aliceCtx;
    let alicePage;
    let graceCtx;
    let gracePage;
    let chatID = '';

    test.beforeAll(async ({ browser }) => {
        // alice: login with keys already set up; will create the chat
        ({ context: aliceCtx, page: alicePage } = await createContextPage(browser));
        await login(alicePage, 'alice@test.com', PASSWORD);

        // grace: verified user (not initially a member of group-seattle-ma); will join and upload keys
        ({ context: graceCtx, page: gracePage } = await createContextPage(browser));
        await login(gracePage, 'grace@test.com', PASSWORD);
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

    test('grace uploads keys (first upload triggers placeholder backfill)', async () => {
        // Grace uploads her encryption keys, triggering the backfill to create placeholders for all existing groups
        const uploadKeyPromise = gracePage.waitForResponse(
            (r) => r.url().includes('/api/v1/encryption/keys') && r.request().method() === 'POST'
        );

        // Simulate key generation and upload via the API
        const mockPublicKey = 'MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEArGgpRUMIkk7Ag+iGsxIHLWouDiFH2fq3DefntAWM+VC9BwjhJ+MOBWYUUHQep1k/hBVv+b35D3V6RsjQqsO8vCJzXF8v5xd+E60UCCwNZU5/IVCf1VKoZhvcICelaqK0qg84UEVKHQNk0eHuDdcMzH2L+BnETKZak8pa+VmzbBdq+sF5QzvCOfksBrXTxi6zwhT6QR+g+w5oFL4rECBxPZRYSGi6EnEdJ7PNMJNpx+c1WtX4/FD/vqi+tVi4r2OwdGXtv25GCFEj+Nz0oTSIGjeaRWm1uDxLaFBQkTp97Uimg4BtWQIZY/EOEIBuZO5J24X3MaT+7yCsT0oOYEn3pQIDAQAB';
        const mockWrappedKey = 'dGVzdC13cmFwcGVkLWtleQ==';
        const mockSalt = 'dGVzdC1zYWx0';
        const mockIV = 'dGVzdC1pdg==';

        await gracePage.request.post('/api/v1/encryption/keys', {
            data: {
                publicKey: mockPublicKey,
                wrappedPrivateKey: mockWrappedKey,
                keySalt: mockSalt,
                keyIV: mockIV,
            },
        });

        const uploadResp = await uploadKeyPromise;
        expect(uploadResp.ok()).toBeTruthy();
    });

    test('grace joins the group (placeholder already created by backfill)', async () => {
        await gracePage.goto(GROUP_URL);
        const joinBtn = gracePage.getByRole('button', { name: /^join|join this group/i });
        expect(joinBtn).toBeVisible();

        const joinResponse = gracePage.waitForResponse(
            (r) => r.url().includes('/groups/') && r.request().method() === 'POST'
        );
        await joinBtn.click();
        expect((await joinResponse).ok()).toBeTruthy();
    });

    test('grace navigates to chat and sees pending message (409 key_pending)', async () => {
        await gracePage.goto(GROUP_URL);
        const chatLink = gracePage.getByText(new RegExp(CHAT_NAME, 'i'));
        await expect(chatLink).toBeVisible({ timeout: 5000 });
        await chatLink.click();

        // Unconditionally assert the pending message is visible (409 key_pending)
        const pendingMessage = gracePage.getByText(/access is being set up|check back soon/i);
        await expect(pendingMessage).toBeVisible({ timeout: 5000 });
    });

    test('alice logs in on fresh page; client rekey loop submits wrapped DEKs for grace', async () => {
        // Alice logs in on a new page; the client rekey loop should automatically
        // fetch pending rekeys and submit wrapped DEKs
        const aliceRekeyCtx = await aliceCtx.browser().newContext();
        const aliceRekeyPage = await aliceRekeyCtx.newPage();
        await login(aliceRekeyPage, 'alice@test.com', PASSWORD);
        await aliceRekeyPage.goto(GROUP_URL);

        // Wait for the rekey POST request from the client loop (must occur, unconditionally)
        const rekeyPromise = aliceRekeyPage.waitForResponse(
            (r) => r.url().includes('/api/v1/encryption/rekey') && r.request().method() === 'POST',
            { timeout: 15000 }
        );

        const rekeyResp = await rekeyPromise;
        expect(rekeyResp.ok()).toBeTruthy();

        await aliceRekeyPage.close();
        await aliceRekeyCtx.close();
    });

    test('grace reloads and sees the exact invite link (no 409)', async () => {
        await gracePage.reload();

        // The pending message should not be visible anymore
        const pendingMessage = gracePage.getByText(/access is being set up|check back soon/i);
        await expect(pendingMessage).not.toBeVisible({ timeout: 5000 });

        // Unconditionally assert the invite link is now visible
        const inviteLink = gracePage.locator('.group-invite__link, [data-test="invite-link"], .signal-group__link');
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
        await graceCtx?.close();
    });
});
