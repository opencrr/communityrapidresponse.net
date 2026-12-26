/**
 * probeBackup, the key lock, and the profile "Encryption keys" section.
 */

import test from 'node:test';
import assert from 'node:assert';
import { installFakeIndexedDB } from './fakeIndexedDB.js';

const fake = installFakeIndexedDB();
globalThis.document = { cookie: '' };

const km = await import('./keyManager.js');
const crypt = await import('./index.js');
const { ApiError } = await import('../api/client.js');
const section = await import('../pages/encryptionKeysSection.js');
const { MESSAGES } = section;

const PASSWORD = 'correct horse battery';
const OTHER = 'a forgotten old password';

const apiError = (status, error) => new ApiError(error || `status ${status}`, status, error ? { error } : null);
const tick = () => new Promise((resolve) => setImmediate(resolve));

function fakeLocks() {
    let tail = Promise.resolve();
    return {
        request(name, options, callback) {
            assert.strictEqual(name, 'crr-crypto-key');
            assert.strictEqual(options.mode, 'exclusive');
            const run = tail.then(() => callback());
            tail = run.catch(() => {});
            return run;
        },
    };
}

test.beforeEach(() => {
    fake.reset();
    km.setKeyLockManager(fakeLocks());
});

test.after(() => km.setKeyLockManager(undefined));

async function newAccountKey(password = PASSWORD) {
    const keypair = await km.generateBackupableKeypair();
    const backup = await km.backupPrivateKey(keypair.privateKey, password);
    return {
        keypair,
        server: {
            public_key: await km.exportPublicKey(keypair.publicKey),
            wrapped_private_key: backup.wrappedKey,
            key_salt: backup.salt,
            key_iv: backup.iv,
        },
    };
}

async function storeFor(userId, keypair) {
    return km.storeInIndexedDB(keypair, userId, await km.getKeyCounter());
}

async function storeUnbound(keypair) {
    await storeFor('x', keypair);
    delete fake.data.get('user-keypair').userId;
}

/** Fake server. state.backup is the stored backup; every call is recorded. */
function fakeServer(state) {
    const calls = { getKeys: 0, rotate: 0, update: 0, headers: [], rotated: [] };
    return {
        calls,
        getKeys: async (headers) => {
            calls.getKeys++;
            calls.headers.push(headers);
            if (state.getKeysError) throw state.getKeysError;
            if (!state.backup) throw apiError(404);
            return state.backup;
        },
        rotateKeys: async (body, headers) => {
            calls.rotate++;
            calls.rotated.push({ body, headers });
            if (state.rotateHook) await state.rotateHook(body);
            if (state.rotateError) throw state.rotateError;
            if (state.commitThenFail) {
                state.backup = backupFromBody(body);
                throw apiError(0);
            }
            state.backup = backupFromBody(body);
        },
        updateKeys: async () => {
            calls.update++;
        },
    };
}

const backupFromBody = (body) => ({
    public_key: body.public_key,
    wrapped_private_key: body.wrapped_private_key,
    key_salt: body.key_salt,
    key_iv: body.key_iv,
});

function makeSection(server, extra = {}) {
    return section.createEncryptionKeysSection({
        getUserId: () => 'A',
        probeBackup: (password, userId) => crypt.probeBackup(password, userId, { getKeys: server.getKeys }),
        regenerateEncryptionKeysAfterReset: (password, options) =>
            crypt.regenerateEncryptionKeysAfterReset(password, { ...options, rotateKeys: server.rotateKeys }),
        ...extra,
    });
}

async function toBackupLocked(s) {
    await s.init();
    await s.submitUnlock(PASSWORD);
    assert.strictEqual(s.state.showCreate, true);
}

// --- rendering ---

