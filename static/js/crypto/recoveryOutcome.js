/**
 * User-facing wording for encrypted-link recovery outcomes.
 * Maps results from recoverEncryptionAfterPasswordReset / regenerateEncryptionKeysAfterReset
 * to messages that say exactly what happened (and what did not) without implying that
 * links are guaranteed to become usable. Pure functions so they can be unit tested.
 */

const UNCHANGED = 'Your encryption keys in this browser were not changed, and your password is unaffected. You can try again.';

const UNCHANGED_NO_RETRY = 'Your encryption keys in this browser were not changed, and your password is unaffected.';

/**
 * Detail for a failure: the server's own message when it refused the password check, otherwise
 * the reason for the failure followed by the standard retry text.
 * @param {{message: string, serverMessage?: string}} result
 * @returns {string}
 */
function failureDetail(result) {
    if (result.serverMessage) {
        return `${result.serverMessage} ${UNCHANGED_NO_RETRY}`;
    }
    return `${failureReason(result)} ${UNCHANGED}`;
}

/**
 * Explain a failure result from either helper.
 * @param {{message: string}} result
 * @returns {string}
 */
function failureReason(result) {
    switch (result.message) {
        case 'No server backup available':
            return 'There is no encryption key backup on the server for this account, so there is nothing to recover.';
        case 'Authentication failed; local keys unchanged':
            return 'Your session could not be confirmed. Sign in again, then retry.';
        case 'Network error; local keys unchanged':
            return 'The server could not be reached. Check your connection.';
        case 'Password not accepted; local keys unchanged':
            return 'The password you entered is not your account password.';
        case 'Key backup changed; local keys unchanged':
            return 'Your key backup changed while this was in progress, for example from another device. Reload the page and try again.';
        case 'Signed in as a different account; local keys unchanged':
            return 'You are now signed in as a different account. Reload the page.';
        case 'No server backup to replace; nothing was sent':
            return 'The current key backup could not be read, so nothing was sent. Reload the page and try again.';
        case 'Failed to update server backup; local keys unchanged':
            return 'The server did not accept your updated key backup.';
        case 'Failed to rotate keys on server; local keys unchanged':
            return 'The server did not accept the new keys.';
        case 'Key generation failed':
            return 'New keys could not be generated in this browser.';
        default:
            return 'The request did not complete.';
    }
}

/**
 * Describe the result of a recovery attempt.
 * Returns null for 'regeneration-required', which needs explicit confirmation instead.
 * @param {{status: string, message: string, localStored: boolean, partial: boolean}} result
 * @returns {{tone: 'success'|'warning'|'error', title: string, detail: string}|null}
 */
export function describeRecoveryOutcome(result) {
    switch (result?.status) {
        case 'restored':
            if (result.partial || !result.localStored) {
                return {
                    tone: 'warning',
                    title: 'Key backup unlocked, but not saved in this browser',
                    detail: 'Your password unlocked your key backup, but this browser could not store the key, so encrypted links will not open here yet. Your server backup is unchanged. Try again, or use another browser.',
                };
            }
            return {
                tone: 'success',
                title: 'Encryption key restored to this browser',
                detail: 'Your key backup was unlocked with your current password and saved in this browser. Encrypted links that were shared with this key can be opened here.',
            };
        case 'preserved':
            return {
                tone: 'success',
                title: 'Encryption key kept and backup updated',
                detail: 'The key already in this browser matches your account, so it was kept. Your server backup is now protected by your current password, so you can recover it in other browsers.',
            };
        case 'failure':
            return {
                tone: 'error',
                title: 'Encryption keys were not recovered',
                detail: failureDetail(result),
            };
        case 'regeneration-required':
            return null;
        default:
            return {
                tone: 'error',
                title: 'Encryption keys were not recovered',
                detail: `The result was not recognised. ${UNCHANGED}`,
            };
    }
}

/**
 * Describe the result of an explicitly confirmed key regeneration.
 * @param {{status: string, message: string, localStored: boolean, partial: boolean}} result
 * @returns {{tone: 'success'|'warning'|'error', title: string, detail: string}}
 */
export function describeRegenerationOutcome(result) {
    if (result?.status === 'rekey-pending') {
        if (result.partial || !result.localStored) {
            return {
                tone: 'warning',
                title: 'New keys created, but not saved in this browser',
                detail: 'The server now has your new keys, backed up with your current password, but this browser could not store them, so encrypted links will not open here. Enter your password again and select Recover to load the new keys into this browser.',
            };
        }
        return {
            tone: 'success',
            title: 'New encryption keys created',
            detail: 'Your new keys are saved in this browser and backed up with your current password. Encrypted links stay unavailable until another eligible member re-shares access with your new keys.',
        };
    }
    if (result?.status === 'failure' || result?.status === 'invalid-password' || result?.status === 'backup-changed') {
        return {
            tone: 'error',
            title: 'New keys were not created',
            detail: failureDetail(result),
        };
    }
    return {
        tone: 'error',
        title: 'New keys were not created',
        detail: `The result was not recognised. ${UNCHANGED}`,
    };
}

/**
 * Describe links still waiting for another member to re-share access.
 * @param {number} pendingCount - from GET /encryption/key-status
 * @returns {string|null} null when nothing is pending
 */
export function describePendingStatus(pendingCount) {
    if (!pendingCount || pendingCount < 1) {
        return null;
    }
    const subject = pendingCount === 1
        ? '1 encrypted link shared with you is'
        : `${pendingCount} encrypted links shared with you are`;
    return `${subject} not usable yet. Each one becomes available after another eligible member of that group or connection opens the app and re-shares access with your current keys. This can take time, and a link stays unavailable while no eligible member is active.`;
}
