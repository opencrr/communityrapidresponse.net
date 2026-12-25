import { test } from 'node:test';
import assert from 'node:assert';
import * as store from './store.js';

// Mock localStorage for store initialization
const localStorageMock = (() => {
    let store = {};
    return {
        getItem: (key) => store[key] || null,
        setItem: (key, value) => { store[key] = value.toString(); },
        removeItem: (key) => { delete store[key]; },
        clear: () => { store = {}; }
    };
})();
global.localStorage = localStorageMock;

// Helper to set up user state
function setupUserState(overrides = {}) {
    const user = {
        id: 'user-123',
        username: 'testuser',
        email: 'test@example.com',
        postcard_verified: false,
        vouch_verified: false,
        is_superuser: false,
        is_blocked: false,
        ...overrides
    };
    store.setUser(user);
}

test('getVerificationStatus - blocked user', () => {
    setupUserState({ is_blocked: true });
    const status = store.getVerificationStatus();
    assert.strictEqual(status.label, 'Restricted');
    assert.strictEqual(status.description, 'Your account access has been restricted by moderators');
});

test('getVerificationStatus - superuser', () => {
    setupUserState({ is_superuser: true });
    const status = store.getVerificationStatus();
    assert.strictEqual(status.label, 'Superuser');
    assert.strictEqual(status.description, 'Global admin access to all regions');
});

test('getVerificationStatus - postcard and vouch verified', () => {
    setupUserState({ postcard_verified: true, vouch_verified: true });
    const status = store.getVerificationStatus();
    assert.strictEqual(status.label, 'Address verified');
    assert.strictEqual(status.description, 'You\'ve verified an address. Join or start a group to use its chats.');
});

test('getVerificationStatus - postcard only', () => {
    setupUserState({ postcard_verified: true, vouch_verified: false });
    const status = store.getVerificationStatus();
    assert.strictEqual(status.label, 'Address verified');
    assert.strictEqual(status.description, 'You\'ve verified an address. Join or start a group to use its chats.');
});

test('getVerificationStatus - vouch only', () => {
    setupUserState({ postcard_verified: false, vouch_verified: true });
    const status = store.getVerificationStatus();
    assert.strictEqual(status.label, 'Not verified');
    assert.strictEqual(status.description, 'Verify your address to see and join groups in your area.');
});

test('getVerificationStatus - neither verified', () => {
    setupUserState({ postcard_verified: false, vouch_verified: false });
    const status = store.getVerificationStatus();
    assert.strictEqual(status.label, 'Not verified');
    assert.strictEqual(status.description, 'Verify your address to see and join groups in your area.');
});
