import { test } from 'node:test';
import assert from 'node:assert';
import {
    getConnectionName,
    formatMemberGroupsString,
    formatMemberGroupsPills,
    getMemberGroupLink,
} from './connectionDisplay.js';

test('getConnectionName returns connection.name if present', () => {
    const connection = {
        name: 'My Connection',
        member_groups: [
            { group_name: 'Group A', group_id: 'id-a' },
            { group_name: 'Group B', group_id: 'id-b' },
        ],
    };
    assert.strictEqual(getConnectionName(connection), 'My Connection');
});

test('getConnectionName joins member group names with " & " if name is not present', () => {
    const connection = {
        member_groups: [
            { group_name: 'Group A', group_id: 'id-a' },
            { group_name: 'Group B', group_id: 'id-b' },
        ],
    };
    assert.strictEqual(getConnectionName(connection), 'Group A & Group B');
});

test('getConnectionName returns "Connection" if no name and no member_groups', () => {
    const connection = { member_groups: [] };
    assert.strictEqual(getConnectionName(connection), 'Connection');
});

test('getConnectionName returns "Connection" if no name and member_groups is null', () => {
    const connection = {};
    assert.strictEqual(getConnectionName(connection), 'Connection');
});

test('getConnectionName returns plain text from group_name, not escaped', () => {
    const connection = {
        member_groups: [
            { group_name: 'Food & Water', group_id: 'id-a' },
        ],
    };
    assert.strictEqual(getConnectionName(connection), 'Food & Water');
});

test('formatMemberGroupsString returns empty string if no member_groups', () => {
    assert.strictEqual(formatMemberGroupsString([]), '');
    assert.strictEqual(formatMemberGroupsString(null), '');
    assert.strictEqual(formatMemberGroupsString(undefined), '');
});

test('formatMemberGroupsString joins escaped group names with " · "', () => {
    const memberGroups = [
        { group_name: 'Group A', group_id: 'id-a' },
        { group_name: 'Group B', group_id: 'id-b' },
    ];
    assert.strictEqual(
        formatMemberGroupsString(memberGroups),
        'Group A · Group B'
    );
});

test('formatMemberGroupsString escapes group names once', () => {
    const memberGroups = [
        { group_name: 'Food & Water', group_id: 'id-a' },
    ];
    assert.strictEqual(
        formatMemberGroupsString(memberGroups),
        'Food &amp; Water'
    );
});

test('formatMemberGroupsString does not double-escape', () => {
    const memberGroups = [
        { group_name: 'Food & Water', group_id: 'id-a' },
    ];
    const result = formatMemberGroupsString(memberGroups);
    assert.strictEqual(result, 'Food &amp; Water');
    assert.strictEqual(result.includes('&amp;amp;'), false);
});

test('formatMemberGroupsPills returns empty array if no member_groups', () => {
    assert.deepStrictEqual(formatMemberGroupsPills([]), []);
    assert.deepStrictEqual(formatMemberGroupsPills(null), []);
    assert.deepStrictEqual(formatMemberGroupsPills(undefined), []);
});

test('formatMemberGroupsPills returns array of escaped group names', () => {
    const memberGroups = [
        { group_name: 'Group A', group_id: 'id-a' },
        { group_name: 'Group B', group_id: 'id-b' },
    ];
    assert.deepStrictEqual(
        formatMemberGroupsPills(memberGroups),
        ['Group A', 'Group B']
    );
});

test('formatMemberGroupsPills escapes HTML special characters', () => {
    const memberGroups = [
        { group_name: 'Food & Water', group_id: 'id-a' },
        { group_name: '<Script>', group_id: 'id-b' },
    ];
    assert.deepStrictEqual(
        formatMemberGroupsPills(memberGroups),
        ['Food &amp; Water', '&lt;Script&gt;']
    );
});

test('getMemberGroupLink returns escaped group_id', () => {
    const group = { group_name: 'Test', group_id: 'my-id-123' };
    assert.strictEqual(getMemberGroupLink(group), 'my-id-123');
});

test('getMemberGroupLink escapes special characters in group_id', () => {
    const group = { group_name: 'Test', group_id: 'id<>&"' };
    assert.strictEqual(getMemberGroupLink(group), 'id&lt;&gt;&amp;&quot;');
});
