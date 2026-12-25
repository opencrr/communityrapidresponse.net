import { test } from 'node:test';
import assert from 'node:assert';
import { render } from './home.js';

test('home page has exactly one h1', () => {
	const container = { innerHTML: '' };
	render(container);

	const h1Count = (container.innerHTML.match(/<h1/g) || []).length;
	assert.equal(h1Count, 1, 'should have exactly one <h1>');
});

test('home page h1 contains correct text', () => {
	const container = { innerHTML: '' };
	render(container);

	assert.match(container.innerHTML, /<h1>Choose who sees your Signal invite links\.<\/h1>/);
});

test('home page has seven sections', () => {
	const container = { innerHTML: '' };
	render(container);

	const sectionCount = (container.innerHTML.match(/<section/g) || []).length;
	assert.equal(sectionCount, 7, 'should have exactly seven <section>s');
});

test('home page contains required links', () => {
	const container = { innerHTML: '' };
	render(container);

	assert.match(container.innerHTML, /href="\/register"/);
	assert.match(container.innerHTML, /href="\/login"/);
	assert.match(container.innerHTML, /href="\/about"/);
	assert.match(container.innerHTML, /href="\/privacy"/);
	assert.match(container.innerHTML, /href="\/help"/);
});

test('home page does not contain /communities link', () => {
	const container = { innerHTML: '' };
	render(container);

	assert.doesNotMatch(container.innerHTML, /href="\/communities/);
});

test('home page does not contain mapbox references', () => {
	const container = { innerHTML: '' };
	render(container);

	assert.doesNotMatch(container.innerHTML, /mapboxgl/);
	assert.doesNotMatch(container.innerHTML, /mapbox-gl/);
	assert.doesNotMatch(container.innerHTML, /api\.mapbox\.com/);
});

test('home page does not contain img, svg, iframe or script tags', () => {
	const container = { innerHTML: '' };
	render(container);

	assert.doesNotMatch(container.innerHTML, /<img/);
	assert.doesNotMatch(container.innerHTML, /<svg/);
	assert.doesNotMatch(container.innerHTML, /<iframe/);
	assert.doesNotMatch(container.innerHTML, /<script/);
});

test('home page only contains github http url', () => {
	const container = { innerHTML: '' };
	render(container);

	const httpMatches = container.innerHTML.match(/https?:\/\/[^\s"]+/g) || [];
	assert.equal(httpMatches.length, 1, `should have exactly one HTTP URL, found ${httpMatches.length}: ${httpMatches.join(', ')}`);
	assert.equal(httpMatches[0], 'https://github.com/opencrr/communityrapidresponse.net', `HTTP URL should be the GitHub repo, found: ${httpMatches[0]}`);
});

test('home page does not contain forbidden phrases', () => {
	const container = { innerHTML: '' };
	render(container);

	const html = container.innerHTML.toLowerCase();
	assert.doesNotMatch(html, /\bverified group\b/i);
	assert.doesNotMatch(html, /\bofficial\b/i);
	assert.doesNotMatch(html, /\bendorsed\b/i);
	assert.doesNotMatch(html, /\bcommunity network\b/i);
});
