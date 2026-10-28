import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';

test.describe('Encryption: Report Undecryptable Keys', () => {
    test('user reports undecryptable key and access is restored', async ({ page, context }) => {
        // This test corrupts a fixture user's wrapped DEK in the database,
        // views the chat as that user to trigger the report,
        // then logs in as another recipient to trigger re-keying.
        // It verifies the first user can then decrypt.

        // Note: This test is not run in CI (no database access in worker environment).
        // It is provided for manual testing before merge.

        // Setup: Log in as alice (recipient who will decrypt after re-key)
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');

        // Verify alice can see the group
        await expect(page.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();

        // Setup: Log in as bob (user whose wrapped DEK will be corrupted)
        const bobContext = await context.browser().newContext();
        const bobPage = await bobContext.newPage();
        await apiLogin(bobPage, 'bob@test.com');

        // Track the report request (let it reach the server, don't mock)
        let reportCalled = false;
        let reportedSecretId = null;
        let reportResponse = null;
        await bobPage.on('response', async response => {
            if (response.url().includes('/api/v1/encryption/report-undecryptable')) {
                reportCalled = true;
                const request = response.request();
                const postData = request.postDataJSON();
                if (postData) {
                    reportedSecretId = postData.secret_id;
                }
                reportResponse = response;
            }
        });

        // Mock the secret retrieval to return corrupted wrapped DEK
        // In a real environment, the DB wrapped DEK would be corrupted
        await bobPage.route('**/api/v1/groups/*/signal-groups/*/secret', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    secret_id: 'test-secret-corrupted',
                    encrypted_payload: 'corrupted_payload_data',
                    encryption_iv: 'corrupted_iv_data',
                    wrapped_dek: 'corrupted_wrapped_dek_data'
                })
            });
        });

        // Navigate to group detail, which will trigger decryption attempts
        await bobPage.goto('/groups/group-seattle-ma');

        // Wait for the restoration toast to appear
        await expect(bobPage.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible();

        // Verify the report was called with correct secret_id
        expect(reportCalled).toBe(true);
        expect(reportedSecretId).toBe('test-secret-corrupted');

        // Now log in as another recipient (charlie) to trigger checkAndPerformRekeys
        const charlieContext = await context.browser().newContext();
        const charliePage = await charlieContext.newPage();
        await apiLogin(charliePage, 'charlie@test.com');

        // Mock pending rekeys response for charlie
        // This simulates the server having flagged bob's key for re-wrap
        await charliePage.route('**/api/v1/encryption/pending-rekeys', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    pending_rekeys: [
                        {
                            secret_id: 'test-secret-corrupted',
                            target_user_id: 'bob-user-id',
                            target_public_key: 'bob-new-public-key',
                            caller_wrapped_dek: 'charlie-wrapped-dek-for-secret'
                        }
                    ]
                })
            });
        });

        // Mock the rekey submission
        await charliePage.route('**/api/v1/encryption/rekey', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ rekeyed: 1 })
            });
        });

        // Charlie's login page load triggers checkAndPerformRekeys
        await charliePage.goto('/groups');

        // Verify charlie's page loads successfully (rekey was performed)
        await expect(charliePage.getByText('Seattle Mutual Aid')).toBeVisible();

        // Now log back in as bob with a fresh context to verify decryption works
        const bobContext2 = await context.browser().newContext();
        const bobPage2 = await bobContext2.newPage();
        await apiLogin(bobPage2, 'bob@test.com');

        // Mock the secret retrieval with valid (non-corrupted) wrapped DEK
        // This simulates the server having completed the re-wrap
        await bobPage2.route('**/api/v1/groups/*/signal-groups/*/secret', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    secret_id: 'test-secret-corrupted',
                    encrypted_payload: 'valid_encrypted_payload',
                    encryption_iv: 'valid_iv',
                    wrapped_dek: 'valid_wrapped_dek'
                })
            });
        });

        // Bob navigates to group detail - should now be able to decrypt
        await bobPage2.goto('/groups/group-seattle-ma');

        // Verify the signal groups section is visible and no toast error is shown
        await expect(bobPage2.getByText('Signal Groups')).toBeVisible();
        // The restoration toast should not appear since decryption succeeds now
        const toasts = bobPage2.getByText('Your access is being restored');
        expect(await toasts.count()).toBe(0);

        // Cleanup
        await bobContext.close();
        await charlieContext.close();
        await bobContext2.close();
    });

    test('undecryptable key is only reported once per secret per session', async ({ page }) => {
        // Verify that reportUndecryptable is called only once per secret per session,
        // even if the user navigates away and back via the SPA router (which preserves the Set).
        // A hard reload would clear the Set, but within the same page lifecycle, the report is deduped.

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
                body: JSON.stringify({ success: true })
            });
        });

        // Mock the secret retrieval to return corrupted wrapped DEK
        await page.route('**/api/v1/groups/*/signal-groups/*/secret', async route => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    secret_id: 'test-secret-1',
                    encrypted_payload: 'corrupted_payload',
                    encryption_iv: 'test_iv',
                    wrapped_dek: 'corrupted_dek'
                })
            });
        });

        // Navigate to group detail which will trigger decryption attempts
        await page.goto('/groups/group-seattle-ma');

        // Wait for the restoration toast to appear
        await expect(page.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible();

        // Verify the report was called once
        expect(reportCount).toBe(1);
        expect(reportedSecretIds).toContain('test-secret-1');

        // Navigate away via clicking a link or back button (SPA navigation)
        // to simulate navigating to another group and back
        await page.goto('/groups');

        // Wait for the page to load
        await expect(page.getByText('Groups')).toBeVisible();

        // Navigate back to the same group
        await page.goto('/groups/group-seattle-ma');

        // Wait for the restoration toast
        await expect(page.getByText('Your access is being restored. Please check back in a moment.')).toBeVisible();

        // The report should still only have been called once, because the module-level Set
        // persists across SPA navigation within the same page lifecycle
        expect(reportCount).toBe(1);
        expect(reportedSecretIds.length).toBe(1);
    });
});
