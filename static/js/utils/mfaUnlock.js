/**
 * Key step after two-factor login, shared by the MFA pages.
 */

import toast from '../components/toast.js';
import {
    completePendingUnlock,
    hasLocalKey,
    KEYS_LOCKED_MESSAGE,
    BACKUP_LOCKED_MESSAGE,
    RELOGIN_TO_UNLOCK_MESSAGE,
} from '../crypto/index.js';
import { checkAndPerformRekeys } from '../crypto/rekey.js';

/**
 * Unlock the account's key with the password held since login, once the server has issued the full
 * token. Shows a toast when the key stays locked. Never throws.
 * @param {{id: string}} user - the user from the full-token response
 */
export async function unlockAfterMfa(user) {
    try {
        const result = await completePendingUnlock(user);
        if (!result) {
            // No password to use (for example after a reload): only a key already here can help.
            if (user && !(await hasLocalKey(user.id))) {
                toast.warning(RELOGIN_TO_UNLOCK_MESSAGE);
            }
            return;
        }
        if (result.warning) {
            toast.warning(result.warning);
        }
        if (result.status === 'backup-locked') {
            toast.warning(BACKUP_LOCKED_MESSAGE);
            return;
        }
        if (result.status !== 'unlocked') {
            toast.warning(KEYS_LOCKED_MESSAGE);
            return;
        }
        checkAndPerformRekeys().catch(err => {
            console.error('Background re-key check failed:', err);
        });
    } catch (err) {
        console.error('Failed to unlock encryption keys:', err);
    }
}
