import { test, expect } from '@playwright/test';
import { login } from './helpers.js';

test.describe('Encryption: Report Undecryptable Keys', () => {
    test('user reports undecryptable key and access is restored', async ({ browser }) => {
        // This test verifies the complete encryption recovery flow:
        // 1. Bob (whose wrapped DEK is corrupted in DB) logs in via UI to restore his private key
        // 2. Bob navigates to sg-seattle-ma-ops (member-restricted, not open)
        // 3. Decryption fails due to corrupted wrapped_dek, triggering reportUndecryptable
        // 4. Alice (co-recipient) logs in, which triggers checkAndPerformRekeys on app init
        // 5. The server detects Bob's flagged key and re-wraps it using Alice's public key
        // 6. Bob logs back in and can now decrypt successfully
        //
        // NOTE: This test is not run in CI (no database access in worker environment).
        // Manual setup required before running:
        // 1. Both Bob and Alice must have encryption keys set up (via UI login first)
        // 2. sg-seattle-ma-ops must have an encrypted_secrets row with wrapped keys for both users
        // 3. Corrupt Bob's wrapped key in the database:
        //    UPDATE encrypted_secret_keys SET wrapped_dek = 'invalid_wrapped_key_base64_data'
        //    WHERE user_id = (SELECT id FROM users WHERE email = 'bob@test.com')
        //    AND secret_id IN (
        //      SELECT id FROM encrypted_secrets
        //      WHERE signal_group_id = (SELECT id FROM signal_groups WHERE slug = 'sg-seattle-ma-ops')
        //    );

        // Bob logs in via UI (restores encryption key to IndexedDB)
        const bobContext = await browser.newContext();
        const bobPage = await bobContext.newPage();
        await login(bobPage, 'bob@test.com', 'password');

        // Track report-undecryptable requests
        let reportCalled = false;
        let reportedSecretId = null;
        let reportStatusCode = null;

        await bobPage.on('response', response => {
            if (response.url().includes('/api/v1/encryption/report-undecryptable')) {
                reportCalled = true;
                reportStatusCode = response.status();
            }
        });

        await bobPage.route('**/api/v1/encryption/report-undecryptable', async (route, request) => {
            const postData = request.postDataJSON();
            if (postData) {
                reportedSecretId = postData.secret_id;
            }
            await route.continue();
        });

        // Navigate to member-restricted chat (sg-seattle-ma-ops, not open general chat)
        // Since Bob's wrapped key is corrupted, decryption will fail and report will be sent
        await bobPage.goto('/groups/group-seattle-ma');

        // Wait for the group to load (it should render even with corrupted key)
        await expect(bobPage.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();

        // The restoration toast should appear when decryption fails
        await expect(bobPage.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible();

        // Verify the report was sent to the server
        expect(reportCalled).toBe(true);
        expect(reportedSecretId).toBeTruthy();
        expect(reportStatusCode).toBe(200);

        // Alice logs in via UI (restores her encryption key to IndexedDB)
        // Her app init will call checkAndPerformRekeys, which re-wraps Bob's flagged key
        const aliceContext = await browser.newContext();
        const alicePage = await aliceContext.newPage();
        await login(alicePage, 'alice@test.com', 'password');

        // Wait for app init and checkAndPerformRekeys to complete (happens silently)
        await expect(alicePage.getByRole('heading', { name: 'Groups' })).toBeVisible({ timeout: 10000 });

        // Navigate to the same group to verify Alice can see it
        // (Alice's login triggered the re-wrap for Bob's key)
        await alicePage.goto('/groups/group-seattle-ma');
        await expect(alicePage.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();

        // Bob logs back in with a fresh context
        // The server should have re-wrapped his key, so decryption should succeed
        const bobContext2 = await browser.newContext();
        const bobPage2 = await bobContext2.newPage();
        await login(bobPage2, 'bob@test.com', 'password');

        // Navigate to the same group - decryption should now succeed
        await bobPage2.goto('/groups/group-seattle-ma');

        // The group should load successfully with the invite link visible (decryption succeeded)
        await expect(bobPage2.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();

        // Assert the decrypted invite link is visible (proves successful decryption)
        // The link would be hidden during decryption or when decryption fails
        const inviteLink = bobPage2.locator('.group-invite__link');
        await expect(inviteLink).toBeVisible({ timeout: 5000 });

        // No restoration toast should appear (decryption succeeded immediately)
        const toasts = bobPage2.getByText('Your access is being restored');
        expect(await toasts.count()).toBe(0);

        // Cleanup
        await bobContext.close();
        await aliceContext.close();
        await bobContext2.close();
    });

    test('undecryptable key is only reported once per secret per session', async ({ browser }) => {
        // Verify deduplication: reportUndecryptable is called only once per secret per session.
        // Test this by using SPA navigation (router.navigate) which preserves the JS module state,
        // not page.goto which is a full document load and resets the Set.

        const context = await browser.newContext();
        const page = await context.newPage();

        // Use UI login to restore encryption key
        await login(page, 'carol@test.com', 'password');

        let reportCount = 0;
        const reportedSecretIds = [];

        // Mock the secret endpoint to return a corrupted wrapped DEK
        await page.route('**/api/v1/groups/*/signal-groups/*/secret', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    secret_id: 'test-secret-id-1',
                    encrypted_payload: 'invalid_payload_data',
                    encryption_iv: 'invalid_iv_data',
                    wrapped_dek: 'invalid_wrapped_dek_data'
                })
            });
        });

        // Intercept report-undecryptable calls to count them
        await page.route('**/api/v1/encryption/report-undecryptable', async route => {
            reportCount++;
            const body = await route.request().postDataJSON();
            reportedSecretIds.push(body.secret_id);
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ flagged: true })
            });
        });

        // First navigation: go to a member-restricted group that will fail decryption
        // (Use a group the user is member of, with corrupted secret mock above)
        await page.goto('/groups/group-seattle-ma');

        // Wait for the restoration toast (report was sent)
        await expect(page.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible({ timeout: 5000 });

        // First report should have been sent
        expect(reportCount).toBe(1);
        expect(reportedSecretIds).toContain('test-secret-id-1');

        // Now navigate away from the group to a different page (e.g., /groups list)
        // Click a navigation link or use programmatic router navigation to stay in SPA context
        await page.click('a[href="/groups"]');
        await expect(page.getByRole('heading', { name: 'Groups' })).toBeVisible({ timeout: 5000 });

        // Navigate back into the group using in-app navigation (SPA router, not page.goto)
        // This preserves the JS module state including reportedSecretsThisSession Set
        await page.click(`a[href="/groups/group-seattle-ma"]`);

        // Wait for the group to load
        await expect(page.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible({ timeout: 5000 });

        // Give decryption attempt time to complete
        await page.waitForTimeout(500);

        // The report should NOT have been called again (dedup via Set)
        expect(reportCount).toBe(1);
        expect(reportedSecretIds.length).toBe(1);

        // Cleanup
        await context.close();
    });
});
