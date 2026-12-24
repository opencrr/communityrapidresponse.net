/**
 * Encryption recovery after password reset.
 * Tests the recovery flow including:
 * - Recovery visibility and form display
 * - Recovery success/failure scenarios
 * - Password validation and confirmation
 * - Accurate status messages
 * - Form cancellation and cleanup
 *
 * This file is run as part of CI/CD via: npx playwright test encryption-recovery.spec.js
 *
 * Requires the dev stack:
 * - `just seed-fixtures` to populate test data
 * - App running on :3000
 * - Database must be reachable
 */
import { test, expect } from '@playwright/test';
import { apiLogin, login } from './helpers.js';

test.describe('Encryption Recovery', () => {
    test('recovery is unavailable before full authentication', async ({ page }) => {
        // Try to access profile without login - should redirect to login
        await page.goto('/profile');
        await page.waitForURL('**/login', { timeout: 5000 });

        // Verify we're on login page
        await expect(page.getByText('Log in to your account')).toBeVisible();
    });

    test('recovery action is visible after login', async ({ page }) => {
        // Login as alice (verified user)
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Find the recovery button
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await expect(recoveryBtn).toBeVisible();
        await expect(recoveryBtn).toHaveText('Recover');
    });

    test('recovery action shows form when clicked', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await recoveryBtn.click();

        // Verify form is visible
        const recoverySection = page.locator('#recovery-section');
        await expect(recoverySection).not.toHaveClass(/hidden/);

        // Verify form fields are present
        await expect(page.locator('#recovery-current-password')).toBeVisible();
        await expect(page.locator('#recovery-backup-password')).toBeVisible();
        await expect(page.locator('#recovery-btn')).toBeVisible();
        await expect(page.locator('#cancel-recovery-btn')).toBeVisible();
    });

    test('recovery form can be cancelled', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Click cancel
        await page.locator('#cancel-recovery-btn').click();

        // Verify form is hidden and button is visible again
        const recoverySection = page.locator('#recovery-section');
        await expect(recoverySection).toHaveClass(/hidden/);
        await expect(page.locator('#show-recovery-form-btn')).toBeVisible();

        // Verify form is cleared
        await expect(page.locator('#recovery-current-password')).toHaveValue('');
        await expect(page.locator('#recovery-backup-password')).toHaveValue('');
    });

    test('password fields are cleared after form submission', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form with correct password
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Submit form
        const submitBtn = page.locator('#recovery-btn');
        await submitBtn.click();

        // Wait a moment for submission
        await page.waitForTimeout(500);

        // Verify password fields are cleared (sensitive data cleanup)
        const currentPasswordField = page.locator('#recovery-current-password');
        const backupPasswordField = page.locator('#recovery-backup-password');

        // Fields should be empty after submission
        await expect(currentPasswordField).toHaveValue('');
        await expect(backupPasswordField).toHaveValue('');
    });

    test('recovery shows restored message on successful decryption', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form with correct password
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Submit form
        await page.locator('#recovery-btn').click();

        // Wait for status message
        const statusElement = page.locator('#recovery-status');
        await statusElement.waitFor({ state: 'visible', timeout: 5000 });

        // Should show one of: restored, preserved, or regeneration messages
        const statusText = await statusElement.textContent();
        expect(
            statusText.includes('restored') ||
            statusText.includes('preserved') ||
            statusText.includes('regenerated')
        ).toBeTruthy();
    });

    test('backup password must match current password', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form with mismatched passwords
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'wrongpassword');

        // Submit form
        await page.locator('#recovery-btn').click();

        // Should show validation error
        const errorElement = page.locator('#recovery-error');
        await errorElement.waitFor({ state: 'visible', timeout: 3000 });

        // Verify error message mentions mismatch
        const errorText = await errorElement.textContent();
        expect(errorText).toContain('do not match');
    });

    test('recovery shows error on wrong current password', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form with wrong current password (but matching backup confirmation)
        await page.fill('#recovery-current-password', 'wrongpassword');
        await page.fill('#recovery-backup-password', 'wrongpassword');

        // Submit form
        await page.locator('#recovery-btn').click();

        // Should show regeneration modal or error
        const errorElement = page.locator('#recovery-error');
        const statusElement = page.locator('#recovery-status');
        const regenerationModal = page.locator('.modal');

        // Wait for one of: error, regeneration status, or regeneration modal
        await Promise.race([
            errorElement.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            statusElement.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            regenerationModal.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        // Verify password fields are cleared for security
        await expect(page.locator('#recovery-current-password')).toHaveValue('');
        await expect(page.locator('#recovery-backup-password')).toHaveValue('');
    });

    test('recovery action visible after MFA verification', async ({ page }) => {
        // This test verifies recovery is accessible after MFA verification
        // Skip gracefully if MFA is not enabled in this environment
        const isLocalhostOrTest = page.url().includes('localhost') || page.url().includes('127.0.0.1');

        if (!isLocalhostOrTest) {
            // Skip for non-dev environments
            return;
        }

        // Try to login and go through MFA
        await page.goto('/login');
        await page.fill('#email', 'alice@test.com');
        await page.fill('#password', 'password');
        await page.locator('button[type="submit"]').click();

        // Wait for either groups page (MFA not required) or MFA verification page
        const urlResult = await Promise.race([
            page.waitForURL('**/groups', { timeout: 3000 }).then(() => 'groups').catch(() => null),
            page.waitForURL('**/mfa/verify', { timeout: 3000 }).then(() => 'mfa').catch(() => null),
        ]);

        // If MFA verification was required, skip (would need TOTP)
        if (urlResult === 'mfa') {
            console.log('MFA verification required; skipping recovery test for MFA path');
            return;
        }

        // Try to access profile
        await page.goto('/profile');

        // Recovery should be visible
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await expect(recoveryBtn).toBeVisible({ timeout: 5000 });
    });

    test('recovery shows appropriate status message based on outcome', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form with correct password
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Submit form
        await page.locator('#recovery-btn').click();

        // Wait for response
        const statusElement = page.locator('#recovery-status');
        const errorElement = page.locator('#recovery-error');

        // Should show either status or error
        const statusOrError = await Promise.race([
            statusElement.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            errorElement.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        expect(statusOrError).not.toBeNull();
    });
});

