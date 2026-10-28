/**
 * Connection detail page
 * Shows full connection info: member groups, signal chats, shared resources,
 * pending chat proposals, and admin actions.
 */

import {
    getConnection,
    listConnectionSignalGroups,
    getConnectionChatSecret,
    listConnectionResources,
    listChatProposals,
    inviteToConnection,
    proposeSignalChat,
    voteOnChatProposal,
    shareResource,
    leaveConnection,
} from '../api/connections.js';
import { listResources, listMyGroups } from '../api/groups.js';
import { getConnectionPublicKeys, reportUndecryptable } from '../api/encryption.js';
import { getPrivateKey, decryptSecret, encryptForMembers } from '../crypto/index.js';
import { navigate } from '../app.js';
import toast from '../components/toast.js';
import modal from '../components/modal.js';
import { escapeHtml, safeUrl } from '../utils/html.js';

const reportedSecretsThisSession = new Set();

/**
 * Render the connection detail page
 * @param {HTMLElement} container - Container element
 * @param {Object} params - Route params with id
 */
export async function render(container, params) {
    const connectionId = params.id;

    container.innerHTML = `
        <div class="page">
            <div class="page__container">
                <div class="loading"><div class="spinner spinner--lg"></div></div>
            </div>
        </div>
    `;

    try {
        const connection = await getConnection(connectionId);
        await renderConnectionDetail(container, connection);
    } catch (error) {
        console.error('Failed to load connection:', error);
        container.innerHTML = `
            <div class="page page--centered">
                <div class="empty-state">
                    <div class="empty-state__icon">&#x26A0;</div>
                    <h3 class="empty-state__title">Connection Not Found</h3>
                    <p class="empty-state__description">
                        This connection doesn't exist or you don't have access.
                    </p>
                    <a href="/connections" class="btn btn--primary" data-link>Back to Connections</a>
                </div>
            </div>
        `;
    }
}

/**
 * Render the full connection detail
 * @param {HTMLElement} container - Container element
 * @param {Object} connection - Connection data from API
 */
async function renderConnectionDetail(container, connection) {
    const memberGroups = connection.member_groups || [];
    const connectionName = connection.name || memberGroups.map(g => g.name).join(' & ') || 'Connection';

    container.innerHTML = `
        <div class="page">
            <div class="page__container">
                <div class="region-detail">
                    <!-- Breadcrumb -->
                    <nav class="region-detail__breadcrumb">
                        <a href="/connections" data-link>Connections</a>
                        &rsaquo; ${escapeHtml(connectionName)}
                    </nav>

                    <!-- Header -->
                    <div class="region-detail__header">
                        <h1 class="page__title">${escapeHtml(connectionName)}</h1>
                        <div style="margin-top: var(--space-2); font-size: var(--font-size-sm); color: var(--color-gray-500);">
                            Connected ${formatDate(connection.created_at)}
                        </div>
                    </div>

                    <!-- Member Groups -->
                    <div class="connection-detail__section">
                        <h2 class="connection-detail__section-title">Member Groups</h2>
                        <div class="discovery__results">
                            ${memberGroups.map(group => `
                                <a href="/groups/${escapeHtml(group.id)}" class="connection-card" data-link>
                                    <div style="font-weight: 500;">${escapeHtml(group.name)}</div>
                                    ${group.region_label ? `<div style="font-size: var(--font-size-sm); color: var(--color-gray-500); margin-top: var(--space-1);">${escapeHtml(group.region_label)}</div>` : ''}
                                </a>
                            `).join('')}
                        </div>
                    </div>

                    <!-- Signal Chats -->
                    <div class="connection-detail__section" id="signal-chats-section">
                        <h2 class="connection-detail__section-title">Signal Chats</h2>
                        <div class="loading" id="signal-loading"><div class="spinner"></div></div>
                    </div>

                    <!-- Shared Resources -->
                    <div class="connection-detail__section" id="resources-section">
                        <h2 class="connection-detail__section-title">Shared Resources</h2>
                        <div class="loading" id="resources-loading"><div class="spinner"></div></div>
                    </div>

                    <!-- Pending Chat Proposals -->
                    <div class="connection-detail__section" id="chat-proposals-section" style="display:none">
                        <h2 class="connection-detail__section-title">Pending Chat Proposals</h2>
                        <div id="chat-proposals-list"></div>
                    </div>

                    <!-- Actions -->
                    <div class="connection-detail__section">
                        <h2 class="connection-detail__section-title">Actions</h2>
                        <div style="display: flex; flex-wrap: wrap; gap: var(--space-3);">
                            <button class="btn btn--secondary btn--sm" id="invite-group-btn">Invite Group</button>
                            <button class="btn btn--secondary btn--sm" id="propose-chat-btn">Propose Signal Chat</button>
                            <button class="btn btn--secondary btn--sm" id="share-resource-btn">Share Resource</button>
                            <button class="btn btn--ghost btn--sm" id="leave-connection-btn" style="color: var(--color-error);">Leave Connection</button>
                        </div>
                    </div>
                </div>
            </div>
        </div>
    `;

    // Load dynamic sections in parallel
    loadSignalChats(connection.id);
    loadResources(connection.id);
    loadChatProposals(connection.id);

    // Bind action buttons
    bindActions(connection);
}

