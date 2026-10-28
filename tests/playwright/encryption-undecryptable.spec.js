import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';

test.describe('Encryption: Report Undecryptable Keys', () => {
    test('user reports undecryptable key and access is restored', async ({ page, context }) => {
        // This test verifies the complete flow when a fixture user's wrapped DEK is corrupted:
        // 1. Bob (whose wrapped key is corrupted) reports the key as undecryptable
        // 2. The report request is sent to the server (real endpoint, not mocked)
        // 3. Another recipient (Alice) logs in to trigger checkAndPerformRekeys
        // 4. The server re-wraps the key for Bob
        // 5. Bob can decrypt the group secret after the re-wrap
        //
        // NOTE: This test is not run in CI (no database access in worker environment).
        // Before running this test manually, corrupt Bob's wrapped DEK in the database:
        //   UPDATE encryption_keys SET wrapped_dek = 'invalid_wrapped_dek'
        //   WHERE user_id = 'user-bob'
        //   AND (SELECT id FROM signal_groups WHERE slug = 'sg-seattle-ma-general') = signal_group_id;

        // Bob navigates to the Seattle group, triggering decryption of the corrupted key
        const bobContext = await context.browser().newContext();
        const bobPage = await bobContext.newPage();
        await apiLogin(bobPage, 'bob@test.com');

        // Track report-undecryptable requests (let them reach the real server)
        let reportCalled = false;
        let reportedSecretId = null;
        let reportStatusCode = null;
        await bobPage.on('response', response => {
            if (response.url().includes('/api/v1/encryption/report-undecryptable')) {
                reportCalled = true;
                reportStatusCode = response.status();
            }
        });

        // Intercept the request to capture the body
        await bobPage.route('**/api/v1/encryption/report-undecryptable', async (route, request) => {
            const postData = request.postDataJSON();
            if (postData) {
                reportedSecretId = postData.secret_id;
            }
            // Continue to real server
            await route.continue();
        });

        // Navigate to the group - this will attempt decryption and fail
        await bobPage.goto('/groups/group-seattle-ma');

        // When decryption fails, the toast should appear and the report should be sent
        await expect(bobPage.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible();

        // Verify the report was called with a real secret_id from the fixture
        expect(reportCalled).toBe(true);
        // The secret_id should be from the real fixture secret (sg-seattle-ma-general)
        expect(reportedSecretId).toBeTruthy();
        // Report should return 200 OK from the server (flagged the key for rekey)
        expect(reportStatusCode).toBe(200);

        // Now Alice logs in to trigger checkAndPerformRekeys
        // Alice is a co-recipient in the Seattle group, so she can trigger the re-wrap
        const aliceContext = await context.browser().newContext();
        const alicePage = await aliceContext.newPage();
        await apiLogin(alicePage, 'alice@test.com');

        // Alice's login should trigger checkAndPerformRekeys (called on every login)
        // The real server will detect Bob's flagged key and re-wrap it using Alice's
        // public key. This is a real server operation (not mocked).
        await alicePage.goto('/groups/group-seattle-ma');

        // Verify Alice can see the group (login and re-wrap succeeded)
        await expect(alicePage.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();

        // Now Bob logs back in with a fresh context
        // The server should have re-wrapped his key, so decryption should succeed
        const bobContext2 = await context.browser().newContext();
        const bobPage2 = await bobContext2.newPage();
        await apiLogin(bobPage2, 'bob@test.com');

        // Navigate to the same group - decryption should now succeed
        await bobPage2.goto('/groups/group-seattle-ma');

        // The group should load successfully, and no restoration toast should appear
        await expect(bobPage2.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();
        // Verify no error toast is shown (decryption succeeded)
        const toasts = bobPage2.getByText('Your access is being restored');
        expect(await toasts.count()).toBe(0);

        // Cleanup
        await bobContext.close();
        await aliceContext.close();
        await bobContext2.close();
    });

    test('undecryptable key is only reported once per secret per session', async ({ page }) => {
        // Verify that reportUndecryptable is called only once per secret per session.
        // Even if the user navigates away and back via the SPA router (which preserves
        // the reportedSecretsThisSession Set in the JS module), the report is deduped.
        // A hard page reload would reset the Set, but SPA navigation preserves it.

        await apiLogin(page, 'alice@test.com');

        let reportCount = 0;
        const reportedSecretIds = [];

        // Intercept report-undecryptable calls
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

        // Mock the secret retrieval to return corrupted wrapped DEK
        await page.route('**/api/v1/groups/*/signal-groups/*/secret', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    secret_id: 'sg-seattle-ma-general-secret-id',
                    encrypted_payload: 'invalid_payload',
                    encryption_iv: 'invalid_iv',
                    wrapped_dek: 'invalid_wrapped_dek'
                })
            });
        });

        // First navigation to the group (via history API, a page.goto)
        await page.goto('/groups/group-seattle-ma');

        // Wait for the restoration toast to appear
        await expect(page.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible();

        // Verify the report was sent once
        expect(reportCount).toBe(1);
        expect(reportedSecretIds).toContain('sg-seattle-ma-general-secret-id');

        // Navigate to a different page via browser history (SPA navigation preserves JS state)
        await page.goBack();

        // Wait for the navigation to complete
        await page.waitForURL('**/groups', { timeout: 5000 });

        // Navigate back to the same group via forward button
        await page.goForward();

        // Wait for the group page to load
        await page.waitForURL('**/groups/group-seattle-ma', { timeout: 5000 });

        // Give time for any decryption to occur
        await page.waitForTimeout(500);

        // Verify the report was still only called once (dedup worked)
        expect(reportCount).toBe(1);
        expect(reportedSecretIds.length).toBe(1);
    });
});
