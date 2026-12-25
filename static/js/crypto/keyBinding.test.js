/**
 * The browser's private key belongs to one account: storage binding, logout, and the unlock after login.
 */

import test from 'node:test';
import assert from 'node:assert';
import { installFakeIndexedDB } from './fakeIndexedDB.js';

const fake = installFakeIndexedDB();
globalThis.document = { cookie: '' };

const km = await import('./keyManager.js');
const crypt = await import('./index.js');
const { ApiError } = await import('../api/client.js');
const auth = await import('../api/auth.js');

const PASSWORD = 'correct horse battery';

test.beforeEach(() => {
    fake.reset();
    crypt.clearPendingUnlock();
});

async function newAccountKey(password = PASSWORD) {
    const keypair = await km.generateBackupableKeypair();
    const publicKey = await km.exportPublicKey(keypair.publicKey);
    const backup = await km.backupPrivateKey(keypair.privateKey, password);
    return {
        keypair,
        server: {
            public_key: publicKey,
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        },
    };
}

/** Local store with the key put there by the current version for this user. */
async function storeFor(userId, keypair) {
    return km.storeInIndexedDB(keypair, userId, await km.getKeyCounter());
}

/** An older record: no user id. */
async function storeUnbound(keypair) {
    await storeFor('x', keypair);
    const record = fake.data.get('user-keypair');
    delete record.userId;
}

const apiError = (status, error) => new ApiError(error || `status ${status}`, status, error ? { error } : null);

/** Fake server: `state.backup` is the stored backup (or null), calls are recorded. */
function fakeServer(state) {
    const calls = { getKeys: 0, uploadKeys: 0, updateKeys: 0, headers: [] };
    return {
        calls,
        getKeys: async (headers) => {
            calls.getKeys++;
            calls.headers.push(headers);
            if (state.getKeysHook) await state.getKeysHook(calls.getKeys);
            if (state.getKeysError) throw state.getKeysError;
            if (!state.backup) throw apiError(404);
            return state.backup;
        },
        uploadKeys: async (body) => {
            calls.uploadKeys++;
            if (state.uploadHook) await state.uploadHook();
            if (state.uploadError) throw state.uploadError;
            state.uploaded = body;
        },
        updateKeys: async (body) => {
            calls.updateKeys++;
            state.updated = body;
        },
    };
}

async function isExtractable(key) {
    try {
        await crypto.subtle.exportKey('jwk', key);
        return true;
    } catch {
        return false;
    }
}

// --- storage binding ---

test('a key stored for user A is not returned for user B, and is returned for A', async () => {
    const { keypair } = await newAccountKey();
    assert.notStrictEqual(await storeFor('A', keypair), null);
    assert.strictEqual(await km.loadFromIndexedDB('B'), null);
    assert.strictEqual(await km.hasLocalKey('B'), false);
    assert.ok(await km.loadFromIndexedDB('A'));
    assert.strictEqual(await km.hasLocalKey('A'), true);
    assert.strictEqual(await km.loadFromIndexedDB(undefined), null);
});

test('a stored record without a user id is treated as absent', async () => {
    const { keypair } = await newAccountKey();
    await storeUnbound(keypair);
    assert.strictEqual(await km.loadFromIndexedDB('A'), null);
    assert.strictEqual(await km.hasLocalKey('A'), false);
    assert.ok(await km.loadUnboundFromIndexedDB());
});

test('storing without a user id is rejected', async () => {
    const { keypair } = await newAccountKey();
    await assert.rejects(km.storeInIndexedDB(keypair, undefined, 0));
});

test('every write increments the counter, and a stale counter is refused', async () => {
    const { keypair } = await newAccountKey();
    assert.strictEqual(await km.getKeyCounter(), 0);
    assert.strictEqual(await km.storeInIndexedDB(keypair, 'A', 0), 1);
    assert.strictEqual(await km.storeInIndexedDB(keypair, 'A', 0), null);
    assert.strictEqual(await km.clearLocalKeysIf(0), null);
    assert.ok(await km.loadFromIndexedDB('A'));
    assert.strictEqual(await km.clearLocalKeysIf(1), 2);
    assert.strictEqual(await km.loadFromIndexedDB('A'), null);
    assert.strictEqual(await km.clearLocalKeys(), 3);
});

// --- logout and account deletion ---

