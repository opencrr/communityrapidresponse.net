import { test, expect } from '@playwright/test';
import { apiLogin } from './helpers.js';

test.describe('Password reset', () => {
    test('password reset with seeded local key preserves key material', async ({ page }) => {
        // Track API calls
        let rotateCallCount = 0;
        await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
            rotateCallCount += 1;
            await route.abort();
        });

        // Mock the reset endpoints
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
            await route.fulfill({
                status: 200,
                contentType: 'application/json',
                body: JSON.stringify({
                    success: true,
                    message: 'Password has been reset successfully. You can now log in with your new password.',
                }),
            });
        });

        // Seed IndexedDB with a test keypair before reset
        const testKeypair = {
            publicKey: 'test-public-key-data',
            privateKey: 'test-private-key-data',
        };

        // Navigate to reset password with a valid token
        await page.goto('/reset-password?token=test-reset-token');

        // Seed the IndexedDB with proper schema before password reset
        const seedResult = await page.evaluate((keypair) => {
            return new Promise((resolve, reject) => {
                const request = indexedDB.open('crr-crypto', 1);
                request.onupgradeneeded = (event) => {
                    const db = event.target.result;
                    if (!db.objectStoreNames.contains('keys')) {
                        db.createObjectStore('keys', { keyPath: 'id' });
                    }
                };
                request.onsuccess = (event) => {
                    const db = event.target.result;
                    try {
                        const tx = db.transaction(['keys'], 'readwrite');
                        const store = tx.objectStore('keys');
                        store.put({
                            id: 'user-keypair',
                            publicKey: keypair.publicKey,
                            privateKey: keypair.privateKey,
                        });
                        tx.oncomplete = () => resolve(true);
                        tx.onerror = () => reject(tx.error);
                    } catch (error) {
                        reject(error);
                    }
                };
                request.onerror = () => reject(request.error);
            });
        }, testKeypair);

        // Ensure seeding was successful
        expect(seedResult).toBe(true);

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

        // Verify the button text is "Sign In"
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

        // Verify that the seeded keypair was NOT cleared from IndexedDB
        const keyAfterReset = await page.evaluate(() => {
            return new Promise((resolve, reject) => {
                const request = indexedDB.open('crr-crypto', 1);
                request.onsuccess = (event) => {
                    const db = event.target.result;
                    try {
                        const tx = db.transaction(['keys'], 'readonly');
                        const store = tx.objectStore('keys');
                        const getRequest = store.get('user-keypair');
                        getRequest.onsuccess = () => {
                            resolve(getRequest.result);
                        };
                        getRequest.onerror = () => {
                            reject(getRequest.error);
                        };
                    } catch (error) {
                        reject(error);
                    }
                };
                request.onerror = () => {
                    reject(request.error);
                };
            });
        });
        expect(keyAfterReset).toBeTruthy();
        expect(keyAfterReset.publicKey).toBe(testKeypair.publicKey);
        expect(keyAfterReset.privateKey).toBe(testKeypair.privateKey);
    });

    test('password reset succeeds without calling rotate endpoint', async ({ page, context }) => {
        // Track API calls
        let rotateCallCount = 0;
        await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
            rotateCallCount += 1;
            await route.abort();
        });

        // Mock the reset endpoints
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

        // Verify the message mentions encrypted content handling
        await expect(page.getByText(/encrypted content|encryption|keys/i)).toBeVisible();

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

    test('password reset with seeded key after login preserves key material', async ({ page }) => {
        // Track API calls
        let rotateCallCount = 0;
        await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
            rotateCallCount += 1;
            await route.abort();
        });

        // Mock the reset endpoints
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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

        // Log in first to establish a session with a fixture user
        const loginResponse = await apiLogin(page, 'alice@test.com');
        expect(loginResponse.token).toBeTruthy();

        // Navigate to reset password FIRST (to establish correct origin for IndexedDB)
        await page.goto('/reset-password?token=test-reset-token');

        // Keypair to seed as if logged in
        const testKeypair = {
            publicKey: 'test-public-key-logged-in',
            privateKey: 'test-private-key-logged-in',
        };

        // Seed the IndexedDB with proper schema as if user was logged in
        // (now that page is at localhost, not about:blank)
        const seedResult = await page.evaluate((keypair) => {
            return new Promise((resolve, reject) => {
                const request = indexedDB.open('crr-crypto', 1);
                request.onupgradeneeded = (event) => {
                    const db = event.target.result;
                    if (!db.objectStoreNames.contains('keys')) {
                        db.createObjectStore('keys', { keyPath: 'id' });
                    }
                };
                request.onsuccess = (event) => {
                    const db = event.target.result;
                    try {
                        const tx = db.transaction(['keys'], 'readwrite');
                        const store = tx.objectStore('keys');
                        store.put({
                            id: 'user-keypair',
                            publicKey: keypair.publicKey,
                            privateKey: keypair.privateKey,
                        });
                        tx.oncomplete = () => resolve(true);
                        tx.onerror = () => reject(tx.error);
                    } catch (error) {
                        reject(error);
                    }
                };
                request.onerror = () => reject(request.error);
            });
        }, testKeypair);

        // Ensure seeding was successful
        expect(seedResult).toBe(true);

        // Wait for validation to complete
        await page.waitForLoadState('networkidle');

        // Fill and submit form
        await page.fill('#new-password', 'NewPassword123456');
        await page.fill('#confirm-password', 'NewPassword123456');
        await page.click('button[type="submit"]');

        // Wait for success
        await expect(page.getByText('Password reset successful')).toBeVisible();

        // Verify rotate was not called (session was invalidated, not rotated)
        expect(rotateCallCount).toBe(0);

        // Verify that the seeded keypair was NOT cleared from IndexedDB
        const keyAfterReset = await page.evaluate(() => {
            return new Promise((resolve, reject) => {
                const request = indexedDB.open('crr-crypto', 1);
                request.onsuccess = (event) => {
                    const db = event.target.result;
                    try {
                        const tx = db.transaction(['keys'], 'readonly');
                        const store = tx.objectStore('keys');
                        const getRequest = store.get('user-keypair');
                        getRequest.onsuccess = () => {
                            resolve(getRequest.result);
                        };
                        getRequest.onerror = () => {
                            reject(getRequest.error);
                        };
                    } catch (error) {
                        reject(error);
                    }
                };
                request.onerror = () => {
                    reject(request.error);
                };
            });
        });
        expect(keyAfterReset).toBeTruthy();
        expect(keyAfterReset.publicKey).toBe(testKeypair.publicKey);
        expect(keyAfterReset.privateKey).toBe(testKeypair.privateKey);
    });

    test('password reset with logged-out user does not call rotate endpoint', async ({ page }) => {
        // Track API calls
        let rotateCallCount = 0;
        await page.route('**/api/v1/encryption/keys/rotate', async (route) => {
            rotateCallCount += 1;
            await route.abort();
        });

        // Mock the reset endpoints
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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

    test('password reset clears form fields and hides form after success', async ({ page }) => {
        let resetCallCount = 0;
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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

        // Reset attempt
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
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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

    test('success message distinguishes account recovery from encrypted-data recovery', async ({ page }) => {
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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

        // Submit form
        await page.fill('#new-password', 'NewPassword123456');
        await page.fill('#confirm-password', 'NewPassword123456');
        await page.click('button[type="submit"]');

        // Wait for success
        await expect(page.getByText('Password reset successful')).toBeVisible();

        // Verify success message mentions sign in with new password
        await expect(page.getByText('Your password has been updated. Please sign in with your new password.')).toBeVisible();

        // Verify the message includes text about encrypted content being handled separately
        await expect(page.getByText(/encrypted|recovery|keys/i)).toBeVisible();
    });

    test('invalid reset token shows error', async ({ page }) => {
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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
        await page.route('**/api/v1/auth/validate-reset-token?*', async (route) => {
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
