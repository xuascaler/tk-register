import { APIError, request } from '../api';
import type { AgyFlow, AgyFlowSubmissionRequest, AgyRTFlow, AgyRTImportRequest, AgySubmissionDetail, AgyVendor } from './types';
import { validAgyEmail } from './validation';
import { validAgyImportPlan } from './import-rt';

export async function importAgyRefreshToken(body: AgyRTImportRequest, signal?: AbortSignal): Promise<AgyRTFlow> {
  const flow = await request<AgyRTFlow>('/agy/credential-flows/import-rt', { method: 'POST', body, signal });
  confirmedAgyFlow(flow, true);
  if (!validAgyEmail(flow.account_email || '')) throw new Error('The authorization provider did not return a complete account. Start a new authorization.');
  if (!validAgyImportPlan(flow.plan)) throw new Error('A supported AGY plan could not be detected. Validate the refresh token again.');
  if (body.plan && body.plan !== 'auto' && flow.plan !== body.plan) throw new Error('The verified plan does not match your selection. Validate the refresh token again.');
  return { flow_id: flow.flow_id, status: 'ready', expires_at: flow.expires_at, account_email: flow.account_email, plan: flow.plan, ...(flow.proxy_check ? { proxy_check: flow.proxy_check } : {}) };
}

export async function submitAgyCredentialFlow(body: AgyFlowSubmissionRequest, signal?: AbortSignal): Promise<AgySubmissionDetail> {
  return confirmedAgySubmission(await request<AgySubmissionDetail>('/agy/submissions', { method: 'POST', body, signal }));
}

export async function loadAgyVendors(signal: AbortSignal): Promise<AgyVendor[]> {
  const result = await request<{ vendors: AgyVendor[] }>('/agy/vendors', { signal });
  if (!Array.isArray(result?.vendors) || result.vendors.some(v => !v || typeof v.id !== 'string' || typeof v.name !== 'string' || typeof v.enabled !== 'boolean' || typeof v.configured !== 'boolean')) throw new Error('AGY platform settings could not be loaded.');
  return result.vendors;
}
export function confirmedAgyFlow(value: AgyFlow, ready = false): AgyFlow {
  if (!value || typeof value.flow_id !== 'string' || !value.flow_id || !Number.isFinite(Date.parse(value.expires_at)) || !['awaiting_code', 'ready'].includes(value.status)) throw new Error('The authorization result could not be confirmed. Start a new authorization.');
  if (ready && (value.status !== 'ready' || typeof value.account_email !== 'string' || !value.account_email)) throw new Error('The authorization provider did not return a complete account. Start a new authorization.');
  if (!ready) {
    let validURL = false;
    try { const url = new URL(value.auth_url || ''); validURL = url.protocol === 'https:' && !url.username && !url.password; } catch { /* Invalid link is never rendered. */ }
    if (!validURL) throw new Error('The authorization provider did not return a valid link.');
  }
  return value;
}
export function confirmedAgySubmission(value: AgySubmissionDetail): AgySubmissionDetail {
  if (!value?.submission || typeof value.submission.id !== 'string' || !value.submission.id || !['accepted', 'running', 'failed', 'unknown'].includes(value.submission.status)) throw new APIError('The submission result could not be confirmed.', 200, 'AGY_SUBMISSION_UNCONFIRMED');
  if (value.submission.status === 'accepted' && (typeof value.submission.remote_id !== 'string' || !value.submission.remote_id.trim() || typeof value.submission.remote_alias !== 'string' || !value.submission.remote_alias.trim())) throw new APIError('The upstream accepted the request, but its account details are incomplete. Check Submission history before making another attempt.', 200, 'AGY_SUBMISSION_UNCONFIRMED');
  return value;
}
export function uncertainAgySubmission(cause: unknown) { return !(cause instanceof APIError) || cause.status === 0 || cause.status >= 500 || cause.status >= 200 && cause.status < 400 || cause.status === 409 && ['AGY_RESULT_UNCONFIRMED', 'AGY_FLOW_ALREADY_SUBMITTED', 'ACCOUNT_ALREADY_SUBMITTED'].includes(cause.code); }