test('logout clears the local key even when POST /auth/logout fails', async () => {
    const { keypair } = await newAccountKey();
    await storeFor('A', keypair);
    crypt.setPendingUnlock(PASSWORD, 'A', 0);
    globalThis.fetch = async () => { throw new TypeError('fetch failed'); };
    await assert.rejects(auth.logout());
    assert.strictEqual(await km.loadFromIndexedDB('A'), null);
    assert.strictEqual(await crypt.completePendingUnlock({ id: 'A' }, { unlockForUser: async () => 'used' }), null);
});

test('a failed account deletion leaves the local key; a successful one removes it', async () => {
    const { keypair } = await newAccountKey();
    await storeFor('A', keypair);
    globalThis.fetch = async () => ({
        status: 403, ok: false,
        headers: { get: () => 'application/json' },
        json: async () => ({ error: 'invalid_password' }),
    });
    await assert.rejects(auth.deleteAccount('wrong'));
    assert.ok(await km.loadFromIndexedDB('A'));

    globalThis.fetch = async () => ({ status: 204, ok: true, headers: { get: () => null } });
    await auth.deleteAccount(PASSWORD);
    assert.strictEqual(await km.loadFromIndexedDB('A'), null);
});

// --- unlockForUser ---

test('unlock restores on 200', async () => {
    const { server: backup } = await newAccountKey();
    const server = fakeServer({ backup });
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'unlocked');
    assert.ok(await km.loadFromIndexedDB('A'));
    assert.strictEqual(server.calls.uploadKeys, 0);
    assert.deepStrictEqual(server.calls.headers[0], { 'X-Expected-User-ID': 'A' });
});

test('unlock initializes only on 404', async () => {
    const state = { backup: null };
    const server = fakeServer(state);
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(server.calls.uploadKeys, 1);
    assert.strictEqual(state.uploaded.current_password, PASSWORD);
    assert.ok(await km.loadFromIndexedDB('A'));
});

test('unlock neither restores nor initializes on 500 or a network error', async () => {
    for (const error of [apiError(500), apiError(0)]) {
        fake.reset();
        const server = fakeServer({ getKeysError: error });
        const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
        assert.strictEqual(r.status, 'failure');
        assert.strictEqual(server.calls.uploadKeys, 0);
        assert.strictEqual(await km.hasLocalKey('A'), false);
    }
});

test('a 500 leaves another account\'s key where it is', async () => {
    const { keypair } = await newAccountKey();
    await storeFor('B', keypair);
    const server = fakeServer({ getKeysError: apiError(500) });
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'failure');
    assert.ok(await km.loadFromIndexedDB('B'));
});

test('another account\'s key is replaced by this account\'s backup', async () => {
    const other = await newAccountKey();
    await storeFor('B', other.keypair);
    const { server: backup } = await newAccountKey();
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), fakeServer({ backup }));
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(await km.loadFromIndexedDB('B'), null);
    assert.ok(await km.loadFromIndexedDB('A'));
});

test('409 keys_exist on initialize restores the existing key', async () => {
    const { server: existing } = await newAccountKey();
    const state = { backup: null, uploadError: apiError(409, 'keys_exist') };
    const server = fakeServer(state);
    state.uploadHook = async () => { state.backup = existing; };
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(server.calls.uploadKeys, 1);
    assert.ok(await km.loadFromIndexedDB('A'));
});

test('a failed restore (wrong password) is backup-locked and uploads nothing', async () => {
    const { server: backup } = await newAccountKey('another password');
    const server = fakeServer({ backup });
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'backup-locked');
    assert.strictEqual(server.calls.uploadKeys, 0);
    assert.strictEqual(await km.hasLocalKey('A'), false);
});

test('a backup that decrypts but does not match the public key is backup-locked, also after a 409', async () => {
    const real = await newAccountKey();
    const stranger = await newAccountKey();
    // Opens with the password, but the public key is someone else's.
    const mismatched = { ...real.server, public_key: stranger.server.public_key };

    let server = fakeServer({ backup: mismatched });
    let r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'backup-locked');
    assert.strictEqual(server.calls.uploadKeys, 0);
    assert.strictEqual(await km.hasLocalKey('A'), false);

    fake.reset();
    const state = { backup: null, uploadError: apiError(409, 'keys_exist') };
    server = fakeServer(state);
    state.uploadHook = async () => { state.backup = mismatched; };
    r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'backup-locked');
    assert.strictEqual(server.calls.uploadKeys, 1, 'only the one create-only attempt');
    assert.strictEqual(await km.hasLocalKey('A'), false);
});

