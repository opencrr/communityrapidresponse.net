/**
 * User profile page
 * Shows account info, verification status, verified regions, and account settings.
 */

import { getUser, getVerificationStatus, isPostcardVerified, isVouchVerified } from '../utils/store.js';
import { getCurrentUser, getDeletionWarnings, deleteAccount } from '../api/auth.js';
import { getVerificationStatus as getVerificationStatusAPI } from '../api/verification.js';
import { getMyRegions } from '../api/regions.js';
import { ApiError } from '../api/client.js';
import toast from '../components/toast.js';
import * as modal from '../components/modal.js';
import { navigate } from '../app.js';
import {
    recoverEncryptionAfterPasswordReset,
    regenerateEncryptionKeysAfterReset,
    getKeyCounter,
    keepMatchingLocalKey,
} from '../crypto/index.js';
import {
    withKeyLock,
    keyLocksAvailable,
    storeInIndexedDBHoldingLock,
    addUserIdToStoredKeyHoldingLock,
} from '../crypto/keyManager.js';
import { checkAndPerformRekeys } from '../crypto/rekey.js';
import { changePasswordWithBackup } from '../crypto/passwordChange.js';
import { describeRecoveryOutcome, describeRegenerationOutcome, describePendingStatus } from '../crypto/recoveryOutcome.js';
import { getKeys, getKeyStatus } from '../api/encryption.js';
import { escapeHtml } from '../utils/html.js';
import { mountEncryptionKeysSection } from './encryptionKeysSection.js';

// Password held only while the key-regeneration confirmation is open; cleared on every exit path.
let heldRecoveryPassword = null;
let regenerationModalOpen = false;

/**
 * Render the profile page
 * @param {HTMLElement} container - Container element to render into
 */
export async function render(container) {
    // Fetch fresh user data so we get created_at and last_login
    await getCurrentUser();
    const user = getUser();
    const postcardVerified = isPostcardVerified();

    // Fetch detailed verification status from API (for pending postcard info)
    let verificationDetail = null;
    try {
        verificationDetail = await getVerificationStatusAPI();
    } catch (error) {
        console.error('Failed to fetch verification status:', error);
    }

    // Fetch user's regions
    let regions = [];
    try {
        regions = await getMyRegions();
    } catch (error) {
        console.error('Failed to fetch regions:', error);
    }

    const formatDate = (dateString) => {
        if (!dateString) return 'Never';
        const date = new Date(dateString);
        return date.toLocaleDateString(undefined, {
            year: 'numeric',
            month: 'long',
            day: 'numeric',
        });
    };

    container.innerHTML = `
        <div class="page">
            <div class="page__container" style="max-width: 640px;">
                <div class="page__header">
                    <h1 class="page__title">Profile</h1>
                </div>

                <section class="profile-section profile-section--first">
                    <h2>Account</h2>
                    <dl class="profile-info-grid">
                        <dt>Username</dt>
                        <dd>${escapeHtml(user?.username || '')}</dd>

                        <dt>Email</dt>
                        <dd>${escapeHtml(user?.email || '')}</dd>

                        <dt>Member Since</dt>
                        <dd>${formatDate(user?.created_at)}</dd>

                        <dt>Last Login</dt>
                        <dd>${formatDate(user?.last_login)}</dd>
                    </dl>
                </section>

                <section class="profile-section">
                    <h2>Address Verification</h2>
                    ${renderVerificationSection(postcardVerified, verificationDetail)}
                </section>

                <section class="profile-section">
                    <h2>Verified Regions</h2>
                    ${renderRegionsSection(regions)}
                </section>

                <section class="profile-section hidden" id="encryption-keys-section"></section>

                <section class="profile-section">
                    <h2>Account Settings</h2>
                    ${renderSettingsSection()}
                </section>
            </div>
        </div>
    `;

    bindEventHandlers();
    await mountEncryptionKeysSection(container.querySelector('#encryption-keys-section'));
    await refreshPendingStatus();
}

/**
 * Render the verification status section
 * @param {boolean} postcardVerified - Whether user is postcard verified
 * @param {Object|null} verificationDetail - Detailed verification status from API
 * @returns {string} HTML string
 */
