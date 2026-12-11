import assert from 'node:assert/strict';
import test from 'node:test';
import { APIError } from '../src/api.ts';
import { importAgyRefreshToken, submitAgyCredentialFlow, uncertainAgySubmission } from '../src/agy/api.ts';
import { agyImportDates, agyImportParameters, emptyAgyImportDraft, validateRefreshToken, validateAgyImportDraft } from '../src/agy/import-rt.ts';
import { emptyAgyDraft, validateAgyDraft } from '../src/agy/validation.ts';
import { currentLanguage, setLanguage, t, translateMessage } from '../src/i18n/index.ts';
import { agyImportRTMessages } from '../src/i18n/agy-import-rt.ts';

test('RT dates use the Shanghai calendar and clamp six calendar months at month end', () => {
  const cases = [
    ['2026-12-09T15:59:59Z', '2026-12-09', '2027-06-09'],
    ['2026-12-09T16:00:00Z', '2026-12-10', '2027-06-10'],
    ['2026-08-31T00:00:00Z', '2026-08-31', '2027-02-28'],
    ['2027-08-31T00:00:00Z', '2027-08-31', '2028-02-29'],
    ['2026-12-31T00:00:00Z', '2026-12-31', '2027-06-30'],
  ];
  for (const [now, start, end] of cases) assert.deepEqual(agyImportDates(new Date(now)), { register_time: start, plan_start_time: start, plan_end_time: end });
});

test('RT drafts default to Auto and accept manual plans while other AGY forms require a plan choice', () => {
  const fresh = emptyAgyImportDraft(new Date('2026-12-09T16:00:00Z'));
  assert.equal(fresh.plan, 'auto');
  assert.equal(fresh.register_location, 'US');
  assert.equal(fresh.register_time, '2026-12-10');
  for (const key of ['proxy_url', 'remark'] as const) assert.equal(fresh[key], '');
  assert.deepEqual(validateAgyImportDraft(fresh), {});
  for (const plan of ['agy/pro', 'agy/ultra-5x', 'agy/ultra-20x'] as const) assert.deepEqual(validateAgyImportDraft({ ...fresh, plan }), {});
  for (const plan of ['', 'pro', 'AUTO', 'agy/free', 'agy/ultra', null, 12]) {
    const invalidDraft = JSON.parse(JSON.stringify({ ...fresh, plan }));
    assert.equal(validateAgyImportDraft(invalidDraft).plan, 'Choose Auto, Pro, Ultra 5x, or Ultra 20x.');
  }
  assert.deepEqual(Object.keys(validateAgyDraft({ ...emptyAgyDraft(), ...fresh }, 'authorize')), ['plan']);
  assert.deepEqual(validateAgyDraft({ ...emptyAgyDraft(), ...fresh, plan: 'agy/pro' }, 'authorize'), {});
  assert.equal(emptyAgyDraft().plan, '', 'AGY authorization/upload still require a manual plan choice');
});

test('RT input accepts one token and rejects multiple tokens without truncating or joining them', () => {
  assert.equal(validateRefreshToken(' \r\n single-test-token\r\n '), undefined);
  assert.equal(validateRefreshToken('x'.repeat(8192)), undefined);
  for (const text of ['', ' \t\r\n ']) assert.equal(validateRefreshToken(text), 'Enter a refresh token.');
  for (const separator of ['\n', '\r\n', '\r', ' ', '\t', '\u2028', '\u2029']) {
    assert.equal(validateRefreshToken(`first${separator}second`), 'One refresh token at a time. Multiline input is not supported.');
  }
  for (const text of ['null\0token', 'x'.repeat(8193)]) assert.equal(validateRefreshToken(text), 'Enter a valid refresh token.');
});

test('RT settings validate account details but leave submission plan bound to the verified flow', () => {
  const fresh = emptyAgyImportDraft(new Date('2026-12-09T16:00:00Z'));
  const invalid = validateAgyImportDraft({ ...fresh, register_location: 'UNKNOWN', plan_end_time: fresh.plan_start_time, proxy_url: 'file:///tmp/example', remark: 'x'.repeat(2001) });
  assert.deepEqual(Object.keys(invalid), ['register_location', 'plan_end_time', 'proxy_url', 'remark']);
  assert.ok(validateAgyImportDraft({ ...fresh, plan_start_time: '2026-02-30' }).plan_start_time);
  const tampered = { ...fresh, plan: 'agy/ultra-20x' as const, auth_json: 'not-a-client-credential', proxy_url: ' socks5://proxy.example:1080 ', remark: ' note ' };
  assert.deepEqual(agyImportParameters(tampered, ' verified@example.test '), { account: 'verified@example.test', register_location: 'US', register_time: '2026-12-10', plan_start_time: '2026-12-10', plan_end_time: '2027-06-10', proxy_url: 'socks5://proxy.example:1080', remark: 'note' });
  assert.equal('proxy_url' in agyImportParameters(fresh, 'verified@example.test'), false);
});