test('a matching old record without a user id is kept and gains the user id', async () => {
    const { keypair, server: backup } = await newAccountKey();
    await storeUnbound(keypair);
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), fakeServer({ backup }));
    assert.strictEqual(r.status, 'unlocked');
    const kept = await km.loadFromIndexedDB('A');
    assert.strictEqual(kept.privateKey, keypair.privateKey);
});

test('a network error leaves an old record without a user id untouched', async () => {
    const { keypair } = await newAccountKey();
    await storeUnbound(keypair);
    const counter = await km.getKeyCounter();
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, counter, fakeServer({ getKeysError: apiError(0) }));
    assert.strictEqual(r.status, 'failure');
    assert.ok(await km.loadUnboundFromIndexedDB());
    assert.strictEqual(await km.getKeyCounter(), counter);
});

test('a non-matching old record is cleared and replaced from the backup', async () => {
    const old = await newAccountKey();
    await storeUnbound(old.keypair);
    const { server: backup } = await newAccountKey();
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), fakeServer({ backup }));
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(await km.loadUnboundFromIndexedDB(), null);
    assert.notStrictEqual((await km.loadFromIndexedDB('A')).privateKey, old.keypair.privateKey);
});

test('startup adoption adds the id to a matching record and clears the others', async () => {
    const { keypair, server: backup } = await newAccountKey();
    await storeUnbound(keypair);
    let r = await crypt.adoptUnboundKey('A', await km.getKeyCounter(), fakeServer({ backup }));
    assert.strictEqual(r.outcome, 'adopted');
    assert.ok(await km.loadFromIndexedDB('A'));

    fake.reset();
    await storeUnbound(keypair);
    r = await crypt.adoptUnboundKey('A', await km.getKeyCounter(), fakeServer({ backup: null }));
    assert.strictEqual(r.outcome, 'cleared');
    assert.strictEqual(await km.loadUnboundFromIndexedDB(), null);

    fake.reset();
    await storeUnbound(keypair);
    r = await crypt.adoptUnboundKey('A', await km.getKeyCounter(), fakeServer({ getKeysError: apiError(500) }));
    assert.strictEqual(r.outcome, 'error');
    assert.ok(await km.loadUnboundFromIndexedDB());
});

test('a login whose backup opens keeps a matching extractable key extractable, and a later reset refreshes the backup', async () => {
    const { keypair, server: backup } = await newAccountKey();
    await storeFor('A', keypair);
    let server = fakeServer({ backup });
    let r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'unlocked');
    const kept = await km.loadFromIndexedDB('A');
    assert.strictEqual(kept.privateKey, keypair.privateKey);
    assert.strictEqual(await isExtractable(kept.privateKey), true);

    // Password reset: the server backup is wrapped with a password the user no longer has.
    const state = { backup: (await newAccountKey('old password')).server };
    state.backup.public_key = backup.public_key;
    server = fakeServer(state);
    r = await crypt.unlockForUser({ id: 'A' }, 'new password 123', await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(server.calls.updateKeys, 1);
    await km.restorePrivateKey(state.updated.wrapped_private_key, state.updated.key_salt, state.updated.key_iv, 'new password 123');
});

test('an old record without a user id, exportable with a stale backup, has its backup refreshed', async () => {
    const { keypair, server: matching } = await newAccountKey('old password');
    await storeUnbound(keypair);
    const server = fakeServer({ backup: matching });
    const r = await crypt.unlockForUser({ id: 'A' }, 'new password 123', await km.getKeyCounter(), server);
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(server.calls.updateKeys, 1);
    assert.strictEqual((await km.loadFromIndexedDB('A')).privateKey, keypair.privateKey);
});

test('regeneration-required keeps a matching local key with a warning, and clears a non-matching one', async () => {
    const { keypair, server: backup } = await newAccountKey('old password');
    // The local key is not extractable, so it cannot refresh the backup.
    const nonExtractable = {
        publicKey: keypair.publicKey,
        privateKey: await km.restorePrivateKey(backup.wrapped_private_key, backup.key_salt, backup.key_iv, 'old password'),
    };
    await storeFor('A', nonExtractable);
    let r = await crypt.unlockForUser({ id: 'A' }, 'new password 123', await km.getKeyCounter(), fakeServer({ backup }));
    assert.strictEqual(r.status, 'unlocked');
    assert.strictEqual(r.warning, crypt.ONLY_COPY_WARNING);
    assert.ok(await km.loadFromIndexedDB('A'));

    fake.reset();
    const other = await newAccountKey();
    await storeFor('A', other.keypair);
    r = await crypt.unlockForUser({ id: 'A' }, 'new password 123', await km.getKeyCounter(), fakeServer({ backup }));
    assert.strictEqual(r.status, 'backup-locked');
    assert.strictEqual(await km.loadFromIndexedDB('A'), null);
});