function renderVerificationSection(postcardVerified, verificationDetail) {
    const hasPendingPostcard = verificationDetail?.pending_request;

    if (postcardVerified) {
        return `
            <div class="verification-badge verification-badge--verified">
                &#10003; Address Verified
            </div>
        `;
    }

    if (hasPendingPostcard) {
        const postcardRef = verificationDetail?.postcard_ref;
        const refHtml = postcardRef
            ? `<p style="margin-top: var(--space-2); font-size: var(--font-size-sm); color: var(--color-gray-600);">
                   Look for <strong>REF: ${escapeHtml(postcardRef)}</strong> on your postcard.
               </p>`
            : '';

        return `
            <div class="verification-badge verification-badge--pending">
                &#9993; Postcard Sent
            </div>
            <p style="margin-top: var(--space-3); color: var(--color-gray-700);">
                Your verification postcard has been mailed. Enter your verification code when it arrives.
            </p>
            ${refHtml}
            <div style="margin-top: var(--space-4);">
                <a href="/verify" class="btn btn--primary btn--sm" data-link>Enter Verification Code</a>
            </div>
        `;
    }

    // Not verified, no pending request
    return `
        <div class="verification-badge verification-badge--unverified">
            Not Verified
        </div>
        <p style="margin-top: var(--space-3); color: var(--color-gray-700);">
            Verify your address to create groups and become a group admin.
        </p>
        <div style="margin-top: var(--space-4);">
            <a href="/verify" class="btn btn--primary btn--sm" data-link>Verify Your Address</a>
        </div>
    `;
}

/**
 * Render the verified regions section
 * @param {Array} regions - User's regions
 * @returns {string} HTML string
 */
function renderRegionsSection(regions) {
    if (!regions || regions.length === 0) {
        return `
            <p style="color: var(--color-gray-600);">
                No verified regions. Verify an address to get started.
            </p>
            <div style="margin-top: var(--space-3);">
                <a href="/verify" class="btn btn--outline btn--sm" data-link>Verify New Address</a>
            </div>
        `;
    }

    const regionItems = regions.map(region => `
        <div class="region-item">
            <div>
                <span class="region-item__name">${escapeHtml(region.name)}</span>
                <span class="region-item__type">${escapeHtml(formatRegionType(region.type || region.region_type))}</span>
            </div>
        </div>
    `).join('');

    return `
        <div class="region-list">
            ${regionItems}
        </div>
        <div style="margin-top: var(--space-4);">
            <a href="/verify" class="btn btn--outline btn--sm" data-link>Verify New Address</a>
        </div>
    `;
}

/**
 * Render the account settings section
 * @returns {string} HTML string
 */
