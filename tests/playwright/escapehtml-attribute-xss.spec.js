import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';

test.describe('escapeHtml attribute XSS protection', () => {
    test('group name with double quotes in admin page does not break attribute context', async ({ page }) => {
        // This test verifies that escapeHtml properly escapes double quotes when values
        // are placed in HTML attributes (e.g., data-name)
        const maliciousName = 'Test" onmouseover="alert(\'xss\')" data-x="';

        // Mock signal groups admin API to return a group with quotes in the name
        await page.route('**/api/v1/signal-groups/admin', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    groups: [
                        {
                            id: 'group-1',
                            name: maliciousName,
                            region_id: 'region-1',
                            region_name: 'Test Region',
                            encrypted_secret: null,
                        },
                    ],
                }),
            });
        });

        // Mock communities API for getMyRegions
        await page.route('**/api/v1/communities*', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    regions: [
                        {
                            id: 'region-1',
                            name: 'Test Region',
                            type: 'neighborhood',
                        },
                    ],
                }),
            });
        });

        // Mock encryption public keys API
        await page.route('**/api/v1/encryption/public-keys*', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({}),
            });
        });

        // Login as an admin
        await apiLogin(page, 'alice@test.com');
        await page.goto('/admin/groups');

        // Wait for the group card to be rendered
        await page.waitForSelector('.group-card[data-group-id="group-1"]', { timeout: 5000 });

        // Get the group card element
        const groupCard = page.locator('.group-card[data-group-id="group-1"]').first();

        // Verify the group card exists
        await expect(groupCard).toBeVisible();

        // Assert that the data-name attribute contains the original malicious value
        // getAttribute returns the decoded attribute value, not the escaped HTML entities
        // When escapeHtml properly escapes quotes, the HTML parser decodes them back to the original
        const dataNameAttr = await groupCard.getAttribute('data-name');
        expect(dataNameAttr).toBe(maliciousName);

        // Verify no injected [onmouseover] attributes exist in the DOM
        // If the quote wasn't escaped, the injected onmouseover would break out
        const injectedElements = page.locator('[onmouseover]');
        await expect(injectedElements).toHaveCount(0);
    });
});
