import assert from 'node:assert/strict';
import test from 'node:test';
import { APIError } from '../src/api.ts';
import { agyAccountEditChanges, agyAccountEditDraft, agyAccountEditInput, agyAccountEditProblem, confirmedAgyAccountEdit, readAgyAccountEditForm, type AgyAccountEditForm } from '../src/agy/edit-account.ts';
import { agyAccountEditMessages } from '../src/i18n/agy-account-edit.ts';
import { setLanguage, t } from '../src/i18n/index.ts';

const form: AgyAccountEditForm = {
  account: 'edit@example.com', revision: 'revision-1', plan: 'agy/pro', register_location: 'US',
  register_time: '2026-12-01', plan_start_time: '2026-12-11', plan_end_time: '2027-06-11', remark: 'Existing note',
  credentials_editable: true, credentials_reason: '', has_auth_json: true, has_proxy: true,
  proxy_url_masked: 'http://***:***@proxy.example.com:8080',
};
const raw = '{"auth_method":"consumer","id_token_email":"edit@example.com","token":{"access_token":"SYNTHETIC_ONLY","refresh_token":"SYNTHETIC_ONLY","expiry":"2027-01-01T10:00:00Z"},"extension":9007199254740993}';

test('AGY edit form validates the selected account and treats local values as current', () => {
  assert.equal(readAgyAccountEditForm(form, 'EDIT@example.com').plan, 'agy/pro');
  assert.throws(() => readAgyAccountEditForm(form, 'other@example.com'));
  assert.throws(() => readAgyAccountEditForm({ ...form, revision: '' }, form.account));
  assert.throws(() => readAgyAccountEditForm({ ...form, has_proxy: null }, form.account));
  const draft = agyAccountEditDraft(form);
  assert.equal(draft.plan_start_time, form.plan_start_time);
  assert.equal(draft.plan_end_time, form.plan_end_time);
  assert.equal(draft.auth_json, ''); assert.equal(draft.proxy_url, ''); assert.equal(draft.proxy_mode, 'keep');
  assert.deepEqual(agyAccountEditChanges(form, draft), []);
});

test('AGY metadata-only edits omit all secrets and immutable identity fields', () => {
  const draft = { ...agyAccountEditDraft(form), plan: 'agy/ultra-20x', remark: '' };
  const body = agyAccountEditInput(form, draft);
  assert.deepEqual(body, { revision: 'revision-1', plan: 'agy/ultra-20x', plan_start_time: '2026-12-11', plan_end_time: '2027-06-11', remark: '' });
  assert.deepEqual(agyAccountEditChanges(form, draft), ['Plan', 'Remark']);
  assert.equal('auth_json' in body, false); assert.equal('proxy_url' in body, false);
  assert.equal('account' in body, false); assert.equal('register_location' in body, false);
});

test('AGY proxy keep, replacement and removal have distinct request semantics', () => {
  const draft = agyAccountEditDraft(form);
  assert.equal('proxy_url' in agyAccountEditInput(form, { ...draft, proxy_url: 'unused' }), false);
  assert.equal(agyAccountEditInput(form, { ...draft, proxy_mode: 'replace', proxy_url: ' http://user:password@proxy.example.com:8080 ' }).proxy_url, 'http://user:password@proxy.example.com:8080');
  assert.equal(agyAccountEditInput(form, { ...draft, proxy_mode: 'remove' }).proxy_url, '');
  for (const proxy_url of ['', ' ', 'http://••••@proxy.example.com', 'javascript:alert(1)', 'no-proxy']) {
    assert.throws(() => agyAccountEditInput(form, { ...draft, proxy_mode: 'replace', proxy_url }));
  }
});

test('AGY auth edits preserve raw integer precision and verify the bound email', () => {
  const draft = agyAccountEditDraft(form);
  assert.equal(agyAccountEditInput(form, { ...draft, auth_json: raw }).auth_json, raw);
  assert.throws(() => agyAccountEditInput(form, { ...draft, auth_json: raw.replace('edit@example.com', 'other@example.com') }), /email must match/);
  assert.throws(() => agyAccountEditInput(form, { ...draft, auth_json: raw + ' '.repeat(1024 * 1024) }), /1 MiB/);
});

test('AGY credential restrictions leave metadata editable without accepting secret changes', () => {
  const restricted = { ...form, credentials_editable: false };
  const draft = { ...agyAccountEditDraft(restricted), remark: 'Allowed metadata edit' };
  assert.equal(agyAccountEditInput(restricted, draft).remark, 'Allowed metadata edit');
  assert.throws(() => agyAccountEditInput(restricted, { ...draft, auth_json: raw }), /current state/);
  assert.throws(() => agyAccountEditInput(restricted, { ...draft, proxy_mode: 'remove' }), /current state/);
});