function renderSettingsSection() {
    return `
        <div class="profile-settings-list">
            <div class="profile-settings-item">
                <div>
                    <strong>Change Password</strong>
                    <p class="profile-settings-desc">Update your account password.</p>
                </div>
                <button type="button" class="btn btn--outline btn--sm" id="show-password-form-btn">Change</button>
            </div>
            <div id="change-password-section" class="hidden" style="margin-top: var(--space-4);">
                <form id="change-password-form">
                    <div class="form-group">
                        <label for="current-password" class="form-label form-label--required">Current Password</label>
                        <input
                            type="password"
                            id="current-password"
                            name="current_password"
                            class="form-input"
                            required
                            autocomplete="current-password"
                        >
                    </div>
                    <div class="form-group">
                        <label for="new-password" class="form-label form-label--required">New Password</label>
                        <input
                            type="password"
                            id="new-password"
                            name="new_password"
                            class="form-input"
                            required
                            minlength="12"
                            autocomplete="new-password"
                        >
                        <p class="form-hint">Minimum 12 characters</p>
                    </div>
                    <div class="form-group">
                        <label for="confirm-password" class="form-label form-label--required">Confirm New Password</label>
                        <input
                            type="password"
                            id="confirm-password"
                            name="confirm_password"
                            class="form-input"
                            required
                            minlength="12"
                            autocomplete="new-password"
                        >
                    </div>
                    <div id="password-error" class="form-error hidden"></div>
                    <div style="display: flex; gap: var(--space-2);">
                        <button type="submit" class="btn btn--primary btn--sm" id="change-password-btn">
                            Change Password
                        </button>
                        <button type="button" class="btn btn--ghost btn--sm" id="cancel-password-btn">
                            Cancel
                        </button>
                    </div>
                </form>
            </div>

            <div class="profile-settings-item">
                <div>
                    <strong>Recover Encrypted Links</strong>
                    <p class="profile-settings-desc">After a password reset, restore your encryption key in this browser so encrypted group links can open.</p>
                </div>
                <button type="button" class="btn btn--outline btn--sm" id="show-recovery-form-btn">Recover</button>
            </div>
            <div id="encryption-pending-status" class="profile-settings-panel hidden" role="status">
                <div class="alert alert--info">
                    <div class="alert__content">
                        <p><strong>Encrypted links pending</strong></p>
                        <p id="encryption-pending-text"></p>
                    </div>
                </div>
            </div>
            <div id="recovery-result" class="profile-settings-panel hidden" role="status"></div>
            <div id="recovery-section" class="profile-settings-panel hidden">
                <form id="recovery-form">
                    <p class="form-hint">
                        Enter your current account password. It is used only in this browser to unlock your
                        encryption key backup, or to protect it again, and it is not stored.
                    </p>
                    <div class="form-group">
                        <label for="recovery-password" class="form-label form-label--required">Current Password</label>
                        <input
                            type="password"
                            id="recovery-password"
                            name="recovery_password"
                            class="form-input"
                            required
                            autocomplete="current-password"
                        >
                    </div>
                    <div class="form-group">
                        <label for="recovery-password-confirm" class="form-label form-label--required">Confirm Current Password</label>
                        <input
                            type="password"
                            id="recovery-password-confirm"
                            name="recovery_password_confirm"
                            class="form-input"
                            required
                            autocomplete="current-password"
                        >
                        <p class="form-hint">Entering it twice prevents a typo from protecting your backup with a password you don't know.</p>
                    </div>
                    <div id="recovery-error" class="form-error hidden"></div>
                    <div class="profile-settings-actions">
                        <button type="submit" class="btn btn--primary btn--sm" id="recovery-btn">
                            Recover
                        </button>
                        <button type="button" class="btn btn--ghost btn--sm" id="cancel-recovery-btn">
                            Cancel
                        </button>
                    </div>
                </form>
            </div>

            <div class="profile-settings-item">
                <div>
                    <strong>Multi-Factor Authentication</strong>
                    <p class="profile-settings-desc">Manage your MFA settings.</p>
                </div>
                <a href="/mfa/setup" class="btn btn--outline btn--sm" data-link>Setup</a>
            </div>
        </div>

        <div class="danger-zone">
            <h3>Delete Account</h3>
            <p>
                Deleting your account will permanently remove all your data.
                This cannot be undone. You will lose access to all groups,
                connections, and verification status.
            </p>
            <button type="button" class="btn btn--danger btn--sm" id="delete-account-btn">
                Delete My Account
            </button>
        </div>
    `;
}

/**
 * Format region type for display
 * @param {string} regionType - Raw region type
 * @returns {string} Formatted type
 */
function formatRegionType(regionType) {
    if (!regionType) return '';
    const typeMap = {
        state: 'State',
        county: 'County',
        city: 'City',
        locality: 'Locality',
        neighborhood: 'Neighborhood',
        city_block: 'City Block',
    };
    return typeMap[regionType] || regionType;
}

/**
 * Bind all event handlers for the profile page
 */
