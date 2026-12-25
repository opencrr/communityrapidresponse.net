/**
 * Password change with an atomic encryption-backup re-wrap.
 *
 * The backup is fetched, unwrapped with the current password and wrapped with the new one in this
 * browser, then sent in the same request as the password change so the server applies both or
 * neither. This module must not import app.js so it can be tested in Node.
 */

import { getKeys } from '../api/encryption.js';
import { changePassword } from '../api/auth.js';
import { ApiError } from '../api/client.js';
import { backupPrivateKey, restorePrivateKey } from './keyManager.js';

export const UNWRAP_FAILED_MESSAGE =
    'Your current password is incorrect, or your encryption backup was saved with an older password. ' +
    'Check your current password and try again. If you are sure it is correct, use Forgot password; ' +
    'you may then need to create new encryption keys.';

export const UNCONFIRMED_MESSAGE =
    'We could not confirm the change. Try logging in with your new password, then your old one.';

const BACKUP_CHANGED_MESSAGE =
    'Your encryption backup changed in another session. Reload the page and try again. Nothing was changed.';

const ACCOUNT_CHANGED_MESSAGE =
    'You are now signed in as a different account. Reload the page. Nothing was changed.';

/**
 * Message for an error returned by the server (the password was not changed).
 * @param {ApiError} err
 * @returns {string}
 */
function serverRefusalMessage(err) {
    const code = err.data && err.data.error;
    if (err.status === 401 && code === 'invalid_password') {
        return 'Current password is incorrect.';
    }
    if (err.status === 409 && (code === 'key_backup_changed' || code === 'key_backup_required')) {
        return BACKUP_CHANGED_MESSAGE;
    }
    if (err.status === 409 && code === 'account_changed') {
        return ACCOUNT_CHANGED_MESSAGE;
    }
    if (err.status === 401) {
        return 'Current password is incorrect.';
    }
    return (err.data && err.data.message) || 'An error occurred. Please try again.';
}

/**
 * Change the account password and re-wrap the encryption backup in one request.
 *
 * Outcomes:
 * - changed: the server applied the new password and the re-wrapped backup (or there was no backup)
 * - not-changed: nothing was sent, or the server refused; the password is unchanged
 * - unconfirmed: the request may or may not have reached the server (network error)
 *
 * No rollback request is ever sent. The unwrapped key lives only in this function's memory.
 *
 * @param {{currentPassword: string, newPassword: string, userId?: string}} input
 * @param {object} [deps] - injectable dependencies (for tests)
 * @returns {Promise<{status: 'changed'|'not-changed'|'unconfirmed', message: string}>}
 */
export async function changePasswordWithBackup({ currentPassword, newPassword, userId }, deps = {}) {
    const fetchKeys = deps.getKeys || getKeys;
    const send = deps.changePassword || changePassword;
    const unwrap = deps.restorePrivateKey || restorePrivateKey;
    const wrap = deps.backupPrivateKey || backupPrivateKey;

    const headers = userId ? { 'X-Expected-User-ID': userId } : undefined;

    let stored = null;
    try {
        stored = await fetchKeys(headers);
    } catch (err) {
        if (!(err instanceof ApiError && err.status === 404)) {
            const message = err instanceof ApiError
                ? serverRefusalMessage(err)
                : 'Your encryption backup could not be read. Nothing was changed.';
            return { status: 'not-changed', message };
        }
    }

    const body = { current_password: currentPassword, new_password: newPassword };

    if (stored) {
        let backup;
        try {
            // Extractable only so it can be wrapped again; it is never stored.
            let privateKey = await unwrap(
                stored.wrapped_private_key,
                stored.key_salt,
                stored.key_iv,
                currentPassword,
                { extractable: true }
            );
            backup = await wrap(privateKey, newPassword);
            privateKey = null;
        } catch (err) {
            console.error('Failed to re-wrap the encryption backup:', err);
            return { status: 'not-changed', message: UNWRAP_FAILED_MESSAGE };
        }
        body.key_backup = {
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
            previous_wrapped_private_key: stored.wrapped_private_key,
        };
    }

    try {
        await send(body, headers);
        return { status: 'changed', message: 'Password changed successfully' };
    } catch (err) {
        if (err instanceof ApiError && err.status === 0) {
            return { status: 'unconfirmed', message: UNCONFIRMED_MESSAGE };
        }
        if (err instanceof ApiError) {
            return { status: 'not-changed', message: serverRefusalMessage(err) };
        }
        return { status: 'unconfirmed', message: UNCONFIRMED_MESSAGE };
    }
}