test('RT API sends one token and proxy to verification and returns only safe flow metadata', async () => {
  const previous = globalThis.fetch, calls: { url: string; body: Record<string, unknown> }[] = [];
  const signal = new AbortController().signal;
  let email = 'verified@example.test';
  let plan: unknown = 'agy/pro';
  try {
    globalThis.fetch = async (input, init) => {
      assert.equal(init?.signal, signal);
      calls.push({ url: String(input), body: JSON.parse(String(init?.body)) });
      return new Response(JSON.stringify({ success: true, data: { flow_id: 'rt-flow', status: 'ready', account_email: email, plan, expires_at: '2099-01-01T00:00:00Z', access_token: 'must-not-leave-wrapper', refresh_token: 'must-not-leave-wrapper', proxy_url: 'must-not-leave-wrapper' } }), { status: 200 });
    };
    const flow = await importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token', proxy_url: 'http://test-proxy.example:8080' }, signal);
    assert.deepEqual(flow, { flow_id: 'rt-flow', status: 'ready', account_email: email, plan: 'agy/pro', expires_at: '2099-01-01T00:00:00Z' });
    assert.deepEqual([...calls], [{ url: '/tk-register/api/agy/credential-flows/import-rt', body: { vendor_id: '1', refresh_token: 'test-refresh-token', proxy_url: 'http://test-proxy.example:8080' } }]);
    await assert.rejects(importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token', plan: 'agy/ultra-5x' }, signal), /does not match your selection/);
    assert.equal((await importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token', plan: 'agy/pro' }, signal)).plan, 'agy/pro');
    for (const selected of ['agy/ultra-5x', 'agy/ultra-20x'] as const) {
      plan = selected;
      assert.equal((await importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token' }, signal)).plan, selected);
      assert.equal((await importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token', plan: 'auto' }, signal)).plan, selected);
      assert.equal(calls.at(-1)?.body.plan, 'auto');
      assert.equal((await importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token', plan: selected }, signal)).plan, selected);
      assert.equal(calls.at(-1)?.body.plan, selected);
      await assert.rejects(importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token', plan: 'agy/pro' }, signal), /does not match your selection/);
    }
    for (plan of [undefined, null, '', 'pro', 'agy/free', 'agy/ultra', 'agy/Pro', {}, 42]) {
      await assert.rejects(importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token' }, signal), /supported AGY plan could not be detected/);
    }
    plan = 'agy/pro'; email = 'not-an-email';
    await assert.rejects(importAgyRefreshToken({ vendor_id: '1', refresh_token: 'test-refresh-token' }, signal), /complete account/);
  } finally { globalThis.fetch = previous; }
});

test('flow submission uses the existing endpoint once and never retries an unknown result', async () => {
  const previous = globalThis.fetch;
  let count = 0;
  const body = { vendor_id: '1', credential_flow_id: 'rt-flow', client_request_key: 'rt-test-request-key', parameters: agyImportParameters(emptyAgyImportDraft(), 'verified@example.test') };
  try {
    globalThis.fetch = async (input, init) => {
      count++;
      assert.equal(String(input), '/tk-register/api/agy/submissions');
      assert.deepEqual(JSON.parse(String(init?.body)), body);
      return new Response(JSON.stringify({ success: false, code: 'AGY_RESULT_UNCONFIRMED', message: 'Result is pending.' }), { status: 504 });
    };
    await assert.rejects(submitAgyCredentialFlow(body), cause => cause instanceof APIError && uncertainAgySubmission(cause));
    assert.equal(count, 1);
    assert.equal(uncertainAgySubmission(new APIError('Expired', 404, 'AGY_FLOW_NOT_FOUND')), false);
    assert.equal(uncertainAgySubmission(new APIError('Unknown', 409, 'AGY_FLOW_ALREADY_SUBMITTED')), true);
  } finally { globalThis.fetch = previous; }
});

test('RT labels and safe provider errors follow both supported languages', () => {
  const previous = currentLanguage();
  try {
    setLanguage('zh-CN');
    for (const source of Object.keys(agyImportRTMessages)) assert.notEqual(translateMessage(source), source, source);
    assert.equal(t('Validating RT…'), '正在验证 RT…');
    assert.equal(t('One refresh token at a time. Multiline input is not supported.'), '每次只能输入一个刷新令牌，不支持多行输入。');
    assert.equal(t('Refresh token import'), '刷新令牌导入');
    assert.equal(t('Ready to submit'), '可提交');
    assert.equal(t('Auto'), '自动');
    assert.equal(t('Selected plan'), '所选套餐');
    assert.equal(t('Validation failed'), '验证失败');
    assert.equal(t('Back'), '返回');
    setLanguage('en-US');
    assert.equal(t('Import RT'), 'Import RT');
    assert.equal(t('Process next account'), 'Process next account');
  } finally { setLanguage(previous); }
});

test('RT registration dates are required, real dates, and on or before the plan start', () => {
  const fresh = emptyAgyImportDraft(new Date('2026-12-09T16:00:00Z'));
  for (const register_time of ['', '2026-02-30', '2026-12-11']) assert.ok(validateAgyImportDraft({ ...fresh, register_time }).register_time);
  for (const register_time of ['2026-12-09', fresh.plan_start_time]) assert.deepEqual(validateAgyImportDraft({ ...fresh, register_time }), {});
  assert.equal(agyImportParameters({ ...fresh, register_time: '2026-12-01' }, 'verified@example.test').register_time, '2026-12-01');
});