function bindEventHandlers() {
    // Show/hide password form
    const showPasswordBtn = document.getElementById('show-password-form-btn');
    const cancelPasswordBtn = document.getElementById('cancel-password-btn');
    const passwordSection = document.getElementById('change-password-section');

    if (showPasswordBtn && passwordSection) {
        showPasswordBtn.addEventListener('click', () => {
            passwordSection.classList.remove('hidden');
            showPasswordBtn.classList.add('hidden');
            document.getElementById('current-password')?.focus();
        });
    }

    if (cancelPasswordBtn && passwordSection && showPasswordBtn) {
        cancelPasswordBtn.addEventListener('click', () => {
            passwordSection.classList.add('hidden');
            showPasswordBtn.classList.remove('hidden');
            document.getElementById('change-password-form')?.reset();
            const errorEl = document.getElementById('password-error');
            if (errorEl) {
                errorEl.classList.add('hidden');
                errorEl.textContent = '';
            }
        });
    }

    // Change password form
    const passwordForm = document.getElementById('change-password-form');
    if (passwordForm) {
        passwordForm.addEventListener('submit', handleChangePassword);
    }

    // Encrypted-link recovery form
    const showRecoveryBtn = document.getElementById('show-recovery-form-btn');
    const cancelRecoveryBtn = document.getElementById('cancel-recovery-btn');
    const recoverySection = document.getElementById('recovery-section');

    if (showRecoveryBtn && recoverySection) {
        showRecoveryBtn.addEventListener('click', () => {
            recoverySection.classList.remove('hidden');
            showRecoveryBtn.classList.add('hidden');
            document.getElementById('recovery-password')?.focus();
        });
    }

    if (cancelRecoveryBtn && recoverySection && showRecoveryBtn) {
        cancelRecoveryBtn.addEventListener('click', () => {
            recoverySection.classList.add('hidden');
            showRecoveryBtn.classList.remove('hidden');
            document.getElementById('recovery-form')?.reset();
            setRecoveryError('');
        });
    }

    const recoveryForm = document.getElementById('recovery-form');
    if (recoveryForm) {
        recoveryForm.addEventListener('submit', handleRecovery);
    }

    // Delete account button
    const deleteButton = document.getElementById('delete-account-btn');
    if (deleteButton) {
        deleteButton.addEventListener('click', handleDeleteAccount);
    }
}

/**
 * Show or hide the authoritative count of encrypted links still waiting to be re-shared.
 * Recomputed from the server on every render, so it stays until the links are usable.
 */
async function refreshPendingStatus() {
    let pendingCount = 0;
    try {
        const status = await getKeyStatus();
        pendingCount = status?.pending_secrets || 0;
    } catch (error) {
        console.error('Failed to fetch encryption key status:', error);
        return;
    }

    const statusEl = document.getElementById('encryption-pending-status');
    const textEl = document.getElementById('encryption-pending-text');
    if (!statusEl || !textEl) return;

    const text = describePendingStatus(pendingCount);
    textEl.textContent = text || '';
    statusEl.classList.toggle('hidden', !text);
}

/**
 * Show an outcome message under the recovery action.
 * @param {{tone: string, title: string, detail: string}|null} outcome
 */
function showRecoveryResult(outcome) {
    const resultEl = document.getElementById('recovery-result');
    if (!resultEl) return;

    if (!outcome) {
        resultEl.classList.add('hidden');
        resultEl.innerHTML = '';
        delete resultEl.dataset.tone;
        return;
    }

    const toneClass = {
        success: 'alert--success',
        warning: 'alert--warning',
        error: 'alert--danger',
        info: 'alert--info',
    }[outcome.tone] || 'alert--info';
    resultEl.dataset.tone = outcome.tone;
    resultEl.innerHTML = `
        <div class="alert ${toneClass}">
            <div class="alert__content">
                <p><strong>${escapeHtml(outcome.title)}</strong></p>
                <p>${escapeHtml(outcome.detail)}</p>
            </div>
        </div>
    `;
    resultEl.classList.remove('hidden');
}

function setRecoveryError(message) {
    const errorEl = document.getElementById('recovery-error');
    if (!errorEl) return;
    errorEl.textContent = message;
    errorEl.classList.toggle('hidden', !message);
}

function setRecoveryBusy(busy) {
    const button = document.getElementById('recovery-btn');
    if (!button) return;
    button.disabled = busy;
    button.classList.toggle('btn--loading', busy);
}

