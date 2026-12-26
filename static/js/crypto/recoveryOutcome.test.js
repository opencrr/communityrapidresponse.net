import test from 'node:test';
import assert from 'node:assert';
import {
    describeRecoveryOutcome,
    describeRegenerationOutcome,
    describePendingStatus,
} from './recoveryOutcome.js';

test('restored and stored locally is a success', () => {
    const out = describeRecoveryOutcome({ status: 'restored', localStored: true, partial: false });
    assert.strictEqual(out.tone, 'success');
    assert.match(out.title, /restored to this browser/);
});

test('restored but not stored locally is a warning, not a success', () => {
    const out = describeRecoveryOutcome({ status: 'restored', localStored: false, partial: true });
    assert.strictEqual(out.tone, 'warning');
    assert.match(out.title, /not saved in this browser/);
    assert.match(out.detail, /will not open here/);
});

test('preserved says the local key was kept and the backup rewrapped', () => {
    const out = describeRecoveryOutcome({ status: 'preserved', localStored: true, partial: false });
    assert.strictEqual(out.tone, 'success');
    assert.match(out.detail, /was kept/);
    assert.match(out.detail, /backup is now protected by your current password/);
});

test('regeneration-required needs confirmation and has no outcome message', () => {
    assert.strictEqual(describeRecoveryOutcome({ status: 'regeneration-required' }), null);
});

test('failures say keys are unchanged and the password is unaffected', () => {
    const cases = {
        'No server backup available': /no encryption key backup on the server/,
        'Authentication failed; local keys unchanged': /Sign in again/,
        'Network error; local keys unchanged': /could not be reached/,
        'Failed to update server backup; local keys unchanged': /did not accept your updated key backup/,
        'Recovery failed; local keys unchanged': /did not complete/,
    };
    for (const [message, pattern] of Object.entries(cases)) {
        const out = describeRecoveryOutcome({ status: 'failure', message, localStored: false, partial: false });
        assert.strictEqual(out.tone, 'error', message);
        assert.match(out.detail, pattern, message);
        assert.match(out.detail, /were not changed/, message);
        assert.match(out.detail, /password is unaffected/, message);
        assert.doesNotMatch(out.title, /reset/i, message);
    }
});

test('regeneration success never promises access', () => {
    const out = describeRegenerationOutcome({ status: 'rekey-pending', localStored: true, partial: false });
    assert.strictEqual(out.tone, 'success');
    assert.match(out.detail, /stay unavailable until another eligible member/);
    assert.doesNotMatch(out.detail, /will be restored|guaranteed|immediately/i);
});

test('regeneration stored on server only is a warning with the way forward', () => {
    const out = describeRegenerationOutcome({ status: 'rekey-pending', localStored: false, partial: true });
    assert.strictEqual(out.tone, 'warning');
    assert.match(out.detail, /could not store them/);
    assert.match(out.detail, /select Recover/);
});

test('regeneration failure keeps keys unchanged', () => {
    const out = describeRegenerationOutcome({
        status: 'failure',
        message: 'Failed to rotate keys on server; local keys unchanged',
        localStored: true,
        partial: false,
    });
    assert.strictEqual(out.tone, 'error');
    assert.match(out.detail, /did not accept the new keys/);
    assert.match(out.detail, /were not changed/);
});

test('pending status is hidden when nothing is pending', () => {
    assert.strictEqual(describePendingStatus(0), null);
    assert.strictEqual(describePendingStatus(undefined), null);
});

test('pending status counts links and does not promise access', () => {
    assert.match(describePendingStatus(1), /^1 encrypted link shared with you is not usable yet/);
    const many = describePendingStatus(3);
    assert.match(many, /^3 encrypted links shared with you are not usable yet/);
    assert.match(many, /stays unavailable while no eligible member is active/);
});

test('a password-check refusal shows the server message without the retry text', () => {
    const serverMessage = 'Too many incorrect passwords. Wait 15 minutes and try again.';
    const result = { status: 'failure', message: 'Password check refused; local keys unchanged', serverMessage };
    for (const out of [describeRecoveryOutcome(result), describeRegenerationOutcome(result)]) {
        assert.strictEqual(out.tone, 'error');
        assert.match(out.detail, /Too many incorrect passwords/);
        assert.match(out.detail, /were not changed/);
        assert.doesNotMatch(out.detail, /You can try again\./);
        assert.doesNotMatch(out.detail, /did not complete/);
    }
});