/**
 * Load and render signal chats for this connection
 * @param {string} connectionId - Connection UUID
 */
async function loadSignalChats(connectionId) {
    const section = document.getElementById('signal-chats-section');
    const loadingEl = document.getElementById('signal-loading');
    if (!section) return;

    try {
        const response = await listConnectionSignalGroups(connectionId);
        const signalGroups = response.signal_groups || [];

        // Decrypt invite links for restricted-tier chats
        const privateKey = await getPrivateKey();
        const decryptedGroups = await Promise.all(signalGroups.map(async (sg) => {
            let link = null;
            if (sg.access_tier !== 'open' && privateKey) {
                let secretResp = null;
                try {
                    secretResp = await getConnectionChatSecret(connectionId, sg.id);
                    if (secretResp.encrypted_payload && secretResp.wrapped_dek) {
                        link = await decryptSecret(secretResp.encrypted_payload, secretResp.encryption_iv, secretResp.wrapped_dek, privateKey);
                    }
                } catch (e) {
                    // Report undecryptable key once per secret per session
                    if (secretResp && secretResp.secret_id && !reportedSecretsThisSession.has(secretResp.secret_id)) {
                        reportedSecretsThisSession.add(secretResp.secret_id);
                        try {
                            await reportUndecryptable(secretResp.secret_id);
                            toast.info('Your access is being restored. Please check back in a moment.');
                        } catch { /* reporting failed, but don't block rendering */ }
                    }
                }
            }
            return { ...sg, _decryptedLink: link };
        }));

        if (loadingEl) loadingEl.remove();

        if (decryptedGroups.length === 0) {
            section.innerHTML += '<p style="color: var(--color-gray-500); font-size: var(--font-size-sm);">No signal chats yet.</p>';
            return;
        }

        const listHtml = decryptedGroups.map(sg => `
            <div class="card" style="margin-bottom: var(--space-3);">
                <div class="card__body">
                    <div style="display: flex; justify-content: space-between; align-items: start; flex-wrap: wrap; gap: var(--space-2);">
                        <div>
                            <div style="font-weight: 500;">${escapeHtml(sg.group_name)}</div>
                            ${sg.description ? `<p style="font-size: var(--font-size-sm); color: var(--color-gray-600); margin-top: var(--space-1);">${escapeHtml(sg.description)}</p>` : ''}
                        </div>
                        ${sg.access_tier ? `<span class="visibility-badge visibility-badge--${escapeHtml(sg.access_tier)}">${formatAccessLevel(sg.access_tier)}</span>` : ''}
                    </div>
                    <div class="group-invite" style="margin-top: var(--space-3);">
                        ${sg._decryptedLink ? `
                            <span class="group-invite__link">${escapeHtml(sg._decryptedLink)}</span>
                            <button class="btn btn--sm btn--secondary copy-link-btn" data-link="${escapeHtml(sg._decryptedLink)}">Copy</button>
                        ` : sg.access_tier === 'open' && sg.plaintext_invite_link ? `
                            <span class="group-invite__link">${escapeHtml(sg.plaintext_invite_link)}</span>
                            <button class="btn btn--sm btn--secondary copy-link-btn" data-link="${escapeHtml(sg.plaintext_invite_link)}">Copy</button>
                        ` : `
                            <span class="group-invite__status" style="font-size: var(--font-size-sm); color: var(--color-gray-500);">Listed chat &mdash; this connection's Signal invite link isn't stored encrypted here yet. Ask a connection admin to share it.</span>
                        `}
                    </div>
                </div>
            </div>
        `).join('');

        section.innerHTML = `<h2 class="connection-detail__section-title">Signal Chats</h2>` + listHtml;
        bindCopyButtons(section);
    } catch (error) {
        console.error('Failed to load signal chats:', error);
        if (loadingEl) loadingEl.remove();
    }
}

