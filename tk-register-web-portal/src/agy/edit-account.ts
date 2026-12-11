import { APIError, errorMessage } from '../api';
import type { SyncedAccount } from '../accounts/types';
import { agyAuthDocument } from './auth-json';
import { agyPlans, sameAgyEmail, validAgyDate, validateAgyProxy } from './validation';

export type AgyAccountEditForm = {
  account: string; revision: string; plan: string; register_location: string;
  register_time: string; plan_start_time: string; plan_end_time: string; remark: string;
  credentials_editable: boolean; credentials_reason: string;
  has_auth_json: boolean; has_proxy: boolean; proxy_url_masked: string;
};
export type AgyAccountEditDraft = Pick<AgyAccountEditForm, 'plan' | 'register_time' | 'plan_start_time' | 'plan_end_time' | 'remark'> & {
  auth_json: string; proxy_mode: 'keep' | 'replace' | 'remove'; proxy_url: string;
};
export type AgyAccountEditInput = Pick<AgyAccountEditForm, 'revision' | 'plan' | 'plan_start_time' | 'plan_end_time' | 'remark'> & { register_time?: string; auth_json?: string; proxy_url?: string };
export type AgyAccountEditResult = {
  updated: true; audit_id: string; account: SyncedAccount | null; sync_job_id: string | null; refresh_status: 'queued' | 'unconfirmed';
  refresh_message: string; updated_at: string; local_saved: boolean;
};
export const agyEditUnknownMessage = 'The account edit result could not be confirmed. Do not save it again. Check the account before continuing.';

export function readAgyAccountEditForm(value: unknown, email: string): AgyAccountEditForm {
  const form = value as Partial<AgyAccountEditForm> | null;
  const text = ['account', 'revision', 'plan', 'register_location', 'plan_start_time', 'plan_end_time', 'remark', 'credentials_reason', 'proxy_url_masked'] as const;
  if (!form || text.some(key => typeof form[key] !== 'string') || !form.revision || !sameAgyEmail(form.account || '', email) ||
    typeof form.credentials_editable !== 'boolean' || typeof form.has_auth_json !== 'boolean' || typeof form.has_proxy !== 'boolean') {
    throw new Error('The saved account information could not be loaded. Please try again.');
  }
  if (form.register_time != null && typeof form.register_time !== 'string') throw new Error('The saved account information could not be loaded. Please try again.');
  return { ...form, register_time: form.register_time || '' } as AgyAccountEditForm;
}

export function agyAccountEditDraft(form: AgyAccountEditForm): AgyAccountEditDraft {
  return { plan: form.plan, register_time: form.register_time || '', plan_start_time: form.plan_start_time, plan_end_time: form.plan_end_time, remark: form.remark, auth_json: '', proxy_mode: 'keep', proxy_url: '' };
}

export function agyAccountEditChanges(form: AgyAccountEditForm, draft: AgyAccountEditDraft): string[] {
  const changed: string[] = [];
  if (form.plan !== draft.plan) changed.push('Plan');
  if ((form.register_time || '') !== draft.register_time) changed.push('Registration date');
  if (form.plan_start_time !== draft.plan_start_time || form.plan_end_time !== draft.plan_end_time) changed.push('Dates');
  if (form.remark !== draft.remark) changed.push('Remark');
  if (draft.auth_json.trim()) changed.push('Auth JSON');
  if (draft.proxy_mode !== 'keep') changed.push('Proxy URL');
  return changed;
}

export function agyAccountEditInput(form: AgyAccountEditForm, draft: AgyAccountEditDraft): AgyAccountEditInput {
  if (!agyPlans.some(plan => plan.value === draft.plan)) throw new Error('Choose Pro, Ultra 5x, or Ultra 20x.');
  if (!draft.register_time) throw new Error('Registration date is required for this existing account. Please enter its actual registration date.');
  if (!validAgyDate(draft.register_time)) throw new Error('Choose a valid date.');
  if (form.register_time && draft.register_time !== form.register_time) throw new Error('Registration date cannot be changed.');
  if (validAgyDate(draft.plan_start_time) && draft.register_time > draft.plan_start_time) throw new Error('Registration date must be on or before the plan start date.');
  if (!validAgyDate(draft.plan_start_time) || !validAgyDate(draft.plan_end_time)) throw new Error('Choose a valid date.');
  if (draft.plan_end_time <= draft.plan_start_time) throw new Error('Plan end date must be after the plan start date.');
  if (Array.from(draft.remark).length > 2000 || draft.remark.includes('\0')) throw new Error('Remark must be 2,000 characters or fewer and cannot contain null characters.');
  const body: AgyAccountEditInput = { revision: form.revision, plan: draft.plan, plan_start_time: draft.plan_start_time, plan_end_time: draft.plan_end_time, remark: draft.remark };
  if (!form.register_time) body.register_time = draft.register_time;
  if (!form.credentials_editable && (draft.auth_json.trim() || draft.proxy_mode !== 'keep')) throw new Error('Credentials and proxy cannot be changed in this account’s current state.');
  if (draft.auth_json.trim()) body.auth_json = agyAuthDocument(draft.auth_json, form.account);
  if (draft.proxy_mode === 'remove') body.proxy_url = '';
  if (draft.proxy_mode === 'replace') {
    if (!draft.proxy_url.trim() || draft.proxy_url.includes('••') || new TextEncoder().encode(draft.proxy_url.trim()).length > 4096) throw new Error('Enter the complete new proxy URL.');
    const error = validateAgyProxy(draft.proxy_url);
    if (error) throw new Error(error);
    const url = new URL(draft.proxy_url.trim());
    if (url.search || url.hash || url.pathname && url.pathname !== '/') throw new Error('The proxy URL cannot contain a query, fragment, or path.');
    body.proxy_url = draft.proxy_url.trim();
  }
  return body;
}