test('the section renders only when hasLocalKey is false', async () => {
    const server = fakeServer({});
    let s = makeSection(server, { hasLocalKey: async () => true });
    assert.strictEqual(await s.init(), false);
    assert.strictEqual(s.state.visible, false);
    s = makeSection(server, { hasLocalKey: async () => false });
    assert.strictEqual(await s.init(), true);
    assert.strictEqual(s.state.visible, true);
    assert.strictEqual(section.INTRO_TEXT.startsWith('This device has no encryption key for your account'), true);
});

// --- probeBackup ---

test('a backup that opens is restored without calling rotate', async () => {
    const { keypair, server: backup } = await newAccountKey();
    const server = fakeServer({ backup });
    const s = makeSection(server);
    await s.init();
    await s.submitUnlock(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);
    assert.strictEqual(server.calls.update, 0);
    assert.strictEqual(s.state.visible, false);
    assert.strictEqual(s.state.message, MESSAGES.ready);
    assert.strictEqual(server.calls.headers[0]['X-Expected-User-ID'], 'A');
    const stored = await km.loadFromIndexedDB('A');
    assert.ok(stored);
    assert.strictEqual(await km.exportPublicKey(stored.publicKey), await km.exportPublicKey(keypair.publicKey));
});

test('a mistyped password with no server backup sends no POST or PUT', async () => {
    const server = fakeServer({});
    const s = makeSection(server);
    await s.init();
    await s.submitUnlock(OTHER);
    assert.strictEqual(s.state.message, MESSAGES.noBackup);
    assert.strictEqual(s.state.visible, true);
    assert.strictEqual(s.state.showCreate, false);
    assert.deepStrictEqual([server.calls.rotate, server.calls.update], [0, 0]);
});

test('a mistyped password with an existing backup sends no PUT; a refused rotate changes nothing', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const state = { backup, rotateError: apiError(403, 'invalid_password') };
    const server = fakeServer(state);
    const s = makeSection(server);
    await toBackupLocked(s);
    assert.strictEqual(s.state.message, MESSAGES.locked);
    assert.strictEqual(server.calls.update, 0);
    assert.strictEqual(server.calls.rotate, 0);

    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 1);
    assert.strictEqual(s.state.message, MESSAGES.invalidPassword);
    assert.strictEqual(s.state.visible, true);
    assert.strictEqual(s.state.showCreate, false);
    assert.strictEqual(state.backup, backup);
    assert.strictEqual(await km.hasLocalKey('A'), false);
    assert.strictEqual(server.calls.update, 0);
});

test('a network error during the probe never leads to a rotate', async () => {
    const server = fakeServer({ getKeysError: apiError(0) });
    const s = makeSection(server);
    await s.init();
    await s.submitUnlock(PASSWORD);
    assert.strictEqual(s.state.message, MESSAGES.checkFailed);
    assert.strictEqual(s.state.showCreate, false);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);
});

test('rotate is called only after backup-locked and the second button, with the probed values', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    const s = makeSection(server);
    await s.init();
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0, 'no probe yet');
    await toBackupLocked(s);
    assert.strictEqual(server.calls.rotate, 0, 'the probe alone never rotates');

    const counterBefore = await km.getKeyCounter();
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 1);
    const { body, headers } = server.calls.rotated[0];
    assert.strictEqual(body.previous_public_key, backup.public_key);
    assert.strictEqual(body.previous_wrapped_private_key, backup.wrapped_private_key);
    assert.strictEqual(body.current_password, PASSWORD);
    assert.strictEqual(headers['X-Expected-User-ID'], 'A');
    assert.strictEqual(s.state.message, MESSAGES.created);
    assert.strictEqual(s.state.visible, false);
    assert.strictEqual(await km.hasLocalKey('A'), true);
    assert.strictEqual(await km.getKeyCounter(), counterBefore + 1);
});

