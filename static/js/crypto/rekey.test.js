/**
 * Tests that re-keys and group rotations name the public keys they were wrapped for.
 * Run with: node --test static/js/crypto/rekey.test.js
 */

import { test } from 'node:test';
import assert from 'node:assert';

import { rekeySingle, rotateGroupSecret, recipientPublicKeyMap, KEYS_CHANGED_MESSAGE } from './rekey.js';
import { ApiError } from '../api/client.js';

const stubCrypto = {
    getPrivateKey: async () => ({ private: true }),
    unwrapDEK: async () => ({ dek: true }),
    importPublicKey: async (key) => ({ imported: key }),
    wrapDEK: async () => 'wrapped-for-target',
};

const pending = {
    secretId: 'secret-1',
    targetUserId: 'target-1',
    targetPublicKey: 'target-public-key',
    callerWrappedDEK: 'caller-wrapped',
};

test('a re-key names the public key it was wrapped for', async () => {
    let sent;
    const result = await rekeySingle(pending, {
        ...stubCrypto,
        submitRekeys: async (data) => { sent = data; return { rekeyed: 1 }; },
    });

    assert.strictEqual(result.status, 'rekeyed');
    assert.deepStrictEqual(sent, {
        rekeys: [{
            secret_id: 'secret-1',
            target_user_id: 'target-1',
            wrapped_dek: 'wrapped-for-target',
            target_public_key: 'target-public-key',
        }],
    });
});

test('rekeyed: 0 is reported as changed keys, not success', async () => {
    const result = await rekeySingle(pending, {
        ...stubCrypto,
        submitRekeys: async () => ({ rekeyed: 0 }),
    });

    assert.strictEqual(result.status, 'keys-changed');
    assert.strictEqual(KEYS_CHANGED_MESSAGE, "This member's keys changed. Reload the page and try again.");
});

test('a re-key without a local private key sends nothing', async () => {
    let sent = false;
    const result = await rekeySingle(pending, {
        ...stubCrypto,
        getPrivateKey: async () => null,
        submitRekeys: async () => { sent = true; return { rekeyed: 1 }; },
    });

    assert.strictEqual(result.status, 'no-key');
    assert.strictEqual(sent, false);
});

const rotation = {
    secret_id: 'secret-1',
    encrypted_payload: 'payload',
    encryption_iv: 'iv',
    caller_wrapped_dek: 'caller-wrapped',
    recipients: [
        { user_id: 'user-a', public_key: 'key-a' },
        { user_id: 'user-b', public_key: 'key-b' },
    ],
};

const rotationDeps = {
    getPrivateKey: async () => ({ private: true }),
    decryptSecret: async () => 'plaintext',
    encryptForMembers: async (_plaintext, members) => ({
        ciphertext: 'new-payload',
        iv: 'new-iv',
        wrappedKeys: members.map((m) => ({ user_id: m.user_id, wrapped_dek: `wrapped-${m.user_id}` })),
    }),
};

test('a group rotation maps every recipient to the key it wrapped for', async () => {
    let sent;
    const result = await rotateGroupSecret(rotation, {
        ...rotationDeps,
        submitGroupRotation: async (data) => { sent = data; return { rotated: true }; },
    });

    assert.strictEqual(result.status, 'rotated');
    assert.deepStrictEqual(sent.recipient_public_keys, { 'user-a': 'key-a', 'user-b': 'key-b' });
    assert.deepStrictEqual(sent.wrapped_keys.map((k) => k.user_id), ['user-a', 'user-b']);
});

test('a 409 on group rotation is reported as changed keys', async () => {
    const result = await rotateGroupSecret(rotation, {
        ...rotationDeps,
        submitGroupRotation: async () => {
            throw new ApiError('recipient_keys_changed', 409, { error: 'recipient_keys_changed' });
        },
    });

    assert.strictEqual(result.status, 'keys-changed');
});

test('other group rotation errors are not swallowed', async () => {
    await assert.rejects(
        rotateGroupSecret(rotation, {
            ...rotationDeps,
            submitGroupRotation: async () => { throw new ApiError('boom', 500); },
        }),
        (err) => err.status === 500,
    );
});

test('recipientPublicKeyMap maps user ids to keys', () => {
    assert.deepStrictEqual(recipientPublicKeyMap([{ user_id: 'a', public_key: 'k' }]), { a: 'k' });
    assert.deepStrictEqual(recipientPublicKeyMap(undefined), {});
});
