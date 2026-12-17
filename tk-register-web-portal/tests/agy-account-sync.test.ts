import assert from 'node:assert/strict';
import test from 'node:test';
import { APIError, type request } from '../src/api.ts';
import type { SyncedAccount } from '../src/accounts/types.ts';
import { localizedAgySyncMessage, syncAgyAccount } from '../src/agy/account-sync.ts';
import { setLanguage } from '../src/i18n/index.ts';
import { agyAccountListHash } from '../src/agy/account-navigation.ts';
import { readListFilters } from '../src/accounts/list-navigation.ts';

test('AGY filters preserve organization and keep member sources out of admin requests', () => {
  const filters = { page: 4, search: 'child+one@example.test & family', status: 'active', sources: 'myself,9' };
  const member = agyAccountListHash(false, filters);
  assert.equal(new URLSearchParams(member.split('?')[1]).get('organization'), 'agy');
  assert.deepEqual(readListFilters(member), filters);
  const admin = agyAccountListHash(true, filters);
  assert.equal(new URLSearchParams(admin.split('?')[1]).get('sources'), null);
  assert.match(admin, /^#\/account-pool\/accounts\?/);
  assert.deepEqual(readListFilters(admin), { ...filters, sources: 'all' });
});

const account: SyncedAccount = {
  id: '8', account: 'alex@example.test', plan: 'agy/pro', vendor_id: '1', vendor_name: 'TK Register 0',
  current_submission_id: '12', latest_submission_id: '12', submission_status: 'accepted',
  remote_id: '860077', platform_account_id: '41169', last_success_at: '2026-12-10T01:10:00Z',
  last_attempt_at: '2026-12-10T01:10:00Z', last_error: '', snapshot: null,
};

test('manual AGY sync waits for one POST result and returns the updated account without polling', async () => {
  const calls: { path: string; method: string; signal?: AbortSignal }[] = [];
  const signal = new AbortController().signal;
  let finish!: (value: { account: SyncedAccount }) => void;
  let completed = false;
  const response = new Promise<{ account: SyncedAccount }>(resolve => { finish = resolve; });
  const transport = (async (path: string, options: { method?: string; signal?: AbortSignal } = {}) => {
    calls.push({ path, method: options.method || 'GET', signal: options.signal });
    return response;
  }) as typeof request;
  const work = syncAgyAccount('/agy/accounts', '8', signal, transport).then(result => { completed = true; return result; });
  await Promise.resolve();
  assert.equal(completed, false);
  finish({ account });
  assert.deepEqual(await work, { account });
  assert.deepEqual(calls, [{ path: '/agy/accounts/8/sync', method: 'POST', signal }]);
});

test('AGY reason lookup warning retains the successful sync and translates at display time', async () => {
  const message = 'Account data updated, but the supplier reason could not be retrieved.';
  const result = await syncAgyAccount('/agy/accounts', '8', new AbortController().signal, (async () => ({ account, message })) as typeof request);
  assert.equal(result.account, account);
  assert.equal(result.account.last_error, '');
  assert.equal(result.message, message);
  try {
    setLanguage('zh-CN');
    assert.equal(localizedAgySyncMessage(result.message), '账号数据已更新，但未能获取上游最新的错误原因。');
    setLanguage('en-US');
    assert.equal(localizedAgySyncMessage(result.message), message);
  } finally { setLanguage('en-US'); }
});

test('admin sync preserves authentication, identity, busy and cooldown errors without retrying', async () => {
  for (const error of [
    new APIError('Session expired', 401),
    new APIError('Account changed', 409, 'ACCOUNT_CHANGED'),
    new APIError('Sync already running', 409, 'SYNC_RUNNING'),
    new APIError('Try again later', 429, 'RATE_LIMITED', 60),
    new APIError('Supplier request failed', 502, 'ACCOUNT_SYNC_FAILED'),
  ]) {
    const calls: string[] = [];
    const work = syncAgyAccount('/admin/agy/accounts', '8', new AbortController().signal, (async (path: string) => { calls.push(path); throw error; }) as typeof request);
    await assert.rejects(work, cause => cause === error);
    assert.deepEqual(calls, ['/admin/agy/accounts/8/sync']);
  }
});

test('a missing account, another account or an old queued response cannot be shown as a completed sync', async () => {
  for (const response of [null, {}, { account: { ...account, id: '9' } }, { job_id: '15', account_id: '8', status: 'pending' }]) {
    let calls = 0;
    await assert.rejects(syncAgyAccount('/agy/accounts', '8', new AbortController().signal, (async () => { calls++; return response; }) as typeof request), /could not be verified/);
    assert.equal(calls, 1);
  }
});

test('navigation abort prevents sending a request or using a late result', async () => {
  const before = new AbortController(); before.abort();
  let calls = 0;
  const transport = (async () => { calls++; return { account }; }) as typeof request;
  await assert.rejects(syncAgyAccount('/agy/accounts', '8', before.signal, transport), { name: 'AbortError' });
  assert.equal(calls, 0);
  const during = new AbortController();
  await assert.rejects(syncAgyAccount('/agy/accounts', '8', during.signal, (async () => { calls++; during.abort(); return { account }; }) as typeof request), { name: 'AbortError' });
  assert.equal(calls, 1);
});

test('network failure is reported without repeating the POST', async () => {
  let calls = 0;
  const failure = new Error('network unavailable');
  await assert.rejects(syncAgyAccount('/agy/accounts', '8', new AbortController().signal, (async () => { calls++; throw failure; }) as typeof request), cause => cause === failure);
  assert.equal(calls, 1);
});

test('AGY saved cooldown and live API errors translate at display time and retain original details', () => {
  const saved = 'Supplier account queries are temporarily rate limited. Try again in 23 seconds. Previously collected data is retained.';
  const live = new APIError('Query quota reached.', 429, 'SUPPLIER_RATE_LIMITED', 23, 'accounts');
  const unknown = 'New upstream detail: provider-record-41169';
  try {
    setLanguage('en-US');
    assert.equal(localizedAgySyncMessage(saved), saved);
    assert.equal(localizedAgySyncMessage(live), live.message);
    setLanguage('zh-CN');
    assert.equal(localizedAgySyncMessage(saved), localizedAgySyncMessage(live));
    assert.match(localizedAgySyncMessage(saved), /23 秒后重试/);
    assert.equal(localizedAgySyncMessage(unknown), unknown);
    assert.equal(live.code, 'SUPPLIER_RATE_LIMITED');
    assert.equal(live.retryAfter, 23);
    setLanguage('en-US');
    assert.equal(localizedAgySyncMessage(saved), saved);
  } finally { setLanguage('en-US'); }
});
