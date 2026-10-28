import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';

test.describe('Group Detail', () => {
    test('member sees signal groups, resources, and members', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');

        // Group info
        await expect(page.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();

        // Signal groups section
        await expect(page.getByText('Signal Groups')).toBeVisible();
        await expect(page.getByText('General Chat')).toBeVisible();
        await expect(page.getByText('Operations', { exact: true })).toBeVisible();
        await expect(page.getByText('Leadership')).toBeVisible(); // admin sees admin_only tier

        // Resources section
        await expect(page.getByText('Resources')).toBeVisible();
        await expect(page.getByText('Mutual Aid Handbook')).toBeVisible();

        // Members section
        await expect(page.getByRole('heading', { name: /Members/ })).toBeVisible();
    });

    test('admin sees Manage Group link', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');
        await expect(page.getByText('Manage Group')).toBeVisible();
    });

    test('non-admin member does not see Manage Group', async ({ page }) => {
        await apiLogin(page, 'dave@test.com');
        await page.goto('/groups/group-seattle-ma');
        // Dave is a member but not admin
        await expect(page.getByRole('heading', { name: 'Seattle Mutual Aid' })).toBeVisible();
        await expect(page.getByText('Manage Group')).not.toBeVisible();
    });

    test('non-member cannot see unlisted group', async ({ page }) => {
        await apiLogin(page, 'judy@test.com');
        await page.goto('/groups/group-secret-society');
        await expect(page.getByText('Group Not Found')).toBeVisible();
    });

    test('member sees meshtastic channels', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');
        await expect(page.getByText('Meshtastic Channels')).toBeVisible();
        await expect(page.getByText('Emergency Mesh Network')).toBeVisible();
    });

    test('unverified member sees open and member tier content', async ({ page }) => {
        await apiLogin(page, 'liam@test.com');
        await page.goto('/groups/group-open-hub');
        await expect(page.getByText('Public Chat')).toBeVisible();
        await expect(page.getByText('Members Only')).toBeVisible();
        // Should NOT see admin_only
        await expect(page.getByText('Admin Channel')).not.toBeVisible();
    });

    test('admin sees Create Signal Group button', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');
        await expect(page.getByRole('button', { name: '+ Create Signal Group' })).toBeVisible();
    });

    test('non-admin member does not see Create Signal Group button', async ({ page }) => {
        await apiLogin(page, 'dave@test.com');
        await page.goto('/groups/group-seattle-ma');
        await expect(page.getByRole('button', { name: '+ Create Signal Group' })).not.toBeVisible();
    });

    test('admin can open Create Signal Group modal', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');
        await page.getByRole('button', { name: '+ Create Signal Group' }).click();
        await expect(page.getByText('Create Signal Group')).toBeVisible();
        await expect(page.getByLabel('Chat Name')).toBeVisible();
        // invite link field hidden for open tier by default
        await expect(page.getByLabel('Signal Invite Link')).not.toBeVisible();
    });

    test('invite link field shown when restricted tier selected', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');
        await page.getByRole('button', { name: '+ Create Signal Group' }).click();
        await page.getByLabel('Admin Only').check();
        await expect(page.getByLabel('Signal Invite Link')).toBeVisible();
    });

    test('admin can create an open signal group', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');
        await page.goto('/groups/group-seattle-ma');
        await page.getByRole('button', { name: '+ Create Signal Group' }).click();
        await page.getByLabel('Chat Name').fill('New Open Chat');
        // open tier is default; no invite link required
        await page.getByRole('button', { name: 'Create' }).click();
        await expect(page.getByText('Signal group created.')).toBeVisible();
        await expect(page.getByText('New Open Chat')).toBeVisible();
    });

    test('resource with quote in URL renders safely with normalized href', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');

        // Mock the resources API to return a resource with a quote in the URL
        await page.route('**/api/v1/groups/group-seattle-ma/resources', async route => {
            if (route.request().method() === 'GET') {
                await route.fulfill({
                    status: 200,
                    contentType: 'application/json',
                    body: JSON.stringify({
                        resources: [
                            {
                                id: 'test-quote-url',
                                title: 'Quote in URL',
                                url: 'https://example.com/page?q="style="background:red',
                                description: 'Test resource with quote',
                                access_tier: 'open'
                            }
                        ]
                    })
                });
            } else {
                await route.continue();
            }
        });

        await page.goto('/groups/group-seattle-ma');

        // Wait for resources to load
        await expect(page.getByText('Resources')).toBeVisible();
        await expect(page.getByText('Quote in URL')).toBeVisible();

        // Find the link with this resource
        const resourceLink = page.locator('a.resource-item__url').first();
        await expect(resourceLink).toBeVisible();

        // Verify the href is normalized (quotes are percent-encoded)
        const href = await resourceLink.getAttribute('href');
        expect(href).toBe('https://example.com/page?q=%22style=%22background:red');

        // Verify no style attribute was injected
        const style = await resourceLink.getAttribute('style');
        expect(style).toBeNull();
    });

    test('javascript: URLs are not rendered as links', async ({ page }) => {
        await apiLogin(page, 'alice@test.com');

        // Mock the resources API to return a resource with a javascript: URL
        await page.route('**/api/v1/groups/group-seattle-ma/resources', async route => {
            if (route.request().method() === 'GET') {
                await route.fulfill({
                    status: 200,
                    contentType: 'application/json',
                    body: JSON.stringify({
                        resources: [
                            {
                                id: 'test-js-url',
                                title: 'Javascript URL',
                                url: 'javascript:alert(1)',
                                description: 'Test resource with javascript URL',
                                access_tier: 'open'
                            }
                        ]
                    })
                });
            } else {
                await route.continue();
            }
        });

        await page.goto('/groups/group-seattle-ma');

        // Wait for resources to load
        await expect(page.getByText('Resources')).toBeVisible();
        await expect(page.getByText('Javascript URL', { exact: true })).toBeVisible();

        // The javascript: URL should be rendered as a span, not a link
        const resourceSpan = page.locator('span.resource-item__url:has-text("javascript:alert(1)")');
        await expect(resourceSpan).toBeVisible();

        // Verify there's no anchor tag for this URL
        const resourceLink = page.locator('a.resource-item__url:has-text("javascript:alert(1)")');
        await expect(resourceLink).not.toBeVisible();
    });

    test('user can join group via invite token with JSON body', async ({ page }) => {
        // Set up interception to capture the join request
        let capturedJoinRequest = null;
        await page.route('**/api/v1/groups/join', async route => {
            const request = route.request();
            if (request.method() === 'POST') {
                capturedJoinRequest = {
                    method: request.method(),
                    url: request.url(),
                    postData: await request.postDataJSON()
                };
                // Continue the real request to the backend
                await route.continue();
            } else {
                await route.continue();
            }
        });

        await apiLogin(page, 'bob@test.com');

        // Navigate to a group detail page where the user is not yet a member
        // Using the first available group from browse
        const groupsPage = await page.goto('/groups/browse');
        await expect(page).toHaveURL('/groups/browse');

        // Get the first group's ID from the browse page
        const firstGroupLink = page.locator('a[href*="/groups/"]').first();
        const href = await firstGroupLink.getAttribute('href');
        const groupId = href?.split('/').pop();

        if (!groupId) {
            throw new Error('Could not find a group to test with');
        }

        // Navigate to the group detail page
        await page.goto(`/groups/${groupId}`);
        await expect(page).toHaveURL(new RegExp(`/groups/${groupId}`));

        // Fill in the invite token input and click join
        const inviteToken = 'test-invite-token-' + Date.now();
        const tokenInput = page.locator('#invite-token-input');
        const joinBtn = page.locator('#join-via-link-btn');

        // Only proceed if the join section is visible (user is not already a member)
        if (await tokenInput.isVisible()) {
            await tokenInput.fill(inviteToken);

            // Intercept the response to mock success
            await page.route('**/api/v1/groups/join', async route => {
                if (route.request().method() === 'POST') {
                    await route.fulfill({
                        status: 200,
                        contentType: 'application/json',
                        body: JSON.stringify({
                            group_id: groupId,
                            name: 'Test Group',
                            message: 'Successfully joined group'
                        })
                    });
                } else {
                    await route.continue();
                }
            });

            await joinBtn.click();

            // Wait for success toast to appear
            const successToast = page.locator('text=You have joined the group');
            await expect(successToast).toBeVisible({ timeout: 5000 });

            // Verify the captured request
            expect(capturedJoinRequest).toBeTruthy();
            expect(capturedJoinRequest.method).toBe('POST');
            expect(capturedJoinRequest.url).toContain('/api/v1/groups/join');
            expect(capturedJoinRequest.url).not.toContain(inviteToken); // Token should not be in URL
            expect(capturedJoinRequest.postData).toEqual({ token: inviteToken });
        }
    });
});
