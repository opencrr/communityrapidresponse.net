import { escapeHtml } from './html.js';

/**
 * Get the display name for a connection.
 * Returns the connection name if present, or joins member group names with " & ",
 * or defaults to "Connection" if neither exist.
 * @param {Object} connection - Connection object with optional `name` and `member_groups`
 * @returns {string} Plain text connection name (not escaped)
 */
export function getConnectionName(connection) {
    const { name, member_groups } = connection;

    if (name) {
        return name;
    }

    const memberGroups = member_groups || [];
    if (memberGroups.length > 0) {
        return memberGroups.map(g => g.group_name).join(' & ');
    }

    return 'Connection';
}

/**
 * Format member groups for display as a string of escaped group names.
 * Joins them with " · " separator.
 * @param {Array} memberGroups - Array of member group objects
 * @returns {string} HTML string with escaped group names
 */
export function formatMemberGroupsString(memberGroups) {
    if (!memberGroups || memberGroups.length === 0) {
        return '';
    }
    return memberGroups.map(g => escapeHtml(g.group_name)).join(' · ');
}

/**
 * Format member groups as an array of escaped tag pills.
 * @param {Array} memberGroups - Array of member group objects
 * @returns {Array} Array of escaped group names
 */
export function formatMemberGroupsPills(memberGroups) {
    if (!memberGroups || memberGroups.length === 0) {
        return [];
    }
    return memberGroups.map(g => escapeHtml(g.group_name));
}

/**
 * Build a link to a member group.
 * @param {Object} group - Member group object with group_id
 * @returns {string} Escaped URL-safe group ID
 */
export function getMemberGroupLink(group) {
    return escapeHtml(group.group_id);
}