export function confirmedAgyAccountEdit(value: unknown, accountID: string, email: string): AgyAccountEditResult {
  const result = value as Partial<AgyAccountEditResult> | null;
  if (!result || result.updated !== true || typeof result.local_saved !== 'boolean' ||
    (result.refresh_status === 'queued' ? result.local_saved !== true || !/^[1-9]\d*$/.test(result.sync_job_id || '') : result.refresh_status !== 'unconfirmed' || result.sync_job_id !== null) ||
    !/^\d+$/.test(result.audit_id || '') || !result.updated_at || !Number.isFinite(Date.parse(result.updated_at)) ||
    typeof result.refresh_message !== 'string' || (result.account !== null && (!result.account || result.account.id !== accountID || !sameAgyEmail(result.account.account || '', email)))) {
    throw new APIError(agyEditUnknownMessage, 200, 'ACCOUNT_EDIT_UNCONFIRMED');
  }
  return result as AgyAccountEditResult;
}

const editErrors: Record<string, string> = {
  ACCOUNT_EDIT_RUNNING: 'An edit for this account is already running. Please wait.',
  ACCOUNT_EDIT_CONFLICT: 'This account was changed by another operation. Reload the saved information before editing again.',
  ACCOUNT_EDIT_STALE: 'This account was changed by another operation. Reload the saved information before editing again.',
  ACCOUNT_CHANGED: 'This account was changed by another operation. Reload the saved information before editing again.',
  ACCOUNT_EDIT_NOT_EDITABLE: 'Credentials and proxy cannot be changed in this account’s current state.',
  ACCOUNT_CREDENTIALS_NOT_EDITABLE: 'Credentials and proxy cannot be changed in this account’s current state.',
  ACCOUNT_EDIT_NO_CHANGES: 'No account fields have changed.',
  ACCOUNT_EDIT_UNAVAILABLE: 'The upstream account editor is temporarily unavailable. Please try again later.',
  ACCOUNT_EDIT_LOGIN_FAILED: 'The service could not sign in to the upstream account editor. Please contact an administrator.',
  SYNC_RUNNING: 'An AGY account sync is running. Please try again shortly.',
  ACCOUNT_EDIT_REJECTED: 'The upstream rejected this account edit. Review the fields before trying again.',
  ACCOUNT_EDIT_UNCONFIRMED: agyEditUnknownMessage,
};
export function agyAccountEditErrorMessage(cause: unknown) {
  return cause instanceof APIError && editErrors[cause.code] || errorMessage(cause);
}
export function agyAccountEditProblem(cause: unknown) {
  const knownDefinite = cause instanceof APIError && ['ACCOUNT_EDIT_REJECTED', 'ACCOUNT_EDIT_NOT_EDITABLE', 'ACCOUNT_CREDENTIALS_NOT_EDITABLE', 'ACCOUNT_EDIT_NO_CHANGES', 'ACCOUNT_EDIT_LOGIN_FAILED', 'ACCOUNT_EDIT_UNAVAILABLE', 'SYNC_NOT_CONFIGURED', 'SYNC_RUNNING', 'ACCOUNT_EDIT_RUNNING'].includes(cause.code);
  const uncertain = !knownDefinite && (!(cause instanceof APIError) || cause.status === 0 || cause.status >= 500 || cause.status >= 200 && cause.status < 400 || cause.code === 'ACCOUNT_EDIT_UNCONFIRMED');
  return { uncertain, conflict: cause instanceof APIError && ['ACCOUNT_EDIT_CONFLICT', 'ACCOUNT_EDIT_STALE', 'ACCOUNT_CHANGED'].includes(cause.code), message: uncertain ? agyEditUnknownMessage : agyAccountEditErrorMessage(cause) };
}
