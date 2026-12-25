/**
 * Discovery page — browse groups
 *
 * Section 1: Disclaimer (always visible)
 * Section 2: Browse Groups (all authenticated users)
 *
 * Topic board has moved to the Connections page.
 */

import { browseGroups } from '../api/groups.js';
import { getMyRegions } from '../api/regions.js';
import { isPostcardVerified } from '../utils/store.js';
import toast from '../components/toast.js';
import { escapeHtml } from '../utils/html.js';

let allBrowseGroups = [];

/**
 * Render the discovery page
 * @param {HTMLElement} container - Container element to render into
 */
export async function render(container) {
    container.innerHTML = `
        <div class="page">
            <div class="page__container">
                <div class="page__header" style="display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: var(--space-3);">
                    <div>
                        <h1 class="page__title">Discover</h1>
                    </div>
                    <a href="/groups/create" class="btn btn--primary" data-link id="create-group-btn" style="display:none">Create Group</a>
                </div>

                <div class="disclaimer" id="disclaimer"></div>

                <section class="discovery-section" id="browse-section">
                    <h2 class="discovery-section__title">Browse Groups</h2>
                    <div class="discovery-section__filters">
                        <select id="region-filter" class="form-input">
                            <option value="">${isPostcardVerified() ? 'Your areas and open groups' : 'All discoverable groups'}</option>
                        </select>
                        <input type="search" id="name-search" class="form-input" placeholder="Search by name..." />
                    </div>
                    <div class="loading" id="browse-loading"><div class="spinner"></div></div>
                    <div id="browse-groups-list" class="group-browse__list" style="display:none"></div>
                    <div class="empty-state" id="browse-empty" style="display:none">
                        <div class="empty-state__icon">&#x1F465;</div>
                        <h3 class="empty-state__title">No Groups Found</h3>
                        <p class="empty-state__description">No groups match your search. Try different keywords.</p>
                    </div>
                </section>

                <!-- Topic board moved to Connections page -->
            </div>
        </div>
    `;

    // Show create button for address-verified users
    if (isPostcardVerified()) {
        const createBtn = document.getElementById('create-group-btn');
        if (createBtn) createBtn.style.display = '';
    }

    await loadBrowseGroups();
    bindBrowseEvents();
}

// ---------------------------------------------------------------------------
// Section 2: Browse Groups
// ---------------------------------------------------------------------------

/**
 * Load groups from the browse API and render them
 */
async function loadBrowseGroups() {
    const loadingEl = document.getElementById('browse-loading');
    const listEl = document.getElementById('browse-groups-list');
    const emptyEl = document.getElementById('browse-empty');
    const disclaimerEl = document.getElementById('disclaimer');

    try {
        const response = await browseGroups();
        const groups = response.groups || [];
        allBrowseGroups = groups;

        // Render disclaimer from API or fall back to hardcoded text
        const disclaimerText = response.disclaimer;
        if (disclaimerText && Array.isArray(disclaimerText)) {
            disclaimerEl.innerHTML = disclaimerText.map(text =>
                `<p class="disclaimer__text">${escapeHtml(text)}</p>`
            ).join('');
        } else {
            disclaimerEl.innerHTML = `
                <p class="disclaimer__text">This platform verifies member residency. It does not verify, endorse, or guarantee the quality, safety, or leadership of any group.</p>
                <p class="disclaimer__text">Group names, descriptions, and claims are provided by the group's organizers, not by this platform.</p>
            `;
        }

        // Populate region filter from user's regions (if verified) or from groups
        let userRegions = [];
        if (isPostcardVerified()) {
            try {
                userRegions = await getMyRegions();
            } catch (error) {
                console.warn('Failed to fetch user regions:', error);
            }
        }
        populateRegionFilter(userRegions);

        loadingEl.style.display = 'none';

        if (groups.length === 0) {
            listEl.style.display = 'none';
            filterBrowseGroups();
            return;
        }

        listEl.style.display = '';
        renderGroupCards(groups, listEl);
    } catch (error) {
        console.error('Failed to browse groups:', error);
        loadingEl.style.display = 'none';
        emptyEl.querySelector('.empty-state__title').textContent = 'Error Loading Groups';
        emptyEl.querySelector('.empty-state__description').textContent =
            'Failed to load groups. Please try again later.';
        emptyEl.style.display = '';
    }
}

/**
 * Populate the region filter dropdown from user's regions (if verified) or empty
 * @param {Object[]} regions - Array of region objects
 */
function populateRegionFilter(regions) {
    const regionSelect = document.getElementById('region-filter');
    if (!regionSelect) return;

    const verified = isPostcardVerified();
    const defaultLabel = verified ? 'Your areas and open groups' : 'All discoverable groups';

    if (!regions || regions.length === 0) {
        regionSelect.innerHTML = `<option value="">${defaultLabel}</option>`;
        return;
    }

    // Sort regions by name and create options
    const options = regions
        .slice()
        .sort((a, b) => a.name.localeCompare(b.name))
        .map(region => `<option value="${escapeHtml(region.id)}">${escapeHtml(region.name)}</option>`)
        .join('');

    regionSelect.innerHTML = `<option value="">${defaultLabel}</option>${options}`;
}

