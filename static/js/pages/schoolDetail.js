/**
 * School detail page
 * Shows school info and links to the associated group (if any).
 * Membership, vouching, signal groups, and members are all on the group page.
 */

import { getSchool, joinSchool, getDistrict, districtToFeature } from '../api/schools.js';
import { initMap, addRegionsLayer, destroyMap } from '../components/map.js';
import { isAuthenticated } from '../utils/store.js';
import { navigate } from '../app.js';
import toast from '../components/toast.js';
import { escapeHtml } from '../utils/html.js';
import { loadMapbox } from '../utils/loadMapbox.js';

let schoolMapInstance = null;
let renderToken = null;

/**
 * Render the school detail page
 * @param {HTMLElement} container - Container element
 * @param {Object} params - Route params with id
 */
export async function render(container, params) {
    const token = {};
    renderToken = token;
    const schoolId = params.id;

    container.innerHTML = `
        <div class="page">
            <div class="page__container">
                <div class="loading">
                    <div class="spinner spinner--lg"></div>
                </div>
            </div>
        </div>
    `;

    try {
        const school = await getSchool(schoolId);
        if (token !== renderToken) return;
        renderSchoolDetail(container, school);
    } catch (error) {
        console.error('Failed to load school:', error);
        if (token !== renderToken) return;
        container.innerHTML = `
            <div class="page page--centered">
                <div class="empty-state">
                    <div class="empty-state__icon">&#x26A0;</div>
                    <h3 class="empty-state__title">School Not Found</h3>
                    <p class="empty-state__description">
                        The school you're looking for doesn't exist or could not be loaded.
                    </p>
                    <a href="/schools" class="btn btn--primary" data-link>Browse Schools</a>
                </div>
            </div>
        `;
    }
}

/**
 * Render school detail content
 */
function renderSchoolDetail(container, school) {
    const authenticated = isAuthenticated();
    const hasGroup = !!school.group_id;

    let locationParts = [];
    if (school.city) locationParts.push(escapeHtml(school.city));
    if (school.state) locationParts.push(escapeHtml(school.state));
    const locationLine = locationParts.join(', ');

    container.innerHTML = `
        <div class="page">
            <div class="page__container">
                <div class="region-detail">
                    <!-- Breadcrumb -->
                    <nav class="region-detail__breadcrumb">
                        <a href="/schools" data-link>All Schools</a>
                        ${school.district_id && school.district_name ? `
                            &rsaquo; <a href="/school-districts/${escapeHtml(encodeURIComponent(school.district_id))}" data-link>${escapeHtml(school.district_name)}</a>
                        ` : ''}
                        &rsaquo; ${escapeHtml(school.name)}
                    </nav>

                    <!-- Header -->
                    <div class="region-detail__header">
                        <h1 class="page__title">${escapeHtml(school.name)}</h1>
                        ${locationLine ? `
                            <span class="region-item__type" style="margin-top: var(--space-2); display: inline-block;">
                                ${locationLine}
                            </span>
                        ` : ''}
                    </div>

                    <!-- Group Link or Join -->
                    ${authenticated ? renderGroupSection(school, hasGroup) : `
                        <div class="card" style="margin-top: var(--space-4);">
                            <div class="card__body text-center">
                                <p style="color: var(--color-gray-600);">
                                    Log in to join this school's community group.
                                </p>
                            </div>
                        </div>
                    `}

                    <!-- Map -->
                    ${school.latitude && school.longitude ? `
                        <div class="card mt-6">
                            <div class="card__body" style="padding: 0; height: 400px;">
                                <div class="map-container" id="school-map"></div>
                            </div>
                        </div>
                    ` : ''}
                </div>
            </div>
        </div>
    `;

    bindEvents(school);

    if (school.latitude && school.longitude) {
        initSchoolMap(school).catch(e => console.error('Failed to init map:', e));
    }
}

const INVITE_REQUIRED_MESSAGE =
    'This school already has a group. Ask one of its admins for an invite link to join.';

/**
 * Render the group section (link to existing group or join button)
 */