test('a backup repaired between the probe and the confirmation gives backup-changed, and the next probe restores it', async () => {
    const { server: locked } = await newAccountKey(OTHER);
    const { server: repaired } = await newAccountKey(PASSWORD);
    const state = { backup: locked };
    const server = fakeServer(state);
    state.rotateHook = async () => {
        state.rotateError = apiError(409, 'key_backup_changed');
        state.backup = repaired;
    };
    const s = makeSection(server);
    await toBackupLocked(s);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(s.state.message, MESSAGES.backupChanged);
    assert.strictEqual(s.state.visible, true);
    assert.strictEqual(s.state.showCreate, false);
    assert.strictEqual(await km.hasLocalKey('A'), false);

    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 1, 'creating again needs a new probe');
    await s.submitUnlock(PASSWORD);
    assert.strictEqual(s.state.message, MESSAGES.ready);
    assert.strictEqual(server.calls.rotate, 1);
});

test('a rotate that commits but whose response is lost requires a new probe, which restores without a second rotate', async () => {
    const { server: locked } = await newAccountKey(OTHER);
    const state = { backup: locked, commitThenFail: true };
    const server = fakeServer(state);
    const s = makeSection(server);
    await toBackupLocked(s);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(s.state.message, MESSAGES.unconfirmed);
    assert.strictEqual(s.state.showCreate, false);
    assert.strictEqual(s.state.visible, true);
    assert.strictEqual(await km.hasLocalKey('A'), false);

    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 1);

    await s.submitUnlock(PASSWORD);
    assert.strictEqual(s.state.message, MESSAGES.ready);
    assert.strictEqual(s.state.visible, false);
    assert.strictEqual(server.calls.rotate, 1);
    assert.strictEqual(await km.hasLocalKey('A'), true);
});

test('results hide or keep the section with the right message', async () => {
    const run = async (probeResult) => {
        const s = makeSection(fakeServer({}), { probeBackup: async () => probeResult });
        await s.init();
        await s.submitUnlock(PASSWORD);
        return s.state;
    };
    let st = await run({ status: 'restored', localStored: true });
    assert.deepStrictEqual([st.visible, st.message], [false, MESSAGES.ready]);
    st = await run({ status: 'restored', localStored: false });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.notSaved]);
    st = await run({ status: 'local-key-kept' });
    assert.deepStrictEqual([st.visible, st.message], [false, MESSAGES.keptLocal]);
    st = await run({ status: 'no-backup' });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.noBackup]);
    st = await run({ status: 'failure' });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.checkFailed]);

    const rotate = async (regenerated) => {
        const s = makeSection(fakeServer({}), {
            probeBackup: async () => ({ status: 'backup-locked', public_key: 'p', wrapped_private_key: 'w' }),
            keepMatchingLocalKey: async (u, p, counter) => ({ status: 'none', counter }),
            regenerateEncryptionKeysAfterReset: async () => regenerated,
        });
        await s.init();
        await s.submitUnlock(PASSWORD);
        await s.confirmCreate(PASSWORD);
        assert.strictEqual(s.state.showCreate, false);
        return s.state;
    };
    st = await rotate({ status: 'rekey-pending', localStored: true });
    assert.deepStrictEqual([st.visible, st.message], [false, MESSAGES.created]);
    st = await rotate({ status: 'rekey-pending', localStored: false });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.createdNotSaved]);
    st = await rotate({ status: 'invalid-password' });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.invalidPassword]);
    st = await rotate({ status: 'backup-changed' });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.backupChanged]);
    st = await rotate({ status: 'failure' });
    assert.deepStrictEqual([st.visible, st.message], [true, MESSAGES.unconfirmed]);
});

test('editing the password discards the probe result and hides the create button', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    const s = makeSection(server);
    await toBackupLocked(s);
    s.passwordEdited();
    assert.strictEqual(s.state.showCreate, false);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);
});

