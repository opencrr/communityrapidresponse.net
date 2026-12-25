/**
 * Tests for the atomic password change + backup re-wrap sequence.
 * Run with: node --test static/js/crypto/passwordChange.test.js
 */

import { test } from 'node:test';
import assert from 'node:assert';

import {
    changePasswordWithBackup,
    UNWRAP_FAILED_MESSAGE,
    UNCONFIRMED_MESSAGE,
} from './passwordChange.js';
import {
    generateBackupableKeypair,
    exportPublicKey,
    backupPrivateKey,
    restorePrivateKey,
} from './keyManager.js';
import { ApiError } from '../api/client.js';

const CURRENT = 'current-password-123';
const NEXT = 'brand-new-password-456';

/** Build a stored server backup wrapped with CURRENT, as GET /encryption/keys returns it. */
async function storedBackup() {
    const keypair = await generateBackupableKeypair();
    const backup = await backupPrivateKey(keypair.privateKey, CURRENT);
    return {
        public_key: await exportPublicKey(keypair.publicKey),
        wrapped_private_key: backup.wrappedKey,
        key_salt: backup.salt,
        key_iv: backup.iv,
    };
}

function recorder({ stored, getKeysError, sendError } = {}) {
    const calls = { getKeys: [], send: [] };
    return {
        calls,
        deps: {
            getKeys: async (headers) => {
                calls.getKeys.push(headers);
                if (getKeysError) throw getKeysError;
                return stored;
            },
            changePassword: async (body, headers) => {
                calls.send.push({ body, headers });
                if (sendError) throw sendError;
                return { success: true };
            },
        },
    };
}

test('sends the password and the re-wrapped backup in one request', async () => {
    const stored = await storedBackup();
    const { calls, deps } = recorder({ stored });

    const result = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'user-1' }, deps);

    assert.strictEqual(result.status, 'changed');
    assert.strictEqual(calls.send.length, 1, 'exactly one change request');
    const { body, headers } = calls.send[0];
    assert.strictEqual(body.current_password, CURRENT);
    assert.strictEqual(body.new_password, NEXT);
    assert.strictEqual(body.key_backup.previous_wrapped_private_key, stored.wrapped_private_key);
    assert.strictEqual(body.public_key, undefined, 'the public key is never sent');
    assert.strictEqual(body.key_backup.public_key, undefined, 'the public key is never sent');
    assert.deepStrictEqual(headers, { 'X-Expected-User-ID': 'user-1' });
    assert.deepStrictEqual(calls.getKeys[0], { 'X-Expected-User-ID': 'user-1' }, 'the backup fetch is bound to the account');

    // The new backup opens with the new password and not with the old one.
    const key = await restorePrivateKey(body.key_backup.wrapped_private_key, body.key_backup.key_salt, body.key_backup.key_iv, NEXT);
    assert(key, 'new password opens the new backup');
    await assert.rejects(
        restorePrivateKey(body.key_backup.wrapped_private_key, body.key_backup.key_salt, body.key_backup.key_iv, CURRENT),
        'old password must not open the new backup',
    );
});

test('the unwrapped key is extractable only in memory: restored keys are not stored by this module', async () => {
    const stored = await storedBackup();
    const seen = [];
    const { deps } = recorder({ stored });
    deps.restorePrivateKey = async (...args) => {
        seen.push(args[4]);
        return restorePrivateKey(...args);
    };

    await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'u' }, deps);

    assert.deepStrictEqual(seen, [{ extractable: true }]);
});

test('no backup on the server (404): the change is sent without key_backup', async () => {
    const { calls, deps } = recorder({ getKeysError: new ApiError('not_found', 404, { error: 'not_found' }) });

    const result = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'user-1' }, deps);

    assert.strictEqual(result.status, 'changed');
    assert.strictEqual(calls.send.length, 1);
    assert.strictEqual('key_backup' in calls.send[0].body, false);
});

test('an unwrap failure sends no change request', async () => {
    const stored = await storedBackup();
    const { calls, deps } = recorder({ stored });

    const result = await changePasswordWithBackup({ currentPassword: 'not-the-password', newPassword: NEXT, userId: 'user-1' }, deps);

    assert.strictEqual(result.status, 'not-changed');
    assert.strictEqual(result.message, UNWRAP_FAILED_MESSAGE);
    assert.strictEqual(calls.send.length, 0, 'the password must not be changed');
});

test('a failed backup fetch sends no change request', async () => {
    const { calls, deps } = recorder({ getKeysError: new ApiError('boom', 500, { error: 'internal_error' }) });

    const result = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'user-1' }, deps);

    assert.strictEqual(result.status, 'not-changed');
    assert.strictEqual(calls.send.length, 0);
});

test('a mismatched account on the backup fetch sends no change request', async () => {
    const { calls, deps } = recorder({ getKeysError: new ApiError('account_changed', 409, { error: 'account_changed' }) });

    const result = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'user-1' }, deps);

    assert.strictEqual(result.status, 'not-changed');
    assert.match(result.message, /different account/);
    assert.strictEqual(calls.send.length, 0);
});

test('a network error on the change request is reported as unconfirmed, with no rollback request', async () => {
    const stored = await storedBackup();
    const { calls, deps } = recorder({ stored, sendError: new ApiError('Network error. Please check your connection.', 0) });

    const result = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'user-1' }, deps);

    assert.strictEqual(result.status, 'unconfirmed');
    assert.strictEqual(result.message, UNCONFIRMED_MESSAGE);
    assert.strictEqual(UNCONFIRMED_MESSAGE, 'We could not confirm the change. Try logging in with your new password, then your old one.');
    assert.strictEqual(calls.send.length, 1, 'no second request of any kind');
});

test('server refusals leave the password unchanged and explain why', async () => {
    const stored = await storedBackup();

    const stale = recorder({ stored, sendError: new ApiError('key_backup_changed', 409, { error: 'key_backup_changed' }) });
    const staleResult = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'u' }, stale.deps);
    assert.strictEqual(staleResult.status, 'not-changed');
    assert.match(staleResult.message, /backup changed/);

    const wrong = recorder({ stored, sendError: new ApiError('invalid_password', 401, { error: 'invalid_password' }) });
    const wrongResult = await changePasswordWithBackup({ currentPassword: CURRENT, newPassword: NEXT, userId: 'u' }, wrong.deps);
    assert.strictEqual(wrongResult.status, 'not-changed');
    assert.strictEqual(wrongResult.message, 'Current password is incorrect.');
});
