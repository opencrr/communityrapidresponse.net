import { test } from 'node:test';
import assert from 'node:assert';
import { render } from './privacy.js';

test('privacy page contains required content', async () => {
	const container = { innerHTML: '' };
	await render(container);

	assert.match(container.innerHTML, /OpenStreetMap \(Nominatim\)/);
	assert.match(container.innerHTML, /IP address and browser details/);
	assert.match(container.innerHTML, /Encryption keys/);
});

test('privacy page does not contain removed content', async () => {
	const container = { innerHTML: '' };
	await render(container);

	assert.doesNotMatch(container.innerHTML, /gone from/);
	assert.doesNotMatch(container.innerHTML, /consensus/);
});