test('editing the password while the probe runs discards its result', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    let release;
    const paused = new Promise((resolve) => { release = resolve; });
    const s = makeSection(server, {
        probeBackup: async (password, userId) => {
            await paused;
            return crypt.probeBackup(password, userId, { getKeys: server.getKeys });
        },
    });
    await s.init();
    const pending = s.submitUnlock('a mistyped password');
    await tick();
    s.passwordEdited();
    release();
    await pending;
    assert.strictEqual(s.state.showCreate, false);
    assert.strictEqual(s.state.message, null);
    assert.strictEqual(s.state.visible, true);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);

    await s.submitUnlock(PASSWORD);
    assert.strictEqual(s.state.showCreate, true, 'a new probe can still offer new keys');
});

// --- a matching local record ---

for (const bound of [false, true]) {
    test(`a matching local record ${bound ? 'with this user id' : 'with no user id'} is kept when the backup does not open`, async () => {
        const { keypair, server: backup } = await newAccountKey(OTHER);
        if (bound) await storeFor('A', keypair); else await storeUnbound(keypair);
        const server = fakeServer({ backup });
        const s = makeSection(server);
        await s.init();
        await s.submitUnlock(PASSWORD);
        assert.strictEqual(s.state.message, MESSAGES.keptLocal);
        assert.strictEqual(s.state.visible, false);
        assert.deepStrictEqual([server.calls.rotate, server.calls.update], [0, 0]);
        const kept = await km.loadFromIndexedDB('A');
        assert.strictEqual(kept.privateKey, keypair.privateKey);
        assert.strictEqual(fake.data.get('user-keypair').userId, 'A');
        await crypto.subtle.exportKey('jwk', kept.privateKey);
    });

    test(`a matching local record ${bound ? 'with this user id' : 'with no user id'} is kept, not replaced, when the backup opens`, async () => {
        const { keypair, server: backup } = await newAccountKey();
        if (bound) await storeFor('A', keypair); else await storeUnbound(keypair);
        const server = fakeServer({ backup });
        const result = await crypt.probeBackup(PASSWORD, 'A', { getKeys: server.getKeys });
        assert.deepStrictEqual(result, { status: 'restored', localStored: true });
        const kept = await km.loadFromIndexedDB('A');
        assert.strictEqual(kept.privateKey, keypair.privateKey, 'the local pair stays extractable');
        await crypto.subtle.exportKey('jwk', kept.privateKey);
        assert.deepStrictEqual([server.calls.rotate, server.calls.update], [0, 0]);
    });
}

test('a refused user-id write after a matching local record is a failure', async () => {
    const { keypair, server: backup } = await newAccountKey(OTHER);
    await storeUnbound(keypair);
    const server = fakeServer({ backup });
    const result = await crypt.probeBackup(PASSWORD, 'A', {
        getKeys: server.getKeys,
        addUserIdToStoredKey: async () => null,
    });
    assert.strictEqual(result.status, 'failure');
});

test('a matching record that appears between the probe and the second button prevents the rotate', async () => {
    const { keypair, server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    const s = makeSection(server);
    await toBackupLocked(s);
    await storeFor('A', keypair);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);
    assert.strictEqual(s.state.message, MESSAGES.keptLocal);
    assert.strictEqual(s.state.visible, false);
});

test('a local check that fails sends no rotate', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    const failing = makeSection(server, {
        probeBackup: async () => ({ status: 'backup-locked', public_key: backup.public_key, wrapped_private_key: backup.wrapped_private_key }),
        keepMatchingLocalKey: async (u, p, counter) => ({ status: 'read-failed', counter }),
    });
    await failing.init();
    await failing.submitUnlock(PASSWORD);
    await failing.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);
    assert.strictEqual(failing.state.message, MESSAGES.checkFailed);
    assert.strictEqual(failing.state.visible, true);
    assert.strictEqual(failing.state.showCreate, false);
});

// --- the key lock ---

