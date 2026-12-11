import assert from 'node:assert/strict';
import test from 'node:test';
import { curlExample, docTopics, endpoints, agyAuthJSONUpdateResponse } from '../src/docs/data.ts';
import { agyEditErrors, agyEditExamples, agyEditFields, agyEditNotes, agyEditResponse, agyEditResponseFields } from '../src/docs/agy-edit-data.ts';
import { setLanguage, t } from '../src/i18n/index.ts';

test('AGY edit documentation generates a partial edit for the current deployment', () => {
  const curl = curlExample('edit-agy-account', 'https://tk.example.test/tk-register/api/v1');
  assert.ok(curl.includes('https://tk.example.test/tk-register/api/v1/vendors/tk-register-0/agy/accounts/edit'));
  assert.ok(curl.includes('Authorization: Bearer ${TK_REGISTER_API_TOKEN}'));
  assert.doesNotMatch(curl, /Idempotency-Key|revision|\/claude\//);
  const body = JSON.parse(curl.split("<<'JSON'\n")[1].split('\nJSON')[0]);
  assert.deepEqual(Object.keys(body), ['username', 'account', 'plan', 'remark']);
  assert.notEqual(body.username, body.account);
  assert.equal(endpoints['edit-agy-account'].scope, 'agy:accounts:edit');
  assert.ok(docTopics.some(topic => topic.id === 'edit-agy-account'));
  assert.deepEqual(agyEditFields.filter(field => field.required).map(field => field.name), ['username', 'account']);
});

test('AGY edit examples distinguish omission, explicit clearing, and full authentication replacement', () => {
  const bodies = agyEditExamples.map(example => example.body);
  assert.ok(bodies.some(body => 'remark' in body && body.remark === ''));
  assert.ok(bodies.some(body => 'proxy_url' in body && body.proxy_url === ''));
  assert.ok(bodies.some(body => 'proxy_url' in body && String(body.proxy_url).startsWith('http://')));
  for (const body of bodies) {
    assert.equal(Object.keys(body).length, 3);
    assert.equal('revision' in body || 'register_location' in body, false);
    if ('auth_json' in body) {
      assert.equal(body.auth_json.id_token_email, body.account);
      assert.equal(body.auth_json.auth_method, 'consumer');
      assert.ok(body.auth_json.token.access_token && body.auth_json.token.refresh_token);
    }
  }
});

test('AGY edit response documents a persisted job without implying a fresh observation', () => {
  assert.equal(agyEditResponse.data.updated, true);
  assert.equal(agyEditResponse.data.local_saved, true);
  assert.equal(agyEditResponse.data.refresh_status, 'queued');
  assert.match(agyEditResponse.data.sync_job_id, /^[1-9]\d*$/);
  assert.equal(agyEditResponse.data.account, null);
  assert.doesNotMatch(JSON.stringify(agyEditResponse), /access_token|refresh_token|auth_json|proxy_url|ciphertext/);
  assert.equal(agyAuthJSONUpdateResponse(7.2).data.refresh_status, 'not_requested', 'Standalone credential update contract stays unchanged');
  assert.equal(agyEditErrors.find(error => error.code === 'ACCOUNT_EDIT_UNCONFIRMED')?.status, '409 / 504');
  assert.equal(agyEditErrors.find(error => error.code === 'ACCOUNT_EDIT_NO_CHANGES')?.status, '400');
  assert.equal(agyEditErrors.find(error => error.code === 'REGISTRATION_DATE_REQUIRED')?.status, '400');
  assert.equal(agyEditFields.find(field => field.name === 'register_time')?.required, undefined, 'Existing saved registration dates can be omitted');
  assert.match(agyEditNotes.local, /400 REGISTRATION_DATE_REQUIRED/);
  const registrationExample = agyEditExamples.find(example => 'register_time' in example.body);
  assert.ok(registrationExample && 'register_time' in registrationExample.body);
  assert.equal(registrationExample.body.register_time, '2026-12-01', 'Legacy accounts have an explicit date-repair example');
});

test('AGY edit contract, examples and recovery guidance have Chinese translations', () => {
  const endpoint = endpoints['edit-agy-account'];
  const texts = [endpoint.title, endpoint.description, endpoint.note, ...Object.values(agyEditNotes), ...agyEditFields.map(field => field.description), ...agyEditResponseFields.map(field => field.description), ...agyEditErrors.map(error => error.description), ...agyEditExamples.map(example => example.title)];
  try {
    setLanguage('zh-CN');
    for (const text of texts) assert.notEqual(t(text), text, `Missing Chinese translation: ${text}`);
    setLanguage('en-US');
    for (const text of texts) assert.equal(t(text), text);
  } finally { setLanguage('en-US'); }
});