/**
 * Load and render shared resources for this connection
 * @param {string} connectionId - Connection UUID
 */
async function loadResources(connectionId) {
    const section = document.getElementById('resources-section');
    const loadingEl = document.getElementById('resources-loading');
    if (!section) return;

    try {
        const response = await listConnectionResources(connectionId);
        const resources = response.shared_resources || [];

        if (loadingEl) loadingEl.remove();

        if (resources.length === 0) {
            section.innerHTML += '<p style="color: var(--color-gray-500); font-size: var(--font-size-sm);">No shared resources yet.</p>';
            return;
        }

        const listHtml = resources.map(resource => {
            const validUrl = resource.url ? safeUrl(resource.url) : '';
            const urlHtml = validUrl
                ? `<a href="${escapeHtml(validUrl)}" target="_blank" rel="noopener noreferrer" class="resource-item__url">${escapeHtml(resource.url)}</a>`
                : (resource.url ? `<span class="resource-item__url">${escapeHtml(resource.url)}</span>` : '');
            return `
            <div class="resource-item">
                <div>
                    <div class="resource-item__title">${escapeHtml(resource.title)}</div>
                    ${urlHtml}
                    ${resource.description ? `<div class="resource-item__description">${escapeHtml(resource.description)}</div>` : ''}
                </div>
                ${resource.visibility ? `<span class="visibility-badge visibility-badge--${escapeHtml(resource.visibility)}">${formatVisibility(resource.visibility)}</span>` : ''}
            </div>
        `;
        }).join('');

        section.innerHTML = `<h2 class="connection-detail__section-title">Shared Resources</h2><div class="resource-list">${listHtml}</div>`;
    } catch (error) {
        console.error('Failed to load resources:', error);
        if (loadingEl) loadingEl.remove();
    }
}

/**
 * Load and render pending chat proposals
 * @param {string} connectionId - Connection UUID
 */