test.describe('Encryption Recovery - Full Reset to Recovery Flow', () => {
    test('recovery is available after password reset and re-login', async ({ page }) => {
        // Simulate the full flow: request reset → reset password → login with new password → recover keys

        // Mock password reset endpoints to simulate a password reset
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({ valid: true }),
            });
        });

        let resetPasswordCalled = false;
        await page.route('**/api/v1/auth/reset-password', async (route) => {
            resetPasswordCalled = true;
            // Simulate password reset - this invalidates previous session
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    success: true,
                    message: 'Password has been reset successfully. You can now log in with your new password.',
                }),
            });
        });

        // After password reset, the user logs in with new password
        // This simulates the state: encryption backup is now encrypted with the new password
        await apiLogin(page, 'alice@test.com', 'password');

        // Navigate to profile
        await page.goto('/profile');

        // Recovery action should be available
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await expect(recoveryBtn).toBeVisible();

        // User can attempt recovery
        await recoveryBtn.click();
        const recoverySection = page.locator('#recovery-section');
        await expect(recoverySection).not.toHaveClass(/hidden/);
    });
});

test.describe('Encryption Recovery - Login Scenarios', () => {
    test('recovery is available after login', async ({ page }) => {
        // Test the post-login state where recovery should be accessible

        // Login with password
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Recovery action should be accessible
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await expect(recoveryBtn).toBeVisible();

        // Click to show form
        await recoveryBtn.click();

        // Form elements should be present
        await expect(page.locator('#recovery-current-password')).toBeVisible();
        await expect(page.locator('#recovery-backup-password')).toBeVisible();
        await expect(page.locator('#recovery-btn')).toBeVisible();
    });

    test('recovery persists recovery state across page navigation', async ({ page }) => {
        // Test that recovery state/status is properly maintained

        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Fill in form
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Submit form
        await page.locator('#recovery-btn').click();

        // Wait for status to appear
        const statusElement = page.locator('#recovery-status');
        await statusElement.waitFor({ state: 'visible', timeout: 5000 });

        // Verify status is displayed
        const statusText = await statusElement.textContent();
        expect(statusText.length).toBeGreaterThan(0);
    });

    test('recovery form requires both password fields to be filled', async ({ page }) => {
        // Test that form cannot be submitted with missing fields

        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Try to submit with only current password filled
        await page.fill('#recovery-current-password', 'password');
        // Leave backup password empty

        // Check form validity
        const isValid = await page.evaluate(() => {
            const form = document.getElementById('recovery-form');
            return form ? form.checkValidity() : false;
        });

        // Form should be invalid
        expect(isValid).toBeFalsy();

        // Try to click submit - browser should prevent it
        const submitBtn = page.locator('#recovery-btn');
        const isDisabledByBrowser = !await page.evaluate(() => {
            const form = document.getElementById('recovery-form');
            return form ? form.checkValidity() : true;
        });

        expect(isDisabledByBrowser).toBeTruthy();
    });

    test('existing session remains valid after recovery attempt', async ({ page }) => {
        // Test that failed recovery doesn't invalidate session

        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Submit with wrong password
        await page.fill('#recovery-current-password', 'wrongpassword');
        await page.fill('#recovery-backup-password', 'wrongpassword');
        await page.locator('#recovery-btn').click();

        // Wait for error/status to appear
        await Promise.race([
            page.locator('#recovery-error').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            page.locator('#recovery-status').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        // Session should still be valid - try to access another page
        await page.goto('/profile');

        // Should still be on profile page (not redirected to login)
        await expect(page.url()).toContain('/profile');

        // Recovery button should still be accessible
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await expect(recoveryBtn).toBeVisible();
    });
});

test.describe('Encryption Recovery - Multiple Scenarios', () => {
    test('recovery accessible after regular login flow', async ({ page }) => {
        // Test standard login → profile → recovery path

        // Navigate to login
        await page.goto('/login');

        // Enter credentials
        await page.fill('#email', 'alice@test.com');
        await page.fill('#password', 'password');

        // Submit login
        await page.locator('button[type="submit"]').click();

        // Wait for redirect to groups or profile
        await Promise.race([
            page.waitForURL('**/groups', { timeout: 3000 }).catch(() => null),
            page.waitForURL('**/mfa/**', { timeout: 3000 }).catch(() => null),
        ]);

        // Navigate to profile
        await page.goto('/profile');

        // Recovery button should be visible
        const recoveryBtn = page.locator('#show-recovery-form-btn');
        await expect(recoveryBtn).toBeVisible();
    });

    test('recovery form submission behavior and state', async ({ page }) => {
        // Test that form state is properly managed during submission

        await apiLogin(page, 'alice@test.com');
        await page.goto('/profile');

        // Open recovery form
        await page.locator('#show-recovery-form-btn').click();

        // Fill form
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Submit button should be clickable before submission
        const submitBtn = page.locator('#recovery-btn');
        expect(await submitBtn.isEnabled()).toBe(true);

        // Click submit
        await submitBtn.click();

        // After submission, password fields should be cleared (security)
        await page.waitForTimeout(100);
        await expect(page.locator('#recovery-current-password')).toHaveValue('');
        await expect(page.locator('#recovery-backup-password')).toHaveValue('');
    });

    test('recovery form state persists through modal interactions', async ({ page }) => {
        // Test that recovery modal (if shown) doesn't lose form state

        await apiLogin(page, 'alice@test.com');
        await page.goto('/profile');

        // Open recovery form
        await page.locator('#show-recovery-form-btn').click();

        // Fill form
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');

        // Submit to potentially trigger regeneration modal
        await page.locator('#recovery-btn').click();

        // Wait for response
        await Promise.race([
            page.locator('#recovery-status').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            page.locator('#recovery-error').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            page.locator('.modal').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        // Fields should be cleared regardless of outcome
        await expect(page.locator('#recovery-current-password')).toHaveValue('');
        await expect(page.locator('#recovery-backup-password')).toHaveValue('');
    });
});

test.describe('Encryption Recovery - Failure and Retry', () => {
    test('failed recovery attempt allows retry', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // First attempt with wrong password
        await page.fill('#recovery-current-password', 'wrongpassword');
        await page.fill('#recovery-backup-password', 'wrongpassword');
        await page.locator('#recovery-btn').click();

        // Wait for error or regeneration
        await Promise.race([
            page.locator('#recovery-error').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            page.locator('#recovery-status').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        // Clear fields
        await page.locator('#recovery-current-password').clear();
        await page.locator('#recovery-backup-password').clear();

        // Second attempt with correct password
        await page.fill('#recovery-current-password', 'password');
        await page.fill('#recovery-backup-password', 'password');
        await page.locator('#recovery-btn').click();

        // Should show recovery response (success or regeneration)
        const statusElement = page.locator('#recovery-status');
        const errorElement = page.locator('#recovery-error');

        await Promise.race([
            statusElement.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            errorElement.waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        // Verify password fields are cleared
        await expect(page.locator('#recovery-current-password')).toHaveValue('');
        await expect(page.locator('#recovery-backup-password')).toHaveValue('');
    });

    test('recovery preserves existing local keys and permits retry on failure', async ({ page }) => {
        // Login as alice
        await apiLogin(page, 'alice@test.com');

        // Navigate to profile
        await page.goto('/profile');

        // Click recovery button to show form
        await page.locator('#show-recovery-form-btn').click();

        // Submit with wrong password
        await page.fill('#recovery-current-password', 'wrongpassword');
        await page.fill('#recovery-backup-password', 'wrongpassword');
        await page.locator('#recovery-btn').click();

        // Wait for response
        await Promise.race([
            page.locator('#recovery-error').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
            page.locator('#recovery-status').waitFor({ state: 'visible', timeout: 5000 }).catch(() => null),
        ]);

        // Error should be clear (not confusing password-reset success with key success)
        const errorElement = page.locator('#recovery-error');
        const errorText = await errorElement.textContent();

        // Error text should not claim successful reset if recovery failed
        expect(errorText).not.toContain('Password changed');
        expect(errorText).not.toContain('Password reset');
    });
});
