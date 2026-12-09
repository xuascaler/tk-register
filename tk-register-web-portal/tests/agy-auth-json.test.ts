import assert from 'node:assert/strict';
import test from 'node:test';
import { agyAuthDocument, agyAuthFlowStorageKey, confirmedAgyAuthResult, readAgyAuthFlow, readAgyAuthReference } from '../src/agy/auth-json.ts';
import { agyAuthJSONMessages } from '../src/i18n/agy-auth-json.ts';
import { setLanguage, t } from '../src/i18n/index.ts';

const email = 'agy@example.com';
const raw = '{"auth_method":"consumer","id_token_email":"agy@example.com","token":{"access_token":"SYNTHETIC_ONLY","refresh_token":"SYNTHETIC_ONLY","expiry":"2027-01-01T10:00:00Z"},"extension":9007199254740993}';
const expires = new Date(Date.now() + 300_000).toISOString();
const flow = { flow_id: 'abcdefghijklmnop1234', status: 'ready', expires_at: expires, account_email: email };
const result = { updated: true, audit_id: '8', refresh_status: 'not_requested', refresh_message: 'Updated', updated_at: '2026-12-10T01:00:00Z', account: null };

test('AGY saved authorization references are isolated by actor and account scope', () => {
  const path = '/admin/agy/accounts/1/auth-json';
  assert.notEqual(agyAuthFlowStorageKey(1, path), agyAuthFlowStorageKey(2, path));
  assert.notEqual(agyAuthFlowStorageKey(1, path), agyAuthFlowStorageKey(1, '/agy/accounts/1/auth-json'));
});

test('AGY web auth update preserves full JSON text including large extension integers', () => {
  assert.equal(agyAuthDocument(raw, email.toUpperCase()), raw);
  assert.equal(agyAuthDocument(JSON.stringify(raw), email), raw);
  assert.throws(() => agyAuthDocument(raw, 'different@example.com'), /email must match/);
  assert.throws(() => agyAuthDocument(raw.replace('refresh_token', 'missing_refresh_token'), email), /refresh_token/);
  assert.throws(() => agyAuthDocument(raw + ' '.repeat(1024 * 1024), email), /1 MiB/);
});

test('AGY authorization views require matching identity and trusted Google links', () => {
  assert.equal(readAgyAuthFlow(flow, '1', email).status, 'ready');
  assert.throws(() => readAgyAuthFlow({ ...flow, account_email: 'another@example.com' }, '1', email), /email must match/);
  assert.equal(readAgyAuthFlow({ ...flow, status: 'awaiting_code', auth_url: 'https://accounts.google.com/o/oauth2/v2/auth?state=test' }, '1', email).status, 'awaiting_code');
  for (const auth_url of ['javascript:alert(1)', 'https://accounts.google.com.evil.test/', 'https://user:pass@accounts.google.com/', 'http://accounts.google.com/']) {
    assert.throws(() => readAgyAuthFlow({ ...flow, status: 'awaiting_code', auth_url }, '1', email), /link could not be verified/);
  }
});

test('saved AGY flows restore only an unexpired reference, never credentials or proxy values', () => {
  assert.deepEqual(readAgyAuthReference(JSON.stringify({ ...flow, token: 'private', proxy_url: 'private' })), { flow_id: flow.flow_id, expires_at: expires });
  assert.equal(readAgyAuthReference(JSON.stringify({ ...flow, expires_at: '2000-01-01T00:00:00Z' })), null);
  assert.equal(readAgyAuthReference('broken'), null);
  assert.equal(readAgyAuthReference(JSON.stringify({ ...flow, flow_id: '../../private' })), null);
});

test('updated AGY flows cannot claim success without a confirmed matching update result', () => {
  assert.equal(confirmedAgyAuthResult(result, '1', email).updated, true);
  assert.throws(() => confirmedAgyAuthResult({ ...result, audit_id: '' }, '1', email));
  assert.throws(() => confirmedAgyAuthResult({ ...result, account: { id: '2', account: email } }, '1', email));
  assert.throws(() => readAgyAuthFlow({ ...flow, status: 'updated' }, '1', email));
  assert.equal(readAgyAuthFlow({ ...flow, status: 'updated', result }, '1', email).result?.updated, true);
  assert.equal(readAgyAuthFlow({ ...flow, status: 'unknown' }, '1', email).result, undefined);
});

test('AGY Auth JSON page messages have Chinese translations without overriding English', () => {
  try {
    setLanguage('zh-CN');
    for (const [english, chinese] of Object.entries(agyAuthJSONMessages)) {
      assert.notEqual(chinese, english); assert.equal(t(english), chinese);
    }
    setLanguage('en-US');
    assert.equal(t('Verify Google authorization'), 'Verify Google authorization');
  } finally { setLanguage('en-US'); }
});