function renderGroupSection(school, hasGroup) {
    if (hasGroup) {
        return `
            <div class="card" style="margin-top: var(--space-4);">
                <div class="card__body text-center">
                    <p style="color: var(--color-gray-600); margin-bottom: var(--space-3);">
                        ${INVITE_REQUIRED_MESSAGE}
                    </p>
                    <a href="/groups/${escapeHtml(encodeURIComponent(school.group_id))}" class="btn btn--primary" data-link>View Group</a>
                </div>
            </div>
        `;
    }

    return `
        <div class="card" style="margin-top: var(--space-4);">
            <div class="card__body text-center">
                <p style="color: var(--color-gray-600); margin-bottom: var(--space-3);">
                    No community group exists for this school yet. Start the group to begin building your school community.
                </p>
                <button class="btn btn--primary" id="join-btn">Join School</button>
            </div>
        </div>
    `;
}

/**
 * Initialize school location map with optional district boundary
 */
async function initSchoolMap(school) {
    const token = renderToken;
    const mapContainer = document.getElementById('school-map');
    if (!mapContainer || token !== renderToken) return;

    await loadMapbox();
    if (token !== renderToken || !mapContainer.isConnected) return;

    destroyMap();

    const schoolCenter = [school.longitude, school.latitude];

    schoolMapInstance = initMap({
        container: mapContainer,
        center: schoolCenter,
        zoom: 13,
        interactive: true,
        onLoad: async (map) => {
            if (token !== renderToken) return;

            if (window.mapboxgl) {
                new window.mapboxgl.Marker({ color: '#ef4444' })
                    .setLngLat(schoolCenter)
                    .setPopup(new window.mapboxgl.Popup().setHTML(`<strong>${escapeHtml(school.name)}</strong>`))
                    .addTo(map);
            }

            if (school.district_id) {
                try {
                    const districtData = await getDistrict(school.district_id);
                    if (token !== renderToken) return;

                    if (districtData && districtData.geometry) {
                        const feature = districtToFeature(districtData);
                        const geojson = {
                            type: 'FeatureCollection',
                            features: [feature],
                        };
                        addRegionsLayer(map, geojson);
                    }
                } catch (districtError) {
                    console.warn('Could not load district boundary:', districtError);
                }
            }
        },
    });
}

/**
 * Bind event handlers
 */
function bindEvents(school) {
    const joinBtn = document.getElementById('join-btn');
    if (joinBtn) {
        joinBtn.addEventListener('click', async () => {
            const token = renderToken;
            joinBtn.disabled = true;
            joinBtn.textContent = 'Joining...';
            try {
                const result = await joinSchool(school.id);
                if (token !== renderToken) return;
                toast.success('School group created! Redirecting...');
                // Navigate to the new group page
                if (result.group_id) {
                    navigate(`/groups/${result.group_id}`);
                } else {
                    // Reload school detail to show the group link
                    const updatedSchool = await getSchool(school.id);
                    if (token !== renderToken) return;
                    const container = document.getElementById('main');
                    if (container) renderSchoolDetail(container, updatedSchool);
                }
            } catch (error) {
                if (token !== renderToken) return;
                if (error.data?.error === 'invite_required') {
                    // Group already exists; joining is by invite only. Neutral, not an error.
                    const cardBody = joinBtn.closest('.card__body');
                    if (cardBody) {
                        const message = error.data?.message || INVITE_REQUIRED_MESSAGE;
                        cardBody.innerHTML = `
                            <p style="color: var(--color-gray-600); margin-bottom: 0;">
                                ${escapeHtml(message)}
                            </p>
                        `;
                    }
                } else if (error.data?.error === 'verification_required') {
                    // Show verification required message with link to verification page
                    const cardBody = joinBtn.closest('.card__body');
                    if (cardBody) {
                        const message = error.data?.message || 'You need to verify your address to start a school group.';
                        cardBody.innerHTML = `
                            <p style="color: var(--color-red-600); margin-bottom: var(--space-3);">
                                ${escapeHtml(message)}
                            </p>
                            <a href="/verify" class="btn btn--primary" data-link>Verify Your Address</a>
                        `;
                    }
                } else {
                    toast.error(error.data?.message || error.message || 'Failed to join school');
                    joinBtn.disabled = false;
                    joinBtn.textContent = 'Join School';
                }
            }
        });
    }
}

export function cleanup() {
    renderToken = null;
    if (schoolMapInstance) {
        destroyMap();
        schoolMapInstance = null;
    }
}

export default { render, cleanup };
