import { test } from 'node:test';
import assert from 'node:assert';
import { invitationResponseBody } from './groups.js';

test('invitationResponseBody - accept action', () => {
	const result = invitationResponseBody('accept');
	assert.deepStrictEqual(result, { accept: true });
});

test('invitationResponseBody - decline action', () => {
	const result = invitationResponseBody('decline');
	assert.deepStrictEqual(result, { accept: false });
});

test('invitationResponseBody - unknown action throws', () => {
	assert.throws(
		() => invitationResponseBody('invalid'),
		/Invalid action: invalid/
	);
});
