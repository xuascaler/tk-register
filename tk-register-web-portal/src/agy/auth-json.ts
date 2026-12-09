import { APIError } from '../api';
import type { SyncedAccount } from '../accounts/types';
import { parseAgyAuthJSON, sameAgyEmail } from './validation';
import type { AgyProxyCheck } from './types';

export type AgyAuthJSONResult = {
  updated: true; audit_id: string; refresh_status: 'not_requested'; refresh_message: string;
  account: SyncedAccount | null; updated_at: string;
};
export type AgyAuthJSONFlow = {
  flow_id: string; status: 'awaiting_code' | 'ready' | 'exchanging' | 'exchange_failed' | 'updating' | 'updated' | 'unknown' | 'rejected' | 'failed';
  expires_at: string; auth_url?: string; account_email?: string; proxy_check?: AgyProxyCheck; result?: AgyAuthJSONResult;
};
export const agyAuthUnknownMessage = 'The update result could not be confirmed. Do not submit it again. Check the account before continuing.';
export const agyAuthFlowStorageKey = (userID: number, path: string) => `tk-register:agy-auth-json-flow:${userID}:${path}`;

export function agyAuthDocument(raw: string, account: string): string {
  const parsed = parseAgyAuthJSON(raw);
  if (!sameAgyEmail(String(parsed.id_token_email), account)) throw new Error('The Auth JSON email must match the account being updated.');
  // Preserve extension numbers exactly; do not serialize the JS parsed object.
  const value: unknown = JSON.parse(raw);
  return typeof value === 'string' ? value : raw;
}

export function confirmedAgyAuthResult(value: unknown, accountID: string, accountEmail: string): AgyAuthJSONResult {
  const result = value as Partial<AgyAuthJSONResult> | null;
  if (!result || result.updated !== true || result.refresh_status !== 'not_requested' || !/^\d+$/.test(result.audit_id || '') ||
    !result.updated_at || !Number.isFinite(Date.parse(result.updated_at)) ||
    (result.account !== null && (!result.account || result.account.id !== accountID || !sameAgyEmail(result.account.account || '', accountEmail)))) {
    throw new APIError(agyAuthUnknownMessage, 200, 'AUTH_JSON_UPDATE_UNCONFIRMED');
  }
  return result as AgyAuthJSONResult;
}

export function readAgyAuthFlow(value: unknown, accountID: string, accountEmail: string): AgyAuthJSONFlow {
  const flow = value as Partial<AgyAuthJSONFlow> | null;
  if (!flow || !/^[A-Za-z0-9_-]{16,100}$/.test(flow.flow_id || '') || !flow.expires_at || !Number.isFinite(Date.parse(flow.expires_at)) ||
    !['awaiting_code', 'ready', 'exchanging', 'exchange_failed', 'updating', 'updated', 'unknown', 'rejected', 'failed'].includes(flow.status || '')) {
    throw new Error('The saved AGY authorization could not be verified. Start again.');
  }
  if (flow.status === 'awaiting_code') {
    let url: URL;
    try { url = new URL(flow.auth_url || ''); } catch { throw new Error('The Google authorization link could not be verified.'); }
    if (url.protocol !== 'https:' || url.hostname !== 'accounts.google.com' || url.username || url.password) throw new Error('The Google authorization link could not be verified.');
  }
  if (flow.status === 'ready' && (!flow.account_email || !sameAgyEmail(flow.account_email, accountEmail))) throw new Error('The authorized Google email must match the account being updated.');
  if (flow.status === 'updated') flow.result = confirmedAgyAuthResult(flow.result, accountID, accountEmail);
  return flow as AgyAuthJSONFlow;
}

export function readAgyAuthReference(value: string | null, now = Date.now()): { flow_id: string; expires_at: string } | null {
  try {
    const saved = JSON.parse(value || 'null');
    if (!saved || !/^[A-Za-z0-9_-]{16,100}$/.test(saved.flow_id || '') || !Number.isFinite(Date.parse(saved.expires_at)) || Date.parse(saved.expires_at) <= now) return null;
    return { flow_id: saved.flow_id, expires_at: saved.expires_at };
  } catch { return null; }
}
