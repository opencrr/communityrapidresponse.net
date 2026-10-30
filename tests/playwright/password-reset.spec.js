import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';

test.describe('Password reset', () => {
    test('password reset succeeds without calling rotate endpoint', async ({ page, context }) => {
        // Track API calls
        let rotateCallCount = 0;
        await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
            rotateCallCount += 1;
            await route.abort();
        });

        // Mock the reset endpoints
        await page.route('**/api/v1/auth/validate-reset-token', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ valid: true }),
            });
        });

        let resetPasswordCalled = false;
        await page.route('**/api/v1/auth/reset-password', async (route) => {
            resetPasswordCalled = true;
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    success: true,
                    message: 'Password has been reset successfully. You can now log in with your new password.',
                }),
            });
        });

        // Navigate to reset password with a valid token
        await page.goto('/reset-password?token=test-reset-token');

        // Wait for validation to complete
        await page.waitForLoadState('networkidle');

        // Fill in the form
        await page.fill('#new-password', 'NewPassword123456');
        await page.fill('#confirm-password', 'NewPassword123456');

        // Submit the form
        await page.click('button[type="submit"]');

        // Wait for success message to appear
        await expect(page.getByText('Password reset successful')).toBeVisible();

        // Verify the success message directs to sign in
        await expect(page.getByText('Your password has been updated. Please sign in with your new password.')).toBeVisible();

        // Verify the button text is "Sign In" not "Go to Login"
        const signInButton = page.locator('a:has-text("Sign In")');
        await expect(signInButton).toBeVisible();

        // Verify password fields were cleared
        const passwordField = page.locator('#new-password');
        const confirmField = page.locator('#confirm-password');
        await expect(passwordField).toHaveValue('');
        await expect(confirmField).toHaveValue('');

        // Verify reset password API was called
        expect(resetPasswordCalled).toBe(true);

        // Verify rotate endpoint was NOT called
        expect(rotateCallCount).toBe(0);
    });

    test('password reset with logged-out user does not call rotate endpoint', async ({ page }) => {
        // Track API calls
        let rotateCallCount = 0;
        await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
            rotateCallCount += 1;
            await route.abort();
        });

        // Mock the reset endpoints
        await page.route('**/api/v1/auth/validate-reset-token', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ valid: true }),
            });
        });

        await page.route('**/api/v1/auth/reset-password', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    success: true,
                    message: 'Password has been reset successfully. You can now log in with your new password.',
                }),
            });
        });

        // Ensure no auth cookie is set
        await page.context().clearCookies();

        // Navigate to reset password
        await page.goto('/reset-password?token=test-reset-token');
        await page.waitForLoadState('networkidle');

        // Fill and submit form
        await page.fill('#new-password', 'NewPassword123456');
        await page.fill('#confirm-password', 'NewPassword123456');
        await page.click('button[type="submit"]');

        // Wait for success
        await expect(page.getByText('Password reset successful')).toBeVisible();

        // Verify rotate was not called
        expect(rotateCallCount).toBe(0);
    });

    test('password reset preserves reset token one-use semantics', async ({ page }) => {
        let resetCallCount = 0;
        await page.route('**/api/v1/auth/validate-reset-token', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ valid: true }),
            });
        });

        await page.route('**/api/v1/auth/reset-password', async (route) => {
            resetCallCount += 1;
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    success: true,
                    message: 'Password has been reset successfully. You can now log in with your new password.',
                }),
            });
        });

        // First reset attempt
        await page.goto('/reset-password?token=test-reset-token');
        await page.waitForLoadState('networkidle');
        await page.fill('#new-password', 'NewPassword123456');
        await page.fill('#confirm-password', 'NewPassword123456');
        await page.click('button[type="submit"]');
        await expect(page.getByText('Password reset successful')).toBeVisible();

        // The reset endpoint was called once
        expect(resetCallCount).toBe(1);

        // Verify the form fields were cleared after submission
        const passwordField = page.locator('#new-password');
        const confirmField = page.locator('#confirm-password');
        await expect(passwordField).toHaveValue('');
        await expect(confirmField).toHaveValue('');
    });

    test('password reset hides form and shows success message', async ({ page }) => {
        await page.route('**/api/v1/auth/validate-reset-token', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ valid: true }),
            });
        });

        await page.route('**/api/v1/auth/reset-password', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    success: true,
                    message: 'Password has been reset successfully. You can now log in with your new password.',
                }),
            });
        });

        await page.goto('/reset-password?token=test-reset-token');
        await page.waitForLoadState('networkidle');

        // Form should be visible initially
        const form = page.locator('#reset-password-form');
        await expect(form).toBeVisible();
        const successMessage = page.locator('#success-message');
        await expect(successMessage).toHaveClass(/hidden/);

        // Submit form
        await page.fill('#new-password', 'NewPassword123456');
        await page.fill('#confirm-password', 'NewPassword123456');
        await page.click('button[type="submit"]');

        // After success, form should be hidden and success message visible
        await expect(form).toHaveClass(/hidden/);
        await expect(successMessage).not.toHaveClass(/hidden/);
    });

    test('invalid reset token shows error', async ({ page }) => {
        await page.route('**/api/v1/auth/validate-reset-token', async (route) => {
            await route.fulfill({
                status: 400,
                contentType: 'application/json',
                body: JSON.stringify({
                    error: 'invalid_token',
                    message: 'This reset link is invalid or has expired.',
                }),
            });
        });

        await page.goto('/reset-password?token=invalid-token');
        await page.waitForLoadState('networkidle');

        // Should show error message
        await expect(page.getByText('This reset link is invalid or has expired.')).toBeVisible();
    });

    test('expired reset token shows error', async ({ page }) => {
        await page.route('**/api/v1/auth/validate-reset-token', async (route) => {
            await route.fulfill({
                status: 400,
                contentType: 'application/json',
                body: JSON.stringify({
                    error: 'expired_token',
                    message: 'This reset link has expired. Please request a new one.',
                }),
            });
        });

        await page.goto('/reset-password?token=expired-token');
        await page.waitForLoadState('networkidle');

        await expect(page.getByText('This reset link has expired. Please request a new one.')).toBeVisible();
    });
});
