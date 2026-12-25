/**
 * Invite link helpers.
 * An invite link is `<origin>/join#<token>`; the token lives in the URL fragment so opening the
 * link never sends it to the server. It is only ever sent in the body of POST /groups/join.
 * This module must not import app.js or any module that does.
 */

const STORAGE_KEY = 'crr-pending-join';
const MAX_AGE_MS = 60 * 60 * 1000;

// Fallback when sessionStorage is unavailable or throws.
let memoryEntry = null;

function readEntry() {
    try {
        const raw = window.sessionStorage.getItem(STORAGE_KEY);
        if (raw) {
            const parsed = JSON.parse(raw);
            if (parsed && typeof parsed.token === 'string' && typeof parsed.at === 'number') {
                return parsed;
            }
        }
        return memoryEntry;
    } catch (e) {
        return memoryEntry;
    }
}

function writeEntry(entry) {
    memoryEntry = entry;
    try {
        window.sessionStorage.setItem(STORAGE_KEY, JSON.stringify(entry));
    } catch (e) {
        // memoryEntry already holds it
    }
}

function clearEntry() {
    memoryEntry = null;
    try {
        window.sessionStorage.removeItem(STORAGE_KEY);
    } catch (e) {
        // ignore
    }
}

function isFresh(entry) {
    if (!entry) return false;
    const age = Date.now() - entry.at;
    return age >= 0 && age <= MAX_AGE_MS;
}

/**
 * Extract a token from a full invite link or a bare token.
 * @param {string} text
 * @returns {string}
 */
export function parseInviteToken(text) {
    const trimmed = String(text ?? '').trim();
    const i = trimmed.lastIndexOf('#');
    if (i !== -1) return trimmed.slice(i + 1);
    return trimmed.includes('/') ? '' : trimmed;
}

/**
 * Store a token arriving on /join#<token> and remove the fragment from the address bar.
 */
export function capturePendingJoin() {
    try {
        const entry = readEntry();
        if (entry && !isFresh(entry)) clearEntry();
    } catch (e) {
        // never block startup
    }
    try {
        const path = window.location.pathname;
        if (path !== '/join' && path !== '/join/') return;
        const token = window.location.hash.replace(/^#/, '');
        if (!token) return;
        writeEntry({ token, at: Date.now() });
        try {
            window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search);
        } catch (e) {
            // ignore
        }
    } catch (e) {
        // never block startup
    }
}

/**
 * Remove and return the stored token if it is still fresh, else ''.
 * @returns {string}
 */
export function takePendingJoin() {
    const entry = readEntry();
    clearEntry();
    return isFresh(entry) ? entry.token : '';
}

/**
 * Where to go once login completes.
 * @returns {string}
 */
export function postLoginPath() {
    const entry = readEntry();
    if (isFresh(entry)) return '/join';
    if (entry) clearEntry();
    return '/groups';
}

/**
 * Join with a token and open the group in the response.
 */
export async function joinAndOpen(token, { joinViaLink, navigate }) {
    const response = await joinViaLink(token);
    navigate('/groups/' + response.group_id);
    return response;
}

/**
 * User-facing message for a failed join.
 */
export function joinErrorMessage(error) {
    if (error?.status === 429) return 'Too many attempts. Try again later.';
    switch (error?.data?.error) {
        case 'not_found':
        case 'expired':
        case 'exhausted':
            return 'This invite link is not valid or has expired. Ask the person who sent it for a new one.';
        case 'blocked':
            return "You can't join this group.";
        case 'already_member':
            return "You're already a member of the group this link is for.";
        default:
            return 'Could not join the group. Please try again.';
    }
}

/**
 * Full shareable URL for a token.
 */
export function inviteUrl(token) {
    return `${window.location.origin}/join#${token}`;
}

/**
 * "2/10 uses", or "2 uses" when unlimited.
 */
export function inviteUseText(link) {
    const n = link.use_count || 0;
    return link.max_uses ? `${n}/${link.max_uses} uses` : `${n} uses`;
}

/**
 * Created date for a link row.
 */
export function inviteCreatedText(link) {
    if (!link.created_at) return '';
    const d = new Date(link.created_at);
    return isNaN(d) ? '' : 'Created ' + d.toLocaleDateString();
}
