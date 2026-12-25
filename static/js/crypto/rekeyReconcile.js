/**
 * Reconciles the post-regeneration "links pending" marker with real link state.
 * The marker is account-wide, so it is only cleared once no restricted chat in any
 * of the user's groups or connections is still key-pending. Any lookup failure keeps the
 * marker. Meshtastic channels have no per-user secret endpoint, so they cannot be inspected.
 */

import { clearRekeyPending } from './recoveryOutcome.js';

/**
 * @param {string} userId
 * @param {{listMyGroups: Function, listSignalGroups: Function, getSignalGroupSecret: Function, listMyConnections: Function, listConnectionSignalGroups: Function, getConnectionChatSecret: Function}} api
 * @returns {Promise<'pending'|'usable'|'unknown'>}
 */
export async function reconcileRekeyPending(userId, api, storage) {
    try {
        let stillPending = false;
        // Returns false on a non-pending lookup failure
        const probe = async (fetchSecret) => {
            try {
                await fetchSecret();
            } catch (e) {
                if (e.status === 409 && e.data?.error === 'key_pending') {
                    stillPending = true;
                } else {
                    return false;
                }
            }
            return true;
        };
        const restricted = (response) =>
            (response.signal_groups || response.groups || []).filter(c => c.access_tier !== 'open');

        const { groups = [] } = await api.listMyGroups();
        for (const group of groups) {
            for (const chat of restricted(await api.listSignalGroups(group.id))) {
                if (!await probe(() => api.getSignalGroupSecret(group.id, chat.id))) return 'unknown';
            }
        }
        const { connections = [] } = await api.listMyConnections();
        for (const connection of connections) {
            for (const chat of restricted(await api.listConnectionSignalGroups(connection.id))) {
                if (!await probe(() => api.getConnectionChatSecret(connection.id, chat.id))) return 'unknown';
            }
        }
        if (stillPending) return 'pending';
        clearRekeyPending(userId, storage);
        return 'usable';
    } catch {
        return 'unknown';
    }
}
