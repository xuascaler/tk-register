import assert from 'node:assert/strict';
import test from 'node:test';
import { APIError, localizedError } from '../src/api.ts';
import { currentLanguage, setLanguage } from '../src/i18n/index.ts';
import { AuthFieldError } from '../src/submissions/validation.ts';
import { confirmedAgyFlow, confirmedAgySubmission, uncertainAgySubmission } from '../src/agy/api.ts';
import { AGY_AUTH_LIMIT, agyLocations, agyParameters, emptyAgyDraft, parseAgyAuthJSON, validateAgyDraft, validateAgyProxy } from '../src/agy/validation.ts';
import type { AgyFlow, AgySubmissionDetail } from '../src/agy/types.ts';

const auth = { auth_method: 'consumer', id_token_email: 'agy@example.com', token: { access_token: 'fixture-access', refresh_token: 'fixture-refresh', expiry: '2027-01-02T03:04:05+08:00', preserved: 'yes' }, extra: { project: 'fixture-project' } };
const draft = { ...emptyAgyDraft(), account: auth.id_token_email, plan: 'agy/pro', register_location: 'JP', register_time: '2026-12-10', plan_start_time: '2026-12-10', plan_end_time: '2027-01-10', auth_json: JSON.stringify(auth) };

test('AGY validates its own schema without Claude fields and preserves extensions', () => {
  assert.deepEqual(parseAgyAuthJSON(JSON.stringify(auth)), auth);
  assert.deepEqual(parseAgyAuthJSON(JSON.stringify(JSON.stringify(auth))), auth);
  assert.deepEqual(parseAgyAuthJSON(JSON.stringify({ ...auth, auth_method: 'documented-later-method' })).extra, auth.extra);
  assert.deepEqual(validateAgyDraft(draft, 'upload'), {});
  for (const value of [{ ...auth, auth_method: '' }, { ...auth, id_token_email: 'invalid' }, { ...auth, token: { ...auth.token, refresh_token: '' } }, { ...auth, token: { ...auth.token, expiry: '2026-02-30T00:00:00Z' } }, { ...auth, token: { ...auth.token, expiry: '2026-12-10T24:00:00Z' } }, [], 'invalid']) assert.throws(() => parseAgyAuthJSON(JSON.stringify(value)));
  assert.equal(AGY_AUTH_LIMIT, 1024 * 1024);
  assert.throws(() => parseAgyAuthJSON(JSON.stringify({ ...auth, extra: 'x'.repeat(AGY_AUTH_LIMIT) })), /1 MiB/);
});

test('AGY Auth JSON validation retains field keys and renders saved errors in the current language', () => {
  for (const [value, field] of [
    [{ ...auth, auth_method: '' }, 'auth_method'],
    [{ ...auth, id_token_email: 'invalid' }, 'id_token_email'],
    [{ ...auth, token: [] }, 'token'],
    [{ ...auth, token: { ...auth.token, access_token: '' } }, 'token.access_token'],
    [{ ...auth, token: { ...auth.token, refresh_token: '' } }, 'token.refresh_token'],
    [{ ...auth, token: { ...auth.token, expiry: 'invalid' } }, 'token.expiry'],
  ] as const) {
    assert.throws(() => parseAgyAuthJSON(JSON.stringify(value)), cause => cause instanceof AuthFieldError && cause.params.field === field);
  }
  const error = validateAgyDraft({ ...draft, auth_json: JSON.stringify({ ...auth, token: { ...auth.token, refresh_token: '' } }) }, 'upload').auth_json;
  assert.ok(error instanceof AuthFieldError);
  const originalLanguage = currentLanguage();
  try {
    setLanguage('en-US');
    assert.equal(error.localizedMessage, 'token.refresh_token must be a non-empty string.');
    setLanguage('zh-CN');
    assert.equal(error.localizedMessage, 'token.refresh_token 必须是非空字符串。');
    assert.equal(error.message, 'token.refresh_token must be a non-empty string.', 'Changing display language must not alter the original validation result');
    setLanguage('en-US');
    assert.equal(error.localizedMessage, error.message);
  } finally { setLanguage(originalLanguage); }
});

test('AGY server validation errors switch languages without losing the API error or original message', () => {
  const message = 'AGY Auth JSON requires nonempty access_token and refresh_token values.';
  const error = new APIError(message, 400, 'INVALID_PARAMETERS');
  const originalLanguage = currentLanguage();
  try {
    setLanguage('zh-CN');
    assert.equal(localizedError(error), 'AGY Auth JSON 必须包含非空的 access_token 和 refresh_token。');
    setLanguage('en-US');
    assert.equal(localizedError(error), message);
    assert.equal(error.message, message);
    assert.equal(error.code, 'INVALID_PARAMETERS');
    assert.equal(error.status, 400);
  } finally { setLanguage(originalLanguage); }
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

test('AGY new submissions require an upstream plan without rewriting historical plans', () => {
  for (const mode of ['authorize', 'upload'] as const) {
    for (const plan of ['agy/pro', 'agy/ultra-5x', 'agy/ultra-20x']) {
      assert.deepEqual(validateAgyDraft({ ...draft, plan }, mode), {});
      assert.equal(agyParameters({ ...draft, plan }, mode).plan, plan);
    }
    assert.equal(validateAgyDraft({ ...draft, plan: 'agy/ultra' }, mode).plan, 'Choose Pro, Ultra 5x, or Ultra 20x.');
  }
  const historical = { submission: { id: 'legacy', status: 'accepted', plan: 'agy/ultra', remote_id: '123', remote_alias: 'agy-xxxx-123' } } as AgySubmissionDetail;
  assert.equal(confirmedAgySubmission(historical).submission.plan, 'agy/ultra');
});

test('AGY parameters exclude Claude business fields and flow submissions exclude all Auth JSON', () => {
  const uploaded = agyParameters(draft, 'upload');
  assert.equal(uploaded.auth_json, JSON.stringify(auth));
  assert.equal(uploaded.register_time, draft.register_time);
  for (const key of ['password', 'payment_method', 'claude_device_ids', 'proxy_url']) assert.equal(key in uploaded, false);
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

test('AGY authorization and JSON uploads default registration to the Shanghai date and validate it', () => {
  assert.equal(emptyAgyDraft(new Date('2026-12-09T15:59:59Z')).register_time, '2026-12-09');
  assert.equal(emptyAgyDraft(new Date('2026-12-09T16:00:00Z')).register_time, '2026-12-10');
  for (const mode of ['authorize', 'upload'] as const) {
    for (const register_time of ['', '2026-02-30', '2026-12-11']) assert.ok(validateAgyDraft({ ...draft, register_time }, mode).register_time);
    for (const register_time of ['2026-12-01', draft.plan_start_time]) {
      assert.deepEqual(validateAgyDraft({ ...draft, register_time }, mode), {});
      assert.equal(agyParameters({ ...draft, register_time }, mode).register_time, register_time);
    }
  }
});
