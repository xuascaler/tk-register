import assert from 'node:assert/strict';
import test from 'node:test';
import { APIError, localizedError } from '../src/api.ts';
import { curlExample } from '../src/docs/data.ts';
import { agySubmissionFields, agySubmissionErrors } from '../src/docs/agy-data.ts';
import { setLanguage, t } from '../src/i18n/index.ts';

test('AGY submission documentation requires an explicit registration date and generates valid dates', () => {
  const date = agySubmissionFields.find(field => field.name === 'register_time');
  assert.ok(date);
  assert.equal(date.required, true);
  assert.match(date.description, /API callers must supply it explicitly/);
  const curl = curlExample('submit-agy-account', 'https://tk.example.test/tk-register/api/v1');
  const body = JSON.parse(curl.split("<<'JSON'\n")[1].split('\nJSON')[0]);
  assert.match(body.register_time, /^\d{4}-\d{2}-\d{2}$/);
  assert.ok(body.register_time <= body.plan_start_time && body.plan_start_time < body.plan_end_time);
  assert.equal('register_time' in body.auth_json, false);
  const invalid = agySubmissionErrors.find(error => error.code === 'INVALID_PARAMETERS')!;
  assert.match(invalid.description, /register_time is required/);
  try {
    setLanguage('zh-CN');
    assert.notEqual(t(date.description), date.description);
    assert.notEqual(t(invalid.description), invalid.description);
  } finally { setLanguage('en-US'); }
});

test('AGY legacy registration-date errors retain actionable bilingual guidance', () => {
  const messages = [
    'This AGY account has no registration date. Provide register_time before saving.',
    'This AGY account has no registration date. Add register_time through Edit account before updating Auth JSON.',
    'An existing registration date cannot be changed.',
    'Use YYYY-MM-DD for the registration date.',
    'Registration date is required for this existing account. Please enter its actual registration date.',
    'Registration date cannot be changed.',
  ];
  try {
    setLanguage('zh-CN');
    for (const message of messages) {
      assert.notEqual(t(message), message);
      assert.notEqual(localizedError(new APIError(message, 400, 'REGISTRATION_DATE_REQUIRED')), message);
    }
    setLanguage('en-US');
    for (const message of messages) assert.equal(t(message), message);
  } finally { setLanguage('en-US'); }
});
