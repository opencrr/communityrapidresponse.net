/**
 * Determine member role based on is_admin and trust_level
 * @param {boolean} isAdmin - Whether the member is an admin
 * @param {string} trustLevel - Trust level: 'member' or 'trusted'
 * @returns {string} Role label: 'Admin', 'Trusted', or 'Member'
 */
export function getMemberRole(isAdmin, trustLevel) {
    if (isAdmin) return 'Admin';
    if (trustLevel === 'trusted') return 'Trusted';
    return 'Member';
}

/**
 * Get HTML badge for a member role
 * @param {boolean} isAdmin - Whether the member is an admin
 * @param {string} trustLevel - Trust level: 'member' or 'trusted'
 * @returns {string} HTML badge markup
 */
export function getMemberRoleBadge(isAdmin, trustLevel) {
    const role = getMemberRole(isAdmin, trustLevel);
    if (role === 'Admin') {
        return '<span class="badge badge--info">Admin</span>';
    }
    if (role === 'Trusted') {
        return '<span class="badge badge--warning">Trusted</span>';
    }
    return 'Member';
}
