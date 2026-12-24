import test from 'node:test';
import assert from 'node:assert';
import {
    describeRecoveryOutcome,
    describeRegenerationOutcome,
    markRekeyPending,
    isRekeyPending,
    clearRekeyPending,
} from './recoveryOutcome.js';

const memStorage = () => {
    const m = new Map();
    return { getItem: (k) => (m.has(k) ? m.get(k) : null), setItem: (k, v) => m.set(k, v), removeItem: (k) => m.delete(k) };
};

test('restored with local storage is a plain success', () => {
    const o = describeRecoveryOutcome({ status: 'restored', localStored: true, partial: false });
    assert.strictEqual(o.kind, 'success');
    assert.match(o.message, /restored to this browser/);
});

test('restored but not stored locally is a warning, not success', () => {
    const o = describeRecoveryOutcome({ status: 'restored', localStored: false, partial: true });
    assert.strictEqual(o.kind, 'warning');
    assert.match(o.message, /could not be saved/);
});

test('preserved says the local key was kept and the backup re-protected', () => {
    const o = describeRecoveryOutcome({ status: 'preserved', localStored: true, partial: false });
    assert.strictEqual(o.kind, 'success');
    assert.match(o.message, /local key was kept/);
});

test('regeneration-required asks for confirmation', () => {
    assert.strictEqual(describeRecoveryOutcome({ status: 'regeneration-required' }).kind, 'confirm-regeneration');
});

test('failure preserves keys and is retryable', () => {
    const o = describeRecoveryOutcome({ status: 'failure', localStored: true });
    assert.strictEqual(o.kind, 'error');
    assert.match(o.message, /not changed/);
    assert.match(o.message, /try again/);
});

test('regeneration complete is pending, never claims access', () => {
    const o = describeRegenerationOutcome({ status: 'rekey-pending', localStored: true, partial: false });
    assert.strictEqual(o.kind, 'pending');
    assert.match(o.message, /unavailable until another eligible member/);
});

test('regeneration with failed local save is a warning', () => {
    const o = describeRegenerationOutcome({ status: 'rekey-pending', localStored: false, partial: true });
    assert.strictEqual(o.kind, 'warning');
    assert.match(o.message, /could not be saved in this browser/);
});

test('regeneration failure is an error', () => {
    assert.strictEqual(describeRegenerationOutcome({ status: 'failure' }).kind, 'error');
});

test('pending marker is per-user and clearable', () => {
    const s = memStorage();
    assert.strictEqual(isRekeyPending('u1', s), false);
    markRekeyPending('u1', s);
    assert.strictEqual(isRekeyPending('u1', s), true);
    assert.strictEqual(isRekeyPending('u2', s), false);
    clearRekeyPending('u1', s);
    assert.strictEqual(isRekeyPending('u1', s), false);
});
