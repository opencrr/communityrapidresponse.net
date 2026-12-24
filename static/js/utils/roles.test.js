/**
 * Member Role Tests
 * Tests the getMemberRole function with node:test
 */

import test from 'node:test';
import assert from 'node:assert';
import { getMemberRole, getMemberRoleBadge } from './roles.js';

test('getMemberRole returns Admin when is_admin is true', () => {
    const result = getMemberRole(true, 'member');
    assert.strictEqual(result, 'Admin');
});

test('getMemberRole returns Trusted when is_admin is false and trust_level is trusted', () => {
    const result = getMemberRole(false, 'trusted');
    assert.strictEqual(result, 'Trusted');
});

test('getMemberRole returns Member when is_admin is false and trust_level is member', () => {
    const result = getMemberRole(false, 'member');
    assert.strictEqual(result, 'Member');
});

test('getMemberRoleBadge returns Admin badge HTML when is_admin is true', () => {
    const result = getMemberRoleBadge(true, 'member');
    assert.strictEqual(result, '<span class="badge badge--info">Admin</span>');
});

test('getMemberRoleBadge returns Trusted badge HTML when is_admin is false and trust_level is trusted', () => {
    const result = getMemberRoleBadge(false, 'trusted');
    assert.strictEqual(result, '<span class="badge badge--warning">Trusted</span>');
});

test('getMemberRoleBadge returns Member text when is_admin is false and trust_level is member', () => {
    const result = getMemberRoleBadge(false, 'member');
    assert.strictEqual(result, 'Member');
});
