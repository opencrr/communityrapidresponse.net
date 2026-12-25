import { test, beforeEach } from 'node:test';
import assert from 'node:assert';

function makeStorage() {
    const m = new Map();
    return {
        getItem: (k) => (m.has(k) ? m.get(k) : null),
        setItem: (k, v) => { m.set(k, String(v)); },
        removeItem: (k) => { m.delete(k); },
    };
}

let replaced;
function setLocation(pathname, hash = '') {
    global.window.location = { pathname, hash, search: '', origin: 'https://x.test' };
}

global.window = { sessionStorage: makeStorage(), history: { state: null, replaceState: (...a) => { replaced = a; } } };
setLocation('/');

const m = await import('./inviteLink.js');
const KEY = 'crr-pending-join';

beforeEach(() => {
    global.window.sessionStorage = makeStorage();
    replaced = null;
    setLocation('/');
    m.takePendingJoin();
});

test('parseInviteToken', () => {
    assert.strictEqual(m.parseInviteToken('https://x.test/join#abc'), 'abc');
    assert.strictEqual(m.parseInviteToken('  abc  '), 'abc');
    assert.strictEqual(m.parseInviteToken(''), '');
    assert.strictEqual(m.parseInviteToken('https://host/extra/join#abc'), 'abc');
    assert.strictEqual(m.parseInviteToken('https://x.test/join'), '');
    assert.strictEqual(m.parseInviteToken('a#b#c'), 'c');
});

test('capture stores, removes fragment, and take returns once', () => {
    setLocation('/join', '#tok');
    m.capturePendingJoin();
    assert.ok(replaced);
    assert.strictEqual(m.postLoginPath(), '/join');
    assert.strictEqual(m.takePendingJoin(), 'tok');
    assert.strictEqual(m.takePendingJoin(), '');
    assert.strictEqual(m.postLoginPath(), '/groups');
});

test('empty fragment or other path stores nothing', () => {
    setLocation('/join', '');
    m.capturePendingJoin();
    setLocation('/groups', '#tok');
    m.capturePendingJoin();
    assert.strictEqual(m.takePendingJoin(), '');
});

function storeExpired() {
    global.window.sessionStorage.setItem(KEY, JSON.stringify({ token: 'old', at: Date.now() - 61 * 60 * 1000 }));
}

test('expired token deleted by capture, take and postLoginPath', () => {
    storeExpired();
    m.capturePendingJoin();
    assert.strictEqual(global.window.sessionStorage.getItem(KEY), null);

    storeExpired();
    assert.strictEqual(m.takePendingJoin(), '');
    assert.strictEqual(global.window.sessionStorage.getItem(KEY), null);

    storeExpired();
    assert.strictEqual(m.postLoginPath(), '/groups');
    assert.strictEqual(global.window.sessionStorage.getItem(KEY), null);
});

test('helpers work when sessionStorage access throws', () => {
    Object.defineProperty(global.window, 'sessionStorage', {
        configurable: true,
        get() { throw new Error('denied'); },
    });
    setLocation('/join', '#tok');
    m.capturePendingJoin();
    assert.ok(replaced);
    assert.strictEqual(m.postLoginPath(), '/join');
    assert.strictEqual(m.takePendingJoin(), 'tok');
    assert.strictEqual(m.postLoginPath(), '/groups');
    delete global.window.sessionStorage;
});

test('joinErrorMessage', () => {
    const e = (status, error) => ({ status, data: { error } });
    const invalid = 'This invite link is not valid or has expired. Ask the person who sent it for a new one.';
    assert.strictEqual(m.joinErrorMessage(e(429, 'rate_limited')), 'Too many attempts. Try again later.');
    assert.strictEqual(m.joinErrorMessage(e(429, 'rate_limit_exceeded')), 'Too many attempts. Try again later.');
    assert.strictEqual(m.joinErrorMessage(e(404, 'not_found')), invalid);
    assert.strictEqual(m.joinErrorMessage(e(410, 'expired')), invalid);
    assert.strictEqual(m.joinErrorMessage(e(410, 'exhausted')), invalid);
    assert.strictEqual(m.joinErrorMessage(e(403, 'blocked')), "You can't join this group.");
    assert.strictEqual(m.joinErrorMessage(e(409, 'already_member')), "You're already a member of the group this link is for.");
    assert.strictEqual(m.joinErrorMessage(e(500, 'x')), 'Could not join the group. Please try again.');
    assert.strictEqual(m.joinErrorMessage(new Error('boom')), 'Could not join the group. Please try again.');
});

test('joinAndOpen opens the group from the response', async () => {
    let nav;
    const resp = await m.joinAndOpen('t', {
        joinViaLink: async (t) => { assert.strictEqual(t, 't'); return { group_id: 'A' }; },
        navigate: (p) => { nav = p; },
    });
    assert.strictEqual(nav, '/groups/A');
    assert.strictEqual(resp.group_id, 'A');
});

test('joinAndOpen propagates errors', async () => {
    await assert.rejects(m.joinAndOpen('t', { joinViaLink: async () => { throw new Error('x'); }, navigate: () => {} }));
});