test('with the rotate paused, another tab storing the old key waits and is then refused', async () => {
    const { keypair: oldPair, server: backup } = await newAccountKey(OTHER);
    let release;
    const gate = new Promise((resolve) => { release = resolve; });
    const state = { backup, rotateHook: () => gate };
    const server = fakeServer(state);
    const s = makeSection(server);
    await toBackupLocked(s);

    const otherTabCounter = await km.getKeyCounter();
    const creating = s.confirmCreate(PASSWORD);
    while (server.calls.rotate === 0) await tick();

    let settled = false;
    const otherTab = km.storeInIndexedDB(oldPair, 'A', otherTabCounter).then((r) => { settled = true; return r; });
    for (let i = 0; i < 20; i++) await tick();
    assert.strictEqual(settled, false, 'the store waits for the lock');

    release();
    await creating;
    assert.strictEqual(await otherTab, null, 'refused once the new key is stored');
    assert.strictEqual(s.state.message, MESSAGES.created);
    const stored = await km.loadFromIndexedDB('A');
    assert.strictEqual(await km.exportPublicKey(stored.publicKey), state.backup.public_key);
});

test('a logout during the paused rotate completes without waiting, and the new key is then not stored', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    let release;
    const gate = new Promise((resolve) => { release = resolve; });
    const server = fakeServer({ backup, rotateHook: () => gate });
    const s = makeSection(server);
    await toBackupLocked(s);

    const creating = s.confirmCreate(PASSWORD);
    while (server.calls.rotate === 0) await tick();
    await km.clearLocalKeys();

    release();
    await creating;
    assert.strictEqual(s.state.message, MESSAGES.createdNotSaved);
    assert.strictEqual(await km.hasLocalKey('A'), false);
});

test('without navigator.locks no rotate is sent', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    const s = makeSection(server);
    await toBackupLocked(s);
    km.setKeyLockManager(null);
    assert.strictEqual(km.keyLocksAvailable(), false);
    await s.confirmCreate(PASSWORD);
    assert.strictEqual(server.calls.rotate, 0);
    assert.strictEqual(s.state.message, MESSAGES.checkFailed);
    // Stores still work without the lock.
    const { keypair } = await newAccountKey();
    assert.notStrictEqual(await storeFor('A', keypair), null);
});

// --- the shared locked rotate (used by the profile section and the Recover Encrypted Links flow) ---

function lockedRotate(server, previousBackup, userId = 'A') {
    return crypt.regenerateKeysUnderLock(PASSWORD, { userId, previousBackup }, {
        regenerateEncryptionKeysAfterReset: (password, options) =>
            crypt.regenerateEncryptionKeysAfterReset(password, { ...options, rotateKeys: server.rotateKeys }),
    });
}

test('shared locked rotate: without navigator.locks nothing is sent', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    km.setKeyLockManager(null);
    const outcome = await lockedRotate(server, backup);
    assert.deepStrictEqual(outcome, { unavailable: true });
    assert.strictEqual(server.calls.rotate, 0);
});

test('shared locked rotate: a matching local record, with or without a user id, is kept and nothing is sent', async () => {
    for (const bound of [false, true]) {
        fake.reset();
        const { keypair, server: backup } = await newAccountKey(OTHER);
        const server = fakeServer({ backup });
        if (bound) await storeFor('A', keypair); else await storeUnbound(keypair);
        const outcome = await lockedRotate(server, backup);
        assert.deepStrictEqual(outcome, { kept: true });
        assert.strictEqual(server.calls.rotate, 0);
        assert.strictEqual(server.calls.update, 0);
        assert.strictEqual(await km.hasLocalKey('A'), true, 'ends with this user\'s id');
    }
});

test('shared locked rotate: a failed local check sends nothing', async () => {
    const { server: backup } = await newAccountKey(OTHER);
    const server = fakeServer({ backup });
    const outcome = await crypt.regenerateKeysUnderLock(PASSWORD, { userId: 'A', previousBackup: backup }, {
        keepMatchingLocalKey: async (u, p, counter) => ({ status: 'read-failed', counter }),
        regenerateEncryptionKeysAfterReset: (password, options) =>
            crypt.regenerateEncryptionKeysAfterReset(password, { ...options, rotateKeys: server.rotateKeys }),
    });
    assert.deepStrictEqual(outcome, { failed: true });
    assert.strictEqual(server.calls.rotate, 0);
});

