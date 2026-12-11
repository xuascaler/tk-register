import assert from 'node:assert/strict';
import test from 'node:test';
import { agyAuthJSONUpdateResponse, authJSONUpdateResponse, curlExample, endpoints } from '../src/docs/data.ts';
import { agyAuthJSONUpdateErrors, agyAuthJSONUpdateFields } from '../src/docs/agy-auth-json-data.ts';
import { setLanguage, t } from '../src/i18n/index.ts';

test('AGY credential update cURL supplies the complete AGY object without mutable account settings', () => {
  const example = curlExample('update-agy-auth-json', 'https://tk.example.test/tk-register/api/v1');
  assert.ok(example.includes('https://tk.example.test/tk-register/api/v1/vendors/tk-register-0/agy/accounts/auth-json'));
  assert.ok(example.includes('Authorization: Bearer ${TK_REGISTER_API_TOKEN}'));
  assert.equal(/Idempotency-Key|\/claude\//.test(example), false);
  const body = JSON.parse(example.split("<<'JSON'\n")[1].split('\nJSON')[0]);
  assert.deepEqual(Object.keys(body), ['username', 'account', 'auth_json']);
  assert.notEqual(body.username, body.account);
  assert.equal(body.account, body.auth_json.id_token_email);
  assert.equal(body.auth_json.auth_method, 'consumer');
  assert.ok(body.auth_json.token.access_token && body.auth_json.token.refresh_token);
  assert.ok(Number.isFinite(Date.parse(body.auth_json.token.expiry)));
  for (const key of ['proxy_url', 'plan', 'register_time', 'claude_device_ids', 'password']) assert.equal(example.includes(`"${key}"`), false);
  assert.equal(endpoints['update-agy-auth-json'].scope, 'agy:auth-json:update');
  assert.equal(endpoints['update-auth-json'].scope, 'claude:auth-json:update');
});

test('AGY update response keeps saved AGY identity and does not expose credentials or imply a completed sync', () => {
  for (const rate of [7.2, 8]) {
    const response = agyAuthJSONUpdateResponse(rate);
    assert.equal(response.data.updated, true);
    assert.equal(response.data.refresh_status, 'not_requested');
    assert.equal(response.data.account.remote_id, '860077');
    assert.equal(response.data.account.platform_account_id, '41169');
    assert.equal(response.data.account.snapshot.account_status, 'offline');
    assert.ok(Date.parse(response.data.account.snapshot.collected_at) < Date.parse(response.data.updated_at));
    assert.equal(response.data.account.snapshot.cost_total_usd, response.data.account.snapshot.cost_total / rate);
    assert.doesNotMatch(JSON.stringify(response), /access_token|refresh_token|auth_json|proxy_url|ciphertext/);
    assert.equal(authJSONUpdateResponse(rate).data.account.remote_id, '300001');
  }
});

test('AGY update documentation translates its contract and distinguishes uncertain writes', () => {
  setLanguage('zh-CN');
  const texts = [
    endpoints['update-agy-auth-json'].title,
    endpoints['update-agy-auth-json'].description,
    endpoints['update-agy-auth-json'].note,
    ...agyAuthJSONUpdateFields.map(field => field.description),
    ...agyAuthJSONUpdateErrors.map(error => error.description),
  ];
  for (const text of texts) assert.notEqual(t(text), text, `Missing Chinese translation: ${text}`);
  setLanguage('en-US');
  for (const text of texts) assert.equal(t(text), text);
  assert.equal(agyAuthJSONUpdateErrors.find(error => error.code === 'AUTH_JSON_UPDATE_UNCONFIRMED')?.status, '504');
  assert.equal(agyAuthJSONUpdateErrors.find(error => error.code === 'AUTH_JSON_UPDATE_REJECTED')?.status, '502');
  assert.equal(agyAuthJSONUpdateErrors.find(error => error.code === 'REGISTRATION_DATE_REQUIRED')?.status, '400');
  assert.match(endpoints['update-agy-auth-json'].note, /registration date.*Edit account/);
});