async function loadChatProposals(connectionId) {
    const section = document.getElementById('chat-proposals-section');
    const listEl = document.getElementById('chat-proposals-list');
    if (!section || !listEl) return;

    try {
        const response = await listChatProposals(connectionId);
        const proposals = response.proposals || [];

        if (proposals.length === 0) return;

        section.style.display = '';
        listEl.innerHTML = proposals.map(proposal => `
            <div class="proposal-card" data-proposal-id="${escapeHtml(proposal.id)}">
                <div>
                    <strong>${escapeHtml(proposal.name || 'Unnamed Chat')}</strong>
                    ${proposal.description ? `<p style="margin-top: var(--space-1); color: var(--color-gray-600); font-size: var(--font-size-sm);">${escapeHtml(proposal.description)}</p>` : ''}
                    <div style="margin-top: var(--space-2); font-size: var(--font-size-sm); color: var(--color-gray-500);">
                        Proposed by ${escapeHtml(proposal.proposer_group_name || 'Unknown')} &middot; ${formatDate(proposal.created_at)}
                    </div>
                </div>
                <div class="proposal-card__actions">
                    <button class="btn btn--primary btn--sm chat-vote-approve" data-proposal-id="${escapeHtml(proposal.id)}">Approve</button>
                    <button class="btn btn--ghost btn--sm chat-vote-reject" data-proposal-id="${escapeHtml(proposal.id)}">Reject</button>
                </div>
            </div>
        `).join('');

        listEl.querySelectorAll('.chat-vote-approve').forEach(btn => {
            btn.addEventListener('click', () => handleChatVote(btn.dataset.proposalId, 'approve'));
        });

        listEl.querySelectorAll('.chat-vote-reject').forEach(btn => {
            btn.addEventListener('click', () => handleChatVote(btn.dataset.proposalId, 'reject'));
        });
    } catch (error) {
        console.error('Failed to load chat proposals:', error);
    }
}

/**
 * Handle voting on a chat proposal
 * @param {string} proposalId - Proposal UUID
 * @param {string} vote - 'approve' or 'reject'
 */
async function handleChatVote(proposalId, vote) {
    try {
        await voteOnChatProposal(proposalId, { vote });
        toast.success(`Chat proposal ${vote}d`);

        const cardEl = document.querySelector(`[data-proposal-id="${proposalId}"]`);
        if (cardEl) cardEl.remove();
    } catch (error) {
        toast.error(error.data?.message || `Failed to ${vote} proposal`);
    }
}

/**
 * Show the modal for proposing a new connection signal chat.
 * Mirrors the F04 group-creation flow: for admin_only (restricted) chats the
 * invite-link placeholder is encrypted for the connection's admins before the
 * proposal is POSTed, so an approved restricted chat always has an encrypted secret.
 * @param {Object} connection - Connection data (includes member_groups)
 */
async function showProposeChatModal(connection) {
    let adminMemberGroups;
    try {
        const myGroupsResponse = await listMyGroups();
        const adminGroups = (myGroupsResponse.groups || []).filter(g => g.is_user_admin);

        // Restrict to groups the user administers that are members of this connection.
        const memberGroupIds = new Set((connection.member_groups || []).map(g => g.group_id));
        adminMemberGroups = adminGroups.filter(g => memberGroupIds.has(g.id));
    } catch (error) {
        console.error('Failed to load groups:', error);
        toast.error('Failed to load your groups');
        return;
    }

    if (adminMemberGroups.length === 0) {
        toast.error('You are not an admin of any groups that are members of this connection');
        return;
    }

    const proposerOptions = adminMemberGroups
        .map(g => `<option value="${escapeHtml(g.id)}">${escapeHtml(g.name)}</option>`)
        .join('');

    const formHtml = `
        <form id="propose-chat-form">
            <div class="form-group">
                <label for="proposer-group" class="form-label form-label--required">Your Group (Proposer)</label>
                <select id="proposer-group" name="proposer_group_id" class="form-input" required>
                    ${proposerOptions}
                </select>
            </div>
            <div class="form-group">
                <label for="chat-name" class="form-label form-label--required">Chat Name</label>
                <input type="text" id="chat-name" name="chat_name" class="form-input" required
                    maxlength="255" placeholder="e.g., Admin Coordination">
            </div>
            <div class="form-group">
                <label for="chat-description" class="form-label">Description (optional)</label>
                <textarea id="chat-description" name="chat_description" class="form-input" rows="3"
                    maxlength="1000" placeholder="What is this chat for?"></textarea>
            </div>
            <div class="form-group">
                <label class="form-label form-label--required">Access Level</label>
                <div style="display: flex; gap: var(--space-4); margin-top: var(--space-2);">
                    <label style="display: flex; align-items: center; gap: var(--space-2); cursor: pointer;">
                        <input type="radio" name="access_level" value="admin_only" checked>
                        <span>Admin Only</span>
                    </label>
                    <label style="display: flex; align-items: center; gap: var(--space-2); cursor: pointer;">
                        <input type="radio" name="access_level" value="all_members">
                        <span>All Members</span>
                    </label>
                </div>
            </div>
            <div id="propose-chat-error" class="form-error hidden"></div>
        </form>
    `;

    modal.showModal({
        title: 'Propose Signal Chat',
        content: formHtml,
        actions: [
            { label: 'Cancel', type: 'secondary' },
            {
                label: 'Propose Chat',
                type: 'primary',
                closeOnClick: false,
                onClick: () => handleProposeChatSubmit(connection),
            },
        ],
    });
}

