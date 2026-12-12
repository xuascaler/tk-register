import { APIError } from '../api';
import { parseAgyAuthJSON, sameAgyEmail, validateAgyProxy } from './validation';
import type { AgyProxyCheck } from './types';

export type AgyAuthJSONResult = { updated: true };
export type AgyAuthProxyMode = 'saved' | 'custom' | 'direct';
export type AgyAuthSavedProxy = { has_proxy: boolean; proxy_url_masked: string };
export type AgyAuthProxyInput = { proxy_mode: AgyAuthProxyMode; proxy_url?: string };

export function readAgyAuthSavedProxy(value: unknown): AgyAuthSavedProxy {
  const proxy = value as Partial<AgyAuthSavedProxy> | null;
  if (!proxy || typeof proxy.has_proxy !== 'boolean' || typeof proxy.proxy_url_masked !== 'string' ||
    (proxy.has_proxy && !proxy.proxy_url_masked) || (!proxy.has_proxy && proxy.proxy_url_masked !== '')) {
    throw new Error('The account’s saved proxy could not be loaded. Try again or explicitly choose another connection.');
  }
  return { has_proxy: proxy.has_proxy, proxy_url_masked: proxy.proxy_url_masked };
}

export function agyAuthProxyInput(mode: AgyAuthProxyMode, proxyURL: string): AgyAuthProxyInput {
  if (mode !== 'saved' && mode !== 'custom' && mode !== 'direct') throw new Error('Choose a valid connection for this update.');
  if (mode !== 'custom') return { proxy_mode: mode };
  const proxy = proxyURL.trim();
  if (!proxy || proxy.includes('••') || proxy.includes('****')) throw new Error('Enter the complete temporary proxy URL.');
  const problem = validateAgyProxy(proxy);
  if (problem) throw new Error(problem);
  return { proxy_mode: mode, proxy_url: proxy };
}

// Independent credential-update input: no submission or plan selection state.
export function agyRTAuthInput(refreshToken: string, mode: AgyAuthProxyMode, proxyURL: string) {
  const token = refreshToken.trim();
  if (!token || new TextEncoder().encode(token).length > 8192 || /\s|\u0000/u.test(token)) throw new Error('Provide one refresh token per request.');
  return { refresh_token: token, ...agyAuthProxyInput(mode, proxyURL) };
}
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

export function confirmedAgyAuthResult(value: unknown): AgyAuthJSONResult {
  const result = value as Partial<AgyAuthJSONResult> | null;
  if (!result || result.updated !== true) {
    throw new APIError(agyAuthUnknownMessage, 200, 'AUTH_JSON_UPDATE_UNCONFIRMED');
  }
  return { updated: true };
}

export function readAgyAuthFlow(value: unknown, _accountID: string, accountEmail: string): AgyAuthJSONFlow {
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
  if (flow.status === 'updated') flow.result = confirmedAgyAuthResult(flow.result);
  return flow as AgyAuthJSONFlow;
}

export function readAgyAuthReference(value: string | null, now = Date.now()): { flow_id: string; expires_at: string } | null {
  try {
    const saved = JSON.parse(value || 'null');
    if (!saved || !/^[A-Za-z0-9_-]{16,100}$/.test(saved.flow_id || '') || !Number.isFinite(Date.parse(saved.expires_at)) || Date.parse(saved.expires_at) <= now) return null;
    return { flow_id: saved.flow_id, expires_at: saved.expires_at };
  } catch { return null; }
}
