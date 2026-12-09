import assert from 'node:assert/strict';
import test from 'node:test';
import { APIError } from '../src/api.ts';
import { confirmedAgyFlow, confirmedAgySubmission, uncertainAgySubmission } from '../src/agy/api.ts';
import { AGY_AUTH_LIMIT, agyLocations, agyParameters, emptyAgyDraft, parseAgyAuthJSON, validateAgyDraft, validateAgyProxy } from '../src/agy/validation.ts';
import type { AgyFlow, AgySubmissionDetail } from '../src/agy/types.ts';

const auth = { auth_method: 'consumer', id_token_email: 'agy@example.com', token: { access_token: 'fixture-access', refresh_token: 'fixture-refresh', expiry: '2027-01-02T03:04:05+08:00', preserved: 'yes' }, extra: { project: 'fixture-project' } };
const draft = { ...emptyAgyDraft(), account: auth.id_token_email, plan: 'agy/pro', register_location: 'JP', plan_start_time: '2026-12-10', plan_end_time: '2027-01-10', auth_json: JSON.stringify(auth) };

test('AGY validates its own schema without Claude fields and preserves extensions', () => {
  assert.deepEqual(parseAgyAuthJSON(JSON.stringify(auth)), auth);
  assert.deepEqual(parseAgyAuthJSON(JSON.stringify(JSON.stringify(auth))), auth);
  assert.deepEqual(parseAgyAuthJSON(JSON.stringify({ ...auth, auth_method: 'documented-later-method' })).extra, auth.extra);
  assert.deepEqual(validateAgyDraft(draft, 'upload'), {});
  for (const value of [{ ...auth, auth_method: '' }, { ...auth, id_token_email: 'invalid' }, { ...auth, token: { ...auth.token, refresh_token: '' } }, { ...auth, token: { ...auth.token, expiry: '2026-02-30T00:00:00Z' } }, { ...auth, token: { ...auth.token, expiry: '2026-12-10T24:00:00Z' } }, [], 'invalid']) assert.throws(() => parseAgyAuthJSON(JSON.stringify(value)));
  assert.equal(AGY_AUTH_LIMIT, 1024 * 1024);
  assert.throws(() => parseAgyAuthJSON(JSON.stringify({ ...auth, extra: 'x'.repeat(AGY_AUTH_LIMIT) })), /1 MiB/);
});

test('AGY metadata is validated before authorization without requiring upload credentials', () => {
  assert.deepEqual(validateAgyDraft({ ...draft, auth_json: '', account: '' }, 'authorize'), {});
  assert.ok(validateAgyDraft({ ...draft, plan: 'claude/cc-Pro' }, 'authorize').plan);
  assert.ok(validateAgyDraft({ ...draft, plan_end_time: draft.plan_start_time }, 'authorize').plan_end_time);
  assert.ok(validateAgyDraft({ ...draft, account: 'another@example.com' }, 'upload').account);
  assert.deepEqual(validateAgyDraft({ ...draft, account: ' AGY@example.com ' }, 'upload'), {});
  assert.equal(agyLocations.length, 39);
  for (const location of ['VN', 'JP', 'GB', 'NG', 'US']) assert.ok(agyLocations.some(item => item.value === location));
  assert.equal(emptyAgyDraft().plan, '');
});

test('AGY parameters exclude Claude business fields and flow submissions exclude all Auth JSON', () => {
  const uploaded = agyParameters(draft, 'upload');
  assert.equal(uploaded.auth_json, JSON.stringify(auth));
  for (const key of ['password', 'register_time', 'payment_method', 'claude_device_ids', 'proxy_url']) assert.equal(key in uploaded, false);
  const authorized = agyParameters({ ...draft, proxy_url: ' socks5://proxy.example:1080 ', remark: ' note ' }, 'authorize', 'authorized@example.com');
  assert.equal(authorized.account, 'authorized@example.com');
  assert.equal(authorized.proxy_url, 'socks5://proxy.example:1080');
  assert.equal(authorized.remark, 'note');
  assert.equal('auth_json' in authorized, false);
  assert.equal(validateAgyProxy(''), '');
  assert.ok(validateAgyProxy('file:///tmp/not-a-proxy'));
});

test('uploaded Auth JSON preserves unknown large integers without numeric roundtrips', () => {
  const text = JSON.stringify(auth).replace('"project":"fixture-project"', '"project":"fixture-project","large_id":900719925474099312345');
  assert.equal(agyParameters({ ...draft, auth_json: text }, 'upload').auth_json, text);
  assert.equal(agyParameters({ ...draft, auth_json: JSON.stringify(text) }, 'upload').auth_json, text);
});

test('unconfirmed writes stay pending and cannot be treated as accepted', () => {
  for (const status of [0, 200, 502, 504]) assert.equal(uncertainAgySubmission(new APIError('uncertain', status)), true);
  for (const status of [400, 403, 409, 429]) assert.equal(uncertainAgySubmission(new APIError('rejected', status)), false);
  for (const code of ['AGY_RESULT_UNCONFIRMED', 'AGY_FLOW_ALREADY_SUBMITTED', 'ACCOUNT_ALREADY_SUBMITTED']) assert.equal(uncertainAgySubmission(new APIError('already sent', 409, code)), true);
  assert.throws(() => confirmedAgySubmission({} as AgySubmissionDetail));
  assert.throws(() => confirmedAgySubmission({ submission: { id: '1', status: 'online' } } as unknown as AgySubmissionDetail));
  for (const fields of [{}, { remote_id: '123', remote_alias: '' }, { remote_id: null, remote_alias: 'agy-test' }]) assert.throws(() => confirmedAgySubmission({ submission: { id: '1', status: 'accepted', ...fields } } as unknown as AgySubmissionDetail));
  assert.equal(confirmedAgySubmission({ submission: { id: '1', status: 'accepted', remote_id: '123', remote_alias: 'agy-test' } } as AgySubmissionDetail).submission.status, 'accepted');
});

test('authorization links and ready account metadata are checked before use', () => {
  const flow = { flow_id: 'test-flow', status: 'awaiting_code', expires_at: '2027-01-01T00:00:00Z', auth_url: 'https://accounts.example.test/authorize' } as AgyFlow;
  assert.equal(confirmedAgyFlow(flow), flow);
  assert.throws(() => confirmedAgyFlow({ ...flow, auth_url: 'javascript:alert(1)' }));
  assert.throws(() => confirmedAgyFlow({ ...flow, auth_url: 'https://user:password@example.test/' }));
  assert.throws(() => confirmedAgyFlow({ ...flow, status: 'ready' }, true));
  assert.equal(confirmedAgyFlow({ ...flow, status: 'ready', account_email: auth.id_token_email }, true).account_email, auth.id_token_email);
});