/**
 * Handle propose-chat form submission.
 * @param {Object} connection - Connection data
 */
async function handleProposeChatSubmit(connection) {
    const form = document.getElementById('propose-chat-form');
    const errorElement = document.getElementById('propose-chat-error');
    if (!form) return;

    if (!form.checkValidity()) {
        form.reportValidity();
        return;
    }

    const proposerGroupId = document.getElementById('proposer-group').value;
    const chatName = document.getElementById('chat-name').value.trim();
    const chatDescription = document.getElementById('chat-description').value.trim();
    const accessLevel = form.querySelector('input[name="access_level"]:checked')?.value || 'admin_only';

    if (errorElement) errorElement.classList.add('hidden');

    const requestData = {
        group_name: chatName,
        access_level: accessLevel,
        proposer_group_id: proposerGroupId,
    };
    if (chatDescription) {
        requestData.description = chatDescription;
    }

    // Restricted (admin_only) chats require an encrypted secret wrapped for the
    // connection's admins. all_members chats carry no encrypted bundle.
    if (accessLevel === 'admin_only') {
        try {
            const publicKeysResponse = await getConnectionPublicKeys(connection.id, 'admin_only');
            const memberKeys = publicKeysResponse.keys || [];

            if (memberKeys.length === 0) {
                showProposeChatError(errorElement, 'No connection admins have encryption keys set up yet. They must log in to set up encryption first.');
                return;
            }

            const placeholderLink = 'https://signal.group/placeholder';
            const encrypted = await encryptForMembers(placeholderLink, memberKeys);
            requestData.encrypted_payload = encrypted.ciphertext;
            requestData.encryption_iv = encrypted.iv;
            requestData.wrapped_keys = encrypted.wrappedKeys;
        } catch (encryptError) {
            console.error('Encryption failed:', encryptError);
            showProposeChatError(errorElement, encryptError.message || 'Encryption failed. Ensure your encryption keys are set up.');
            return;
        }
    }

    try {
        await proposeSignalChat(connection.id, requestData);
        modal.closeModal();
        toast.success('Signal chat proposed. Other group admins must approve.');
        loadChatProposals(connection.id);
    } catch (error) {
        showProposeChatError(errorElement, error.data?.message || 'Failed to propose signal chat');
    }
}

/**
 * Show an inline error in the propose-chat modal, falling back to a toast.
 * @param {HTMLElement|null} errorElement - The error container
 * @param {string} message - Error message
 */
function showProposeChatError(errorElement, message) {
    if (errorElement) {
        errorElement.textContent = message;
        errorElement.classList.remove('hidden');
    } else {
        toast.error(message);
    }
}

/**
 * Bind action button handlers
 * @param {Object} connection - Connection data
 */
