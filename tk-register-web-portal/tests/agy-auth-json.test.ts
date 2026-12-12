import assert from 'node:assert/strict';
import test from 'node:test';
import { agyAuthDocument, agyAuthFlowStorageKey, agyAuthProxyInput, agyRTAuthInput, readAgyAuthSavedProxy, confirmedAgyAuthResult, readAgyAuthFlow, readAgyAuthReference } from '../src/agy/auth-json.ts';
import { agyAuthJSONMessages } from '../src/i18n/agy-auth-json.ts';
import { setLanguage, t } from '../src/i18n/index.ts';

const email = 'agy@example.com';
const raw = '{"auth_method":"consumer","id_token_email":"agy@example.com","token":{"access_token":"SYNTHETIC_ONLY","refresh_token":"SYNTHETIC_ONLY","expiry":"2027-01-01T10:00:00Z"},"extension":9007199254740993}';
const expires = new Date(Date.now() + 300_000).toISOString();
const flow = { flow_id: 'abcdefghijklmnop1234', status: 'ready', expires_at: expires, account_email: email };
const result = { updated: true };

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

test('updated AGY flows require an explicit update confirmation only', () => {
  assert.deepEqual(confirmedAgyAuthResult(result), { updated: true });
  for (const invalid of [null, {}, { updated: false }, { updated: 'true' }]) {
    assert.throws(() => confirmedAgyAuthResult(invalid), /could not be confirmed/);
  }
  assert.throws(() => readAgyAuthFlow({ ...flow, status: 'updated' }, '1', email));
  assert.deepEqual(readAgyAuthFlow({ ...flow, status: 'updated', result }, '1', email).result, { updated: true });
  assert.equal(readAgyAuthFlow({ ...flow, status: 'unknown' }, '1', email).result, undefined);
});

test('RT credential update accepts one token and never sends saved proxy masks or submission fields', () => {
  assert.deepEqual(agyRTAuthInput('  synthetic-rt  ', 'saved', 'http://masked:****@proxy.test:8080'), { refresh_token: 'synthetic-rt', proxy_mode: 'saved' });
  assert.deepEqual(agyRTAuthInput('synthetic-rt', 'direct', 'http://stale.test:8080'), { refresh_token: 'synthetic-rt', proxy_mode: 'direct' });
  assert.deepEqual(agyRTAuthInput('synthetic-rt', 'custom', ' http://user:pass@proxy.test:8080 '), { refresh_token: 'synthetic-rt', proxy_mode: 'custom', proxy_url: 'http://user:pass@proxy.test:8080' });
  for (const token of ['', 'one two', 'one\ntwo', 'one\rtwo', 'one\u0000two', 'x'.repeat(8193)]) assert.throws(() => agyRTAuthInput(token, 'direct', ''), /one refresh token/);
  for (const proxy of ['', 'https://masked:****@proxy.test:8080', 'not-a-proxy', 'javascript:alert(1)']) assert.throws(() => agyAuthProxyInput('custom', proxy));
});

test('saved proxy reads distinguish direct access from unreadable or partial data', () => {
  assert.deepEqual(readAgyAuthSavedProxy({ has_proxy: false, proxy_url_masked: '' }), { has_proxy: false, proxy_url_masked: '' });
  assert.deepEqual(readAgyAuthSavedProxy({ has_proxy: true, proxy_url_masked: 'http://***:***@proxy.test:8080' }), { has_proxy: true, proxy_url_masked: 'http://***:***@proxy.test:8080' });
  for (const invalid of [null, {}, { has_proxy: true, proxy_url_masked: '' }, { has_proxy: false, proxy_url_masked: 'stale' }]) assert.throws(() => readAgyAuthSavedProxy(invalid), /could not be loaded/);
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
