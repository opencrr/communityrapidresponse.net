/**
 * Reconciles the post-regeneration "links pending" marker with real link state.
 * The marker is account-wide, so it is only cleared once no restricted chat in any
 * of the user's groups is still key-pending. Any lookup failure keeps the marker.
 */

import { clearRekeyPending } from './recoveryOutcome.js';

/**
 * @param {string} userId
 * @param {{listMyGroups: Function, listSignalGroups: Function, getSignalGroupSecret: Function}} api
 * @returns {Promise<'pending'|'usable'|'unknown'>}
 */
export async function reconcileRekeyPending(userId, api, storage) {
    try {
        const { groups = [] } = await api.listMyGroups();
        let stillPending = false;
        for (const group of groups) {
            const response = await api.listSignalGroups(group.id);
            const chats = response.signal_groups || response.groups || [];
            for (const chat of chats.filter(c => c.access_tier !== 'open')) {
                try {
                    await api.getSignalGroupSecret(group.id, chat.id);
                } catch (e) {
                    if (e.status === 409 && e.data?.error === 'key_pending') {
                        stillPending = true;
                    } else {
                        return 'unknown';
                    }
                }
            }
        }
        if (stillPending) return 'pending';
        clearRekeyPending(userId, storage);
        return 'usable';
    } catch {
        return 'unknown';
    }
}