test('shared locked rotate: another tab storing the old key waits during a paused rotate, then is refused', async () => {
    const { keypair: oldPair, server: backup } = await newAccountKey(OTHER);
    let release;
    const gate = new Promise((resolve) => { release = resolve; });
    const state = { backup, rotateHook: () => gate };
    const server = fakeServer(state);
    const otherTabCounter = await km.getKeyCounter();
    const rotating = lockedRotate(server, backup);
    while (server.calls.rotate === 0) await tick();

    let settled = false;
    const otherTab = km.storeInIndexedDB(oldPair, 'A', otherTabCounter).then((r) => { settled = true; return r; });
    for (let i = 0; i < 20; i++) await tick();
    assert.strictEqual(settled, false);

    release();
    const outcome = await rotating;
    assert.strictEqual(outcome.status, 'rekey-pending');
    assert.strictEqual(await otherTab, null);
});

test('Recover flow: the backup seen by the failed unlock is what the rotate is prepared from', async () => {
    const { server: locked } = await newAccountKey(OTHER);
    const { server: repaired } = await newAccountKey(PASSWORD);
    const state = { backup: locked };
    const server = fakeServer(state);

    const result = await crypt.recoverEncryptionAfterPasswordReset(PASSWORD, {
        getKeys: server.getKeys,
        userId: 'A',
        counter: await km.getKeyCounter(),
    });
    assert.strictEqual(result.status, 'regeneration-required');
    assert.strictEqual(result.serverPublicKey, locked.public_key);
    assert.strictEqual(result.serverWrappedKey, locked.wrapped_private_key);

    // Another device repairs the backup before the user confirms; the server refuses a stale rotate.
    state.backup = repaired;
    state.rotateError = apiError(409, 'key_backup_changed');
    const outcome = await lockedRotate(server, {
        public_key: result.serverPublicKey,
        wrapped_private_key: result.serverWrappedKey,
    });
    assert.strictEqual(outcome.status, 'backup-changed');
    assert.strictEqual(server.calls.rotated[0].body.previous_wrapped_private_key, locked.wrapped_private_key);
    assert.strictEqual(await km.hasLocalKey('A'), false);
});

test('a password-check refusal on rotate shows the server message and changes nothing', async () => {
    for (const [status, code, message] of [
        [429, 'password_attempts_exceeded', 'Too many incorrect passwords. Wait 15 minutes and try again.'],
        [503, 'password_check_unavailable', 'Password check is unavailable. Try again shortly.'],
    ]) {
        fake.reset();
        const { server: backup } = await newAccountKey(OTHER);
        const rotateError = new ApiError(code, status, { error: code, message });
        const state = { backup, rotateError };
        const server = fakeServer(state);
        const s = makeSection(server);
        await toBackupLocked(s);
        await s.confirmCreate(PASSWORD);
        assert.strictEqual(server.calls.rotate, 1);
        assert.strictEqual(s.state.message, `${message} Your encryption keys were not changed.`);
        assert.ok(!s.state.message.includes('You can try again.'));
        assert.strictEqual(s.state.visible, true);
        assert.strictEqual(await km.hasLocalKey('A'), false);
    }
});

test('regeneration keeps status failure and adds serverMessage for a password-check refusal', async () => {
    const message = 'Too many incorrect passwords. Wait 15 minutes and try again.';
    const { server: backup } = await newAccountKey(OTHER);
    const result = await crypt.regenerateEncryptionKeysAfterReset(PASSWORD, {
        userId: 'A',
        previousBackup: { public_key: backup.public_key, wrapped_private_key: backup.wrapped_private_key },
        rotateKeys: async () => { throw new ApiError('password_attempts_exceeded', 429, { error: 'password_attempts_exceeded', message }); },
    });
    assert.strictEqual(result.status, 'failure');
    assert.strictEqual(result.serverMessage, message);
});
