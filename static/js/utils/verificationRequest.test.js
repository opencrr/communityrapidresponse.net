import { test } from 'node:test';
import assert from 'node:assert/strict';
import { buildVerificationRequest } from './verificationRequest.js';

test('buildVerificationRequest trims whitespace from all fields', () => {
    const result = buildVerificationRequest({
        street_address: '  123 Main St  ',
        unit: '  Apt 4B  ',
        city: '  Springfield  ',
        state: 'IL',
        zip_code: '  62701  ',
    });

    assert.equal(result.address.line1, '123 Main St');
    assert.equal(result.address.line2, 'Apt 4B');
    assert.equal(result.address.city, 'Springfield');
    assert.equal(result.address.state, 'IL');
    assert.equal(result.address.postal_code, '62701');
});

test('buildVerificationRequest omits line2 when unit is empty', () => {
    const result = buildVerificationRequest({
        street_address: '123 Main St',
        unit: '',
        city: 'Springfield',
        state: 'IL',
        zip_code: '62701',
    });

    assert.equal(result.address.line1, '123 Main St');
    assert.equal(result.address.line2, undefined);
    assert.equal(result.address.city, 'Springfield');
    assert.equal(result.address.state, 'IL');
    assert.equal(result.address.postal_code, '62701');
});

test('buildVerificationRequest omits line2 when unit is only whitespace', () => {
    const result = buildVerificationRequest({
        street_address: '123 Main St',
        unit: '   ',
        city: 'Springfield',
        state: 'IL',
        zip_code: '62701',
    });

    assert.equal(result.address.line2, undefined);
});

test('buildVerificationRequest never includes region_id', () => {
    const result = buildVerificationRequest({
        street_address: '123 Main St',
        unit: 'Apt 4B',
        city: 'Springfield',
        state: 'IL',
        zip_code: '62701',
        region_id: 'some-region-id',
    });

    assert.equal(result.region_id, undefined);
    assert.equal(Object.keys(result).length, 1);
    assert.equal(Object.keys(result)[0], 'address');
});

test('buildVerificationRequest handles missing fields gracefully', () => {
    const result = buildVerificationRequest({
        street_address: '123 Main St',
        city: 'Springfield',
        state: 'IL',
        zip_code: '62701',
    });

    assert.equal(result.address.line1, '123 Main St');
    assert.equal(result.address.line2, undefined);
    assert.equal(result.address.city, 'Springfield');
    assert.equal(result.address.state, 'IL');
    assert.equal(result.address.postal_code, '62701');
});