// --- races ---

test('a logout between the login response and the start of the unlock stops the unlock', async () => {
    const { server: backup } = await newAccountKey();
    const counter = await km.getKeyCounter();
    await km.clearLocalKeys(); // logout in another tab
    const r = await crypt.unlockForUser({ id: 'A' }, PASSWORD, counter, fakeServer({ backup }));
    assert.strictEqual(r.status, 'stopped');
    assert.strictEqual(await km.hasLocalKey('A'), false);

    const server = fakeServer({ backup: null });
    const r2 = await crypt.unlockForUser({ id: 'A' }, PASSWORD, counter, server);
    assert.strictEqual(r2.status, 'stopped');
    assert.strictEqual(server.calls.uploadKeys, 0);
});

for (const [name, pauseAt] of [['before its clear', 1], ['before its store', 2]]) {
    test(`an unlock for A paused ${name} while A logs out and B signs in changes nothing of B's`, async () => {
        const { server: backup } = await newAccountKey();
        const bKey = await newAccountKey();
        let release;
        const gate = new Promise((resolve) => { release = resolve; });
        let paused;
        const reached = new Promise((resolve) => { paused = resolve; });
        const state = {
            backup,
            getKeysHook: async (n) => {
                if (n === pauseAt) {
                    paused();
                    await gate;
                }
            },
        };
        const pending = crypt.unlockForUser({ id: 'A' }, PASSWORD, await km.getKeyCounter(), fakeServer(state));
        await reached;

        await km.clearLocalKeys(); // A logs out
        await storeFor('B', bKey.keypair); // B signs in and unlocks
        release();
        const r = await pending;

        assert.strictEqual(r.status, 'stopped');
        assert.strictEqual((await km.loadFromIndexedDB('B')).privateKey, bKey.keypair.privateKey);
        assert.strictEqual(await km.loadFromIndexedDB('A'), null);
    });
}

// --- pending unlock ---

test('a pending password for A is not used for B', async () => {
    let used = 0;
    crypt.setPendingUnlock(PASSWORD, 'A', 0);
    const r = await crypt.completePendingUnlock({ id: 'B' }, { unlockForUser: async () => { used++; } });
    assert.strictEqual(r, null);
    assert.strictEqual(used, 0);
    // and it was taken: A cannot use it afterwards either
    assert.strictEqual(await crypt.completePendingUnlock({ id: 'A' }, { unlockForUser: async () => { used++; } }), null);
    assert.strictEqual(used, 0);
});

test('the pending password expires after 10 minutes', async () => {
    let now = 1000;
    let seen = null;
    const unlock = async (user, password, counter) => { seen = { password, counter }; return { status: 'unlocked' }; };
    crypt.setPendingUnlock(PASSWORD, 'A', 7, { now: () => now });
    now += 10 * 60 * 1000 - 1;
    assert.deepStrictEqual(await crypt.completePendingUnlock({ id: 'A' }, { now: () => now, unlockForUser: unlock }), { status: 'unlocked' });
    assert.deepStrictEqual(seen, { password: PASSWORD, counter: 7 });

    seen = null;
    now = 1000;
    crypt.setPendingUnlock(PASSWORD, 'A', 7, { now: () => now });
    now += 10 * 60 * 1000;
    assert.strictEqual(await crypt.completePendingUnlock({ id: 'A' }, { now: () => now, unlockForUser: unlock }), null);
    assert.strictEqual(seen, null);
});

test('the pending password is cleared on success and on error', async () => {
    let calls = 0;
    crypt.setPendingUnlock(PASSWORD, 'A', 0);
    await crypt.completePendingUnlock({ id: 'A' }, { unlockForUser: async () => { calls++; return { status: 'unlocked' }; } });
    assert.strictEqual(await crypt.completePendingUnlock({ id: 'A' }, { unlockForUser: async () => { calls++; } }), null);

    crypt.setPendingUnlock(PASSWORD, 'A', 0);
    const r = await crypt.completePendingUnlock({ id: 'A' }, { unlockForUser: async () => { calls++; throw new Error('boom'); } });
    assert.strictEqual(r, null);
    assert.strictEqual(await crypt.completePendingUnlock({ id: 'A' }, { unlockForUser: async () => { calls++; } }), null);
    assert.strictEqual(calls, 2);
});
