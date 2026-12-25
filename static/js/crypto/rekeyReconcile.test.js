import test from 'node:test';
import assert from 'node:assert';
import { reconcileRekeyPending } from './rekeyReconcile.js';
import { markRekeyPending, isRekeyPending } from './recoveryOutcome.js';

const memStorage = () => {
    const m = new Map();
    return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, v), removeItem: (k) => m.delete(k) };
};
const pendingErr = () => Object.assign(new Error('pending'), { status: 409, data: { error: 'key_pending' } });

function fakeApi(secrets) {
    return {
        listMyConnections: async () => ({ connections: [{ id: 'k1' }] }),
        listConnectionSignalGroups: async (kid) => ({ signal_groups: [{ id: `${kid}-c`, access_tier: 'member' }] }),
        getConnectionChatSecret: async (kid, cid) => { if (secrets[cid] === 'pending') throw pendingErr(); return {}; },
        listMyGroups: async () => ({ groups: [{ id: 'g1' }, { id: 'g2' }] }),
        listSignalGroups: async (gid) => ({ signal_groups: [{ id: `${gid}-c`, access_tier: 'member' }, { id: `${gid}-open`, access_tier: 'open' }] }),
        getSignalGroupSecret: async (gid, cid) => { if (secrets[cid] === 'pending') throw pendingErr(); if (secrets[cid] === 'boom') throw new Error('x'); return {}; },
    };
}

test('marker stays while any group is still pending', async () => {
    const s = memStorage();
    markRekeyPending('u', s);
    assert.strictEqual(await reconcileRekeyPending('u', fakeApi({ 'g1-c': 'ok', 'g2-c': 'pending' }), s), 'pending');
    assert.strictEqual(isRekeyPending('u', s), true);
});

test('marker clears only when every restricted chat is usable', async () => {
    const s = memStorage();
    markRekeyPending('u', s);
    assert.strictEqual(await reconcileRekeyPending('u', fakeApi({}), s), 'usable');
    assert.strictEqual(isRekeyPending('u', s), false);
});

test('lookup failure keeps the marker', async () => {
    const s = memStorage();
    markRekeyPending('u', s);
    assert.strictEqual(await reconcileRekeyPending('u', fakeApi({ 'g1-c': 'boom' }), s), 'unknown');
    assert.strictEqual(isRekeyPending('u', s), true);
});

test('marker stays while a connection chat is still pending', async () => {
    const s = memStorage();
    markRekeyPending('u', s);
    assert.strictEqual(await reconcileRekeyPending('u', fakeApi({ 'k1-c': 'pending' }), s), 'pending');
    assert.strictEqual(isRekeyPending('u', s), true);
});