/**
 * Render group cards into the list container
 * @param {Object[]} groups - Array of group objects
 * @param {HTMLElement} listEl - Container to render into
 */
function renderGroupCards(groups, listEl) {
    listEl.innerHTML = groups.map(group => {
        const description = group.description || '';
        const truncatedDescription = description.length > 200
            ? description.substring(0, 200) + '...'
            : description;
        const tags = group.topic_tags || [];
        const memberCount = group.member_count || 0;
        const createdAt = group.created_at ? formatDate(group.created_at) : '';

        return `
            <a href="/groups/${escapeHtml(encodeURIComponent(group.id))}" class="group-card" data-link data-group-id="${group.id}">
                <div class="group-card__name">${escapeHtml(group.name)}</div>
                ${truncatedDescription ? `
                    <div class="group-card__description">${escapeHtml(truncatedDescription)}</div>
                ` : ''}
                ${tags.length > 0 ? `
                    <div class="group-card__tags">
                        ${tags.map(tag => `<span class="tag-badge">${escapeHtml(tag)}</span>`).join('')}
                    </div>
                ` : ''}
                <div class="group-card__meta">
                    <span>${memberCount} member${memberCount !== 1 ? 's' : ''}</span>
                    ${createdAt ? `<span>Created ${createdAt}</span>` : ''}
                    ${group.visibility === 'unlisted' ? '<span>Unlisted</span>' : ''}
                </div>
            </a>
        `;
    }).join('');
}

/**
 * Bind browse section event handlers (region filter + name search)
 */
function bindBrowseEvents() {
    const regionFilter = document.getElementById('region-filter');
    const nameSearch = document.getElementById('name-search');

    if (regionFilter) {
        regionFilter.addEventListener('change', () => filterBrowseGroups());
    }
    if (nameSearch) {
        nameSearch.addEventListener('input', () => filterBrowseGroups());
    }
}

/**
 * Filter displayed browse groups by region and name
 */
function filterBrowseGroups() {
    const regionFilter = document.getElementById('region-filter');
    const nameSearch = document.getElementById('name-search');
    const listEl = document.getElementById('browse-groups-list');
    const emptyEl = document.getElementById('browse-empty');

    const selectedRegion = regionFilter?.value || '';
    const nameQuery = (nameSearch?.value || '').toLowerCase().trim();
    const verified = isPostcardVerified();

    let filtered = allBrowseGroups;

    if (selectedRegion) {
        filtered = filtered.filter(group =>
            (group.regions || []).some(r => r.id === selectedRegion)
        );
    }

    if (nameQuery) {
        filtered = filtered.filter(group => {
            const name = (group.name || '').toLowerCase();
            const description = (group.description || '').toLowerCase();
            const tags = (group.topic_tags || []).map(t => t.toLowerCase());

            return name.includes(nameQuery) ||
                description.includes(nameQuery) ||
                tags.some(tag => tag.includes(nameQuery));
        });
    }

    if (filtered.length === 0) {
        listEl.style.display = 'none';
        const titleEl = emptyEl.querySelector('.empty-state__title');
        const descEl = emptyEl.querySelector('.empty-state__description');

        if (nameQuery) {
            // Keep original text when search returned nothing
            titleEl.textContent = 'No Groups Found';
            descEl.textContent = 'No groups match your filters. Try different keywords or region.';
        } else if (selectedRegion) {
            // No groups in selected region
            if (verified) {
                titleEl.textContent = 'No listed groups in this area yet.';
                descEl.innerHTML = 'Groups appear here when organizers in this area create them.';
            } else {
                titleEl.textContent = 'No groups are open to unverified users yet.';
                descEl.innerHTML = `<a href="/verify">Verify your address</a> to see more groups.`;
            }
        } else {
            // No groups at all
            if (verified) {
                titleEl.textContent = 'No listed groups in your areas yet.';
                descEl.innerHTML = `<a href="/groups/create">Start a group</a> to get the conversation going.`;
            } else {
                titleEl.textContent = 'No groups are open to unverified users yet.';
                descEl.innerHTML = `<a href="/verify">Verify your address</a> to see more groups.`;
            }
        }
        emptyEl.style.display = '';
    } else {
        emptyEl.style.display = 'none';
        listEl.style.display = '';
        renderGroupCards(filtered, listEl);
    }
}

// Topic board moved to Connections page (/connections)

// ---------------------------------------------------------------------------
// Utilities
// ---------------------------------------------------------------------------

/**
 * Format an ISO date string for display
 * @param {string} dateStr - ISO date string
 * @returns {string} Formatted date
 */
function formatDate(dateStr) {
    try {
        const date = new Date(dateStr);
        return date.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
    } catch {
        return '';
    }
}


export function cleanup() {
    allBrowseGroups = [];
}

export default { render, cleanup };