function bindActions(connection) {
    // Invite group
    const inviteBtn = document.getElementById('invite-group-btn');
    if (inviteBtn) {
        inviteBtn.addEventListener('click', async () => {
            const groupId = prompt('Enter the group ID to invite:');
            if (!groupId?.trim()) return;

            try {
                await inviteToConnection(connection.id, { group_id: groupId.trim() });
                toast.success('Group invitation sent');
            } catch (error) {
                toast.error(error.data?.message || 'Failed to send invitation');
            }
        });
    }

    // Propose signal chat
    const proposeChatBtn = document.getElementById('propose-chat-btn');
    if (proposeChatBtn) {
        proposeChatBtn.addEventListener('click', () => {
            showProposeChatModal(connection);
        });
    }

    // Share resource
    const shareBtn = document.getElementById('share-resource-btn');
    if (shareBtn) {
        shareBtn.addEventListener('click', async () => {
            // Load user's groups to pick which group's resources to share
            try {
                const myGroupsResponse = await listMyGroups();
                const myGroups = (myGroupsResponse.groups || []).filter(g => g.is_admin);

                if (myGroups.length === 0) {
                    toast.error('You are not an admin of any groups');
                    return;
                }

                // For simplicity, pick first admin group or let user choose
                const groupOptions = myGroups.map(g => g.name).join(', ');
                const groupIndex = myGroups.length === 1
                    ? 0
                    : parseInt(prompt(`Which group? Enter number (1-${myGroups.length}):\n${myGroups.map((g, i) => `${i + 1}. ${g.name}`).join('\n')}`), 10) - 1;

                if (isNaN(groupIndex) || groupIndex < 0 || groupIndex >= myGroups.length) return;

                const selectedGroup = myGroups[groupIndex];
                const resourcesResponse = await listResources(selectedGroup.id);
                const resources = resourcesResponse.resources || [];

                if (resources.length === 0) {
                    toast.error('No resources in this group to share');
                    return;
                }

                const resourceIndex = resources.length === 1
                    ? 0
                    : parseInt(prompt(`Which resource? Enter number (1-${resources.length}):\n${resources.map((r, i) => `${i + 1}. ${r.title}`).join('\n')}`), 10) - 1;

                if (isNaN(resourceIndex) || resourceIndex < 0 || resourceIndex >= resources.length) return;

                const selectedResource = resources[resourceIndex];
                await shareResource(connection.id, {
                    group_id: selectedGroup.id,
                    resource_id: selectedResource.id,
                });
                toast.success('Resource shared with connection');

                // Reload resources section
                loadResources(connection.id);
            } catch (error) {
                toast.error(error.data?.message || 'Failed to share resource');
            }
        });
    }

    // Leave connection
    const leaveBtn = document.getElementById('leave-connection-btn');
    if (leaveBtn) {
        leaveBtn.addEventListener('click', async () => {
            const confirmed = await modal.confirm({
                title: 'Leave Connection?',
                message: 'Your group will be removed from this connection. This cannot be undone.',
            });
            if (!confirmed) return;

            try {
                await leaveConnection(connection.id);
                toast.success('You have left the connection');
                navigate('/connections');
            } catch (error) {
                toast.error(error.data?.message || 'Failed to leave connection');
            }
        });
    }
}

/**
 * Bind copy button handlers within a container
 * @param {HTMLElement} container - Container with copy buttons
 */
function bindCopyButtons(container) {
    container.querySelectorAll('.copy-link-btn').forEach(btn => {
        btn.addEventListener('click', async () => {
            const link = btn.dataset.link;
            try {
                await navigator.clipboard.writeText(link);
                toast.success('Copied to clipboard');
            } catch {
                toast.error('Failed to copy');
            }
        });
    });
}

/**
 * Format access level for display
 * @param {string} level - Access level value
 * @returns {string} Human-readable label
 */
function formatAccessLevel(level) {
    const labels = {
        admin_only: 'Admin Only',
        all_members: 'All Members',
    };
    return labels[level] || level;
}

/**
 * Format visibility for display
 * @param {string} visibility - Visibility value
 * @returns {string} Human-readable label
 */
function formatVisibility(visibility) {
    const labels = {
        admin_only: 'Admin Only',
        all_members: 'All Members',
    };
    return labels[visibility] || visibility;
}

/**
 * Format an ISO date string for display
 * @param {string} dateStr - ISO date string
 * @returns {string} Formatted date
 */
function formatDate(dateStr) {
    if (!dateStr) return '';
    try {
        const date = new Date(dateStr);
        return date.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
    } catch {
        return '';
    }
}

export function cleanup() {}

export default { render, cleanup };