test('AGY edits validate dates and supported plans without silently replacing saved values', () => {
  const draft = agyAccountEditDraft(form);
  assert.throws(() => agyAccountEditInput(form, { ...draft, plan: 'claude/cc-max-20x' }), /Choose Pro/);
  assert.throws(() => agyAccountEditInput(form, { ...draft, plan_end_time: '2027-02-30' }), /valid date/);
  assert.throws(() => agyAccountEditInput(form, { ...draft, plan_end_time: draft.plan_start_time }), /must be after/);
  assert.throws(() => agyAccountEditInput(form, { ...draft, remark: 'x'.repeat(2001) }), /2,000/);
});

test('AGY edit responses require confirmation and matching identity, with uncertain writes blocked', () => {
  const result = { updated: true, audit_id: '10', sync_job_id: '20', account: null, refresh_status: 'queued', refresh_message: 'Updated', updated_at: '2026-12-11T10:00:00Z', local_saved: true };
  assert.equal(confirmedAgyAccountEdit(result, '26', form.account).local_saved, true);
  assert.equal(confirmedAgyAccountEdit({ ...result, local_saved: false, refresh_status: 'unconfirmed', sync_job_id: null }, '26', form.account).updated, true);
  assert.equal(confirmedAgyAccountEdit({ ...result, refresh_status: 'unconfirmed', sync_job_id: null }, '26', form.account).local_saved, true);
  for (const patch of [{ local_saved: false }, { sync_job_id: null }, { sync_job_id: '' }, { sync_job_id: '0' }, { refresh_status: 'not_requested' }, { refresh_status: 'unconfirmed' }]) {
    assert.throws(() => confirmedAgyAccountEdit({ ...result, ...patch }, '26', form.account));
  }
  assert.throws(() => confirmedAgyAccountEdit({ ...result, account: { id: '99', account: form.account } }, '26', form.account));
  assert.throws(() => confirmedAgyAccountEdit({ ...result, updated: false }, '26', form.account));
  assert.throws(() => confirmedAgyAccountEdit({ ...result, audit_id: '' }, '26', form.account));
  assert.equal(agyAccountEditProblem(new APIError('Rejected', 422, 'ACCOUNT_EDIT_REJECTED')).uncertain, false);
  assert.equal(agyAccountEditProblem(new APIError('Stale', 409, 'ACCOUNT_EDIT_CONFLICT')).conflict, true);
  assert.equal(agyAccountEditProblem(new APIError('Disconnected', 0)).uncertain, true);
  assert.equal(agyAccountEditProblem(new APIError('Unknown', 409, 'ACCOUNT_EDIT_UNCONFIRMED')).uncertain, true);
  for (const code of ['ACCOUNT_EDIT_UNAVAILABLE', 'ACCOUNT_EDIT_LOGIN_FAILED', 'ACCOUNT_EDIT_REJECTED', 'SYNC_NOT_CONFIGURED']) {
    assert.equal(agyAccountEditProblem(new APIError('Pre-write failure', 502, code)).uncertain, false);
  }
  for (const patch of [{ local_saved: undefined }, { updated_at: 'invalid' }, { account: undefined }, { refresh_message: null }]) {
    assert.throws(() => confirmedAgyAccountEdit({ ...result, ...patch }, '26', form.account));
  }
});

test('AGY edit UI supports Chinese and English through the existing translation system', () => {
  try {
    setLanguage('zh-CN');
    for (const [english, chinese] of Object.entries(agyAccountEditMessages)) assert.equal(t(english), chinese);
    setLanguage('en-US'); assert.equal(t('Edit account'), 'Edit account');
  } finally { setLanguage('en-US'); }
});

test('AGY legacy edit metadata remains readable and accepts an actual registration date without defaulting it', () => {
  for (const register_time of [undefined, null, '']) {
    const legacy = readAgyAccountEditForm({ ...form, register_time }, form.account);
    const draft = agyAccountEditDraft(legacy);
    assert.equal(legacy.register_time, '');
    assert.equal(draft.register_time, '');
    assert.deepEqual(agyAccountEditChanges(legacy, draft), []);
    assert.throws(() => agyAccountEditInput(legacy, { ...draft, remark: 'Edited' }), /actual registration date/);
    const filled = { ...draft, register_time: '2026-12-01' };
    assert.equal(agyAccountEditInput(legacy, filled).register_time, '2026-12-01');
    assert.deepEqual(agyAccountEditChanges(legacy, filled), ['Registration date']);
    assert.throws(() => agyAccountEditInput(legacy, { ...draft, register_time: '2026-12-12' }), /on or before/);
    assert.throws(() => agyAccountEditInput(legacy, { ...draft, register_time: '2026-02-30' }), /valid date/);
  }
  assert.throws(() => readAgyAccountEditForm({ ...form, register_time: 12 }, form.account));
  const draft = agyAccountEditDraft(form);
  assert.equal(draft.register_time, '2026-12-01');
  assert.equal('register_time' in agyAccountEditInput(form, { ...draft, remark: 'Edited' }), false);
  assert.throws(() => agyAccountEditInput(form, { ...draft, register_time: '2026-12-02' }), /cannot be changed/);
  assert.throws(() => agyAccountEditInput(form, { ...draft, plan_start_time: '2026-11-30' }), /on or before/);
});
