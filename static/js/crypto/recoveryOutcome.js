/**
 * Maps crypto recovery helper results to user-facing outcomes, and tracks the
 * "keys regenerated, links pending" marker. Contains no secrets: the marker
 * only records that this browser asked for regeneration for a given user id.
 */

const PENDING_KEY_PREFIX = 'crr-rekey-pending:';

/**
 * Describe the result of recoverEncryptionAfterPasswordReset.
 * @param {{status: string, localStored: boolean, partial: boolean}} result
 * @returns {{kind: 'success'|'warning'|'confirm-regeneration'|'error', message: string}}
 */
export function describeRecoveryOutcome(result) {
    switch (result?.status) {
    case 'restored':
        if (result.localStored && !result.partial) {
            return { kind: 'success', message: 'Your encryption keys were decrypted with your password and restored to this browser.' };
        }
        return {
            kind: 'warning',
            message: 'Your encryption backup was decrypted, but it could not be saved in this browser. Nothing was changed on the server. Please try again.',
        };
    case 'preserved':
        return {
            kind: 'success',
            message: 'The encryption key already in this browser matches your account. Your server backup was re-protected with your current password; the local key was kept as is.',
        };
    case 'regeneration-required':
        return { kind: 'confirm-regeneration', message: result.message || '' };
    default:
        if (/no server backup/i.test(result?.message || '')) {
            return {
                kind: 'error',
                message: 'No encryption key backup exists on the server for your account, so there is nothing to recover. Your existing local keys were not changed.',
            };
        }
        return {
            kind: 'error',
            message: 'Recovery did not complete. Your existing local keys were not changed. Check your connection and try again.',
        };
    }
}

/**
 * Describe the result of regenerateEncryptionKeysAfterReset.
 * @param {{status: string, localStored: boolean, partial: boolean}} result
 * @returns {{kind: 'pending'|'warning'|'error', message: string}}
 */
export function describeRegenerationOutcome(result) {
    if (result?.status === 'rekey-pending') {
        if (result.localStored && !result.partial) {
            return {
                kind: 'pending',
                message: 'New encryption keys were created. Your encrypted invite links stay unavailable until another eligible member re-shares them with your new key; this can take a while.',
            };
        }
        return {
            kind: 'warning',
            message: 'New encryption keys were created on the server, but they could not be saved in this browser. Run recovery again with your current password to restore them here. Encrypted links stay unavailable until another eligible member re-shares them.',
        };
    }
    return {
        kind: 'error',
        message: 'Key regeneration did not complete. Your existing local keys were not changed. You can try again.',
    };
}

function defaultStorage() {
    try {
        return globalThis.localStorage || null;
    } catch {
        return null;
    }
}

export function markRekeyPending(userId, storage = defaultStorage()) {
    if (!userId || !storage) return;
    try { storage.setItem(PENDING_KEY_PREFIX + userId, '1'); } catch { /* storage unavailable */ }
}

export function isRekeyPending(userId, storage = defaultStorage()) {
    if (!userId || !storage) return false;
    try { return storage.getItem(PENDING_KEY_PREFIX + userId) === '1'; } catch { return false; }
}

export function clearRekeyPending(userId, storage = defaultStorage()) {
    if (!userId || !storage) return;
    try { storage.removeItem(PENDING_KEY_PREFIX + userId); } catch { /* storage unavailable */ }
}