/**
 * Collapse the form after the attempt reached a final outcome.
 */
function closeRecoveryForm() {
    document.getElementById('recovery-section')?.classList.add('hidden');
    document.getElementById('show-recovery-form-btn')?.classList.remove('hidden');
}

/**
 * GET /encryption/keys answers 404 when the account has no backup; report that to the
 * recovery helper as "no backup" rather than as a failed request.
 */
async function getKeysOrNull(headers) {
    try {
        return await getKeys(headers);
    } catch (error) {
        if (error instanceof ApiError && error.status === 404) {
            return null;
        }
        throw error;
    }
}

/**
 * Handle the recovery form. The full session cookie authorizes the key API calls and the server
 * checks the password against the account before changing anything. The password is read once,
 * the fields are cleared immediately, and the value lives only for this attempt.
 * @param {Event} event - Submit event
 */
async function handleRecovery(event) {
    event.preventDefault();

    const form = event.target;
    let password = form.recovery_password.value;
    const confirmation = form.recovery_password_confirm.value;
    form.reset();

    setRecoveryError('');
    showRecoveryResult(null);

    if (!password) {
        setRecoveryError('Enter your current password.');
        return;
    }
    if (password !== confirmation) {
        password = null;
        setRecoveryError('The passwords do not match. Nothing was changed; enter your current password twice.');
        return;
    }

    setRecoveryBusy(true);
    let awaitingConfirmation = false;
    try {
        // Read before the first request so a logout or account switch meanwhile refuses the local write.
        const counter = await getKeyCounter();
        const result = await recoverEncryptionAfterPasswordReset(password, { getKeys: getKeysOrNull, counter });

        if (result.status === 'regeneration-required') {
            awaitingConfirmation = true;
            confirmRegeneration(password);
            return;
        }

        showRecoveryResult(describeRecoveryOutcome(result));
        if (result.status !== 'failure') {
            closeRecoveryForm();
        }
        if (result.localStored && result.status !== 'failure') {
            checkAndPerformRekeys().catch(err => console.error('Background re-key check failed:', err));
        }
        await refreshPendingStatus();
    } finally {
        password = null;
        if (!awaitingConfirmation) {
            setRecoveryBusy(false);
        }
    }
}

/**
 * Ask for explicit consent before replacing the account keys.
 * @param {string} password - held until the user confirms or cancels
 */
function confirmRegeneration(password) {
    heldRecoveryPassword = password;
    regenerationModalOpen = true;

    const cancelRegeneration = () => {
        heldRecoveryPassword = null;
        regenerationModalOpen = false;
        setRecoveryBusy(false);
        showRecoveryResult({
            tone: 'info',
            title: 'Nothing was changed',
            detail: 'Your keys and key backup were left as they were. Check your password and try again whenever you are ready.',
        });
    };

    modal.showModal({
        title: 'Generate new encryption keys?',
        closeOnBackdrop: false,
        content: `
            <div id="regenerate-keys-dialog">
                <p>Your encryption key backup could not be unlocked with the password you entered, and this browser has no usable copy of your key.</p>
                <p>If you may have mistyped your password, cancel and try again. Nothing has been changed yet.</p>
                <p>If you're sure the password is correct, for example because your backup was protected by your password from before the reset, you can generate new keys. Your old key backup will be replaced and can't be used again.</p>
                <p>With new keys, encrypted links shared with you stay unavailable until another eligible member of each group or connection opens the app and re-shares access with you. This can take time, and a link stays unavailable while no eligible member is active.</p>
            </div>
        `,
        actions: [
            {
                label: 'Cancel',
                type: 'secondary',
                onClick: cancelRegeneration,
            },
            {
                label: 'Generate New Keys',
                type: 'danger',
                onClick: () => {
                    const heldPassword = heldRecoveryPassword;
                    heldRecoveryPassword = null;
                    regenerationModalOpen = false;
                    runRegeneration(heldPassword);
                },
            },
        ],
        // Escape or the close button: treat as cancel unless an action already ran.
        onClose: () => {
            if (regenerationModalOpen) {
                cancelRegeneration();
            }
        },
    });
}

