import test from 'node:test';
import assert from 'node:assert';
import { passwordCheckServerMessage } from './passwordCheckError.js';

const err = (status, error, message) => ({ status, data: { error, message } });

test('429 password_attempts_exceeded returns the server message', () => {
    assert.strictEqual(
        passwordCheckServerMessage(err(429, 'password_attempts_exceeded', 'Too many incorrect passwords.')),
        'Too many incorrect passwords.',
    );
});

test('503 password_check_unavailable returns the server message', () => {
    assert.strictEqual(
        passwordCheckServerMessage(err(503, 'password_check_unavailable', 'Password check is unavailable. Try again shortly.')),
        'Password check is unavailable. Try again shortly.',
    );
});

test('other errors are not recognised', () => {
    assert.strictEqual(passwordCheckServerMessage(err(401, 'invalid_password', 'Password is incorrect')), null);
    assert.strictEqual(passwordCheckServerMessage(err(429, 'rate_limited', 'Slow down')), null);
    assert.strictEqual(passwordCheckServerMessage(err(503, 'password_attempts_exceeded', 'x')), null);
    assert.strictEqual(passwordCheckServerMessage(err(429, 'password_attempts_exceeded', '')), null);
    assert.strictEqual(passwordCheckServerMessage(new Error('boom')), null);
    assert.strictEqual(passwordCheckServerMessage(null), null);
});