/**
 * Rotate keys after explicit consent and report exactly what happened.
 * @param {string} password
 */
async function runRegeneration(password) {
    showRecoveryResult({
        tone: 'info',
        title: 'Generating new keys…',
        detail: 'Keep this page open until this finishes.',
    });
    try {
        const userId = getUser()?.id;
        if (!keyLocksAvailable()) {
            showRecoveryResult({
                tone: 'info',
                title: 'Nothing was changed',
                detail: 'This browser cannot safely coordinate key changes between tabs, so no new keys were created.',
            });
            return;
        }
        let outcome;
        try {
            // The lock is held from the local-record check through the rotate and the local store.
            outcome = await withKeyLock(async () => {
                const counter = await getKeyCounter();
                // The rotation is only accepted against the backup it was prepared from.
                let previousBackup = null;
                try {
                    previousBackup = await getKeysOrNull({ 'X-Expected-User-ID': userId });
                } catch (error) {
                    console.error('Failed to read the key backup before regenerating:', error);
                }
                if (previousBackup && previousBackup.public_key) {
                    const local = await keepMatchingLocalKey(userId, previousBackup.public_key, counter, {
                        addUserIdToStoredKey: addUserIdToStoredKeyHoldingLock,
                    });
                    if (local.status === 'kept') {
                        return { kept: true };
                    }
                    if (local.status !== 'none') {
                        return { failed: true };
                    }
                }
                return regenerateEncryptionKeysAfterReset(password, {
                    previousBackup,
                    counter,
                    userId,
                    storeInIndexedDB: storeInIndexedDBHoldingLock,
                });
            });
        } catch (error) {
            console.error('Key regeneration failed:', error);
            outcome = { failed: true };
        }
        password = null;
        if (outcome.kept) {
            showRecoveryResult({
                tone: 'info',
                title: 'Nothing was changed',
                detail: 'This browser already has a working copy of your key, so no new keys were created.',
            });
            closeRecoveryForm();
        } else if (outcome.failed) {
            showRecoveryResult({
                tone: 'info',
                title: 'Nothing was changed',
                detail: 'We could not check this browser\'s saved key, so no new keys were created. Please try again.',
            });
        } else {
            showRecoveryResult(describeRegenerationOutcome(outcome));
            if (outcome.status === 'rekey-pending') {
                closeRecoveryForm();
            }
        }
        await refreshPendingStatus();
    } finally {
        password = null;
        setRecoveryBusy(false);
    }
}

/**
 * Handle change password form submission
 * @param {Event} event - Submit event
 */
async function handleChangePassword(event) {
    event.preventDefault();

    const form = event.target;
    const submitButton = document.getElementById('change-password-btn');
    const errorElement = document.getElementById('password-error');

    const currentPassword = form.current_password.value;
    const newPassword = form.new_password.value;
    const confirmPassword = form.confirm_password.value;

    // Clear previous error
    errorElement.classList.add('hidden');
    errorElement.textContent = '';

    if (newPassword !== confirmPassword) {
        errorElement.textContent = 'New passwords do not match.';
        errorElement.classList.remove('hidden');
        return;
    }

    if (newPassword.length < 12) {
        errorElement.textContent = 'New password must be at least 12 characters.';
        errorElement.classList.remove('hidden');
        return;
    }

    submitButton.disabled = true;
    submitButton.classList.add('btn--loading');

    try {
        const result = await changePasswordWithBackup({
            currentPassword,
            newPassword,
            userId: getUser()?.id,
        });

        if (result.status !== 'changed') {
            errorElement.textContent = result.message;
            errorElement.classList.remove('hidden');
            return;
        }

        toast.success('Password changed successfully');
        form.reset();

        // Collapse the form back
        const passwordSection = document.getElementById('change-password-section');
        const showPasswordBtn = document.getElementById('show-password-form-btn');
        if (passwordSection) passwordSection.classList.add('hidden');
        if (showPasswordBtn) showPasswordBtn.classList.remove('hidden');
    } catch (error) {
        let errorMessage = 'An error occurred. Please try again.';

        if (error instanceof ApiError) {
            if (error.status === 401) {
                errorMessage = 'Current password is incorrect.';
            } else if (error.message) {
                errorMessage = error.message;
            }
        }

        errorElement.textContent = errorMessage;
        errorElement.classList.remove('hidden');
    } finally {
        submitButton.disabled = false;
        submitButton.classList.remove('btn--loading');
    }
}

/**
 * Handle delete account button click - shows modal with preflight warnings and password confirmation
 */
async function handleDeleteAccount() {
    let warnings = [];
    try {
        const preflightData = await getDeletionWarnings();
        warnings = preflightData.warnings || [];
    } catch (error) {
        toast.error('Failed to load deletion warnings. Please try again.');
        return;
    }

    let warningsHtml = '';
    if (warnings.length > 0) {
        const warningItems = warnings.map(w =>
            `<li style="margin-bottom: 0.5rem;">${escapeHtml(w.message)}</li>`
        ).join('');
        warningsHtml = `
            <div style="background: var(--color-warning-bg, #fff3cd); border: 1px solid var(--color-warning-border, #ffc107); border-radius: 6px; padding: 1rem; margin-bottom: 1rem;">
                <strong>Warning:</strong>
                <ul style="margin: 0.5rem 0 0 1.25rem; padding: 0;">${warningItems}</ul>
            </div>
        `;
    }

    const contentHtml = `
        ${warningsHtml}
        <p style="margin-bottom: 1rem;">
            This action is <strong>permanent and cannot be undone</strong>. All your data will be removed.
        </p>
        <p style="margin-bottom: 1rem;">Enter your password to confirm:</p>
        <div class="form-group">
            <input
                type="password"
                id="delete-confirm-password"
                class="form-input"
                placeholder="Enter your password"
                autocomplete="current-password"
            >
        </div>
        <div id="delete-error" class="form-error hidden"></div>
    `;

    const modalControl = modal.showModal({
        title: 'Delete Account',
        content: contentHtml,
        closeOnBackdrop: false,
        actions: [
            {
                label: 'Cancel',
                type: 'secondary',
            },
            {
                label: 'Delete My Account',
                type: 'danger',
                closeOnClick: false,
                onClick: async () => {
                    const passwordInput = document.getElementById('delete-confirm-password');
                    const errorElement = document.getElementById('delete-error');
                    const password = passwordInput ? passwordInput.value : '';

                    if (!password) {
                        errorElement.textContent = 'Password is required.';
                        errorElement.classList.remove('hidden');
                        return;
                    }

                    const modalElement = modalControl.getElement();
                    const deleteBtn = modalElement.querySelector('.btn--danger');
                    if (deleteBtn) {
                        deleteBtn.disabled = true;
                        deleteBtn.classList.add('btn--loading');
                    }

                    try {
                        await deleteAccount(password);
                        modal.closeModal();
                        navigate('/');
                        toast.success('Your account has been deleted.');
                    } catch (error) {
                        if (deleteBtn) {
                            deleteBtn.disabled = false;
                            deleteBtn.classList.remove('btn--loading');
                        }

                        let errorMessage = 'An error occurred. Please try again.';
                        if (error instanceof ApiError) {
                            if (error.status === 401) {
                                errorMessage = 'Password is incorrect.';
                            } else if (error.status === 403) {
                                errorMessage = error.message || 'Account deletion is not allowed.';
                            } else if (error.message) {
                                errorMessage = error.message;
                            }
                        }

                        errorElement.textContent = errorMessage;
                        errorElement.classList.remove('hidden');
                    }
                },
            },
        ],
    });

    // Focus password input
    setTimeout(() => {
        const passwordInput = document.getElementById('delete-confirm-password');
        if (passwordInput) {
            passwordInput.focus();
        }
    }, 100);
}


export function cleanup() {
    heldRecoveryPassword = null;
    document.getElementById('recovery-form')?.reset();
    if (regenerationModalOpen) {
        regenerationModalOpen = false;
        modal.closeModal();
    }
}

export default { render, cleanup };
