import { AuthFieldError } from '../submissions/validation';
import { agyPlanDates } from './plan-dates';
import type { AgyPlan } from './types';

export const AGY_AUTH_LIMIT = 1024 * 1024;
export const agyPlans = [
  { value: 'agy/pro', label: 'Pro' },
  { value: 'agy/ultra-5x', label: 'Ultra 5x' },
  { value: 'agy/ultra-20x', label: 'Ultra 20x' },
] satisfies { value: AgyPlan; label: string }[];
const countries: Record<string, string> = {
  US: 'United States', VN: 'Vietnam', SG: 'Singapore', GB: 'United Kingdom', MY: 'Malaysia', DE: 'Germany', ID: 'Indonesia', HK: 'Hong Kong', ZA: 'South Africa', PH: 'Philippines', CA: 'Canada', KR: 'South Korea', FR: 'France', JP: 'Japan', TW: 'Taiwan', PT: 'Portugal', AU: 'Australia', IT: 'Italy', NL: 'Netherlands', BR: 'Brazil', NZ: 'New Zealand', PK: 'Pakistan', IN: 'India', ES: 'Spain', DK: 'Denmark', NP: 'Nepal', IL: 'Israel', EG: 'Egypt', FI: 'Finland', AE: 'United Arab Emirates', PE: 'Peru', KH: 'Cambodia', KE: 'Kenya', GE: 'Georgia', TH: 'Thailand', MX: 'Mexico', LT: 'Lithuania', IE: 'Ireland', NG: 'Nigeria',
};
export const agyLocations = Object.entries(countries).map(([value, label]) => ({ value, label }));
export type AgyDraft = { account: string; plan: string; register_location: string; register_time: string; plan_start_time: string; plan_end_time: string; proxy_url: string; remark: string; auth_json: string };
export type AgyErrors = Partial<Record<keyof AgyDraft, string | AuthFieldError>>;
export function emptyAgyDraft(now = new Date()): AgyDraft {
  return { account: '', plan: '', register_location: '', ...agyPlanDates(now), proxy_url: '', remark: '', auth_json: '' };
}
function object(value: unknown): value is Record<string, unknown> { return !!value && typeof value === 'object' && !Array.isArray(value); }
export function sameAgyEmail(a: string, b: string) { return a.trim().toLowerCase() === b.trim().toLowerCase(); }
export function validAgyEmail(value: string) { return value.length <= 254 && /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value.trim()) && !/[\u0000-\u001f\u007f]/.test(value); }
export function validAgyDate(value: string) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
  const date = new Date(`${value}T00:00:00Z`);
  return Number.isFinite(date.valueOf()) && date.toISOString().slice(0, 10) === value;
}
export function validateAgyProxy(value: string) {
  if (!value.trim()) return '';
  try {
    const url = new URL(value.trim());
    if (!['http:', 'https:', 'socks5:', 'socks5h:'].includes(url.protocol) || !url.hostname || url.hash) throw new Error();
    return '';
  } catch { return 'Enter a valid HTTP, HTTPS or SOCKS5 proxy URL.'; }
}
export function parseAgyAuthJSON(text: string): Record<string, unknown> {
  if (new TextEncoder().encode(text).length > AGY_AUTH_LIMIT) throw new Error('Auth JSON must be 1 MiB or smaller.');
  let value: unknown;
  try { value = JSON.parse(text); if (typeof value === 'string') value = JSON.parse(value); }
  catch { throw new Error('Enter a valid JSON object or upload a JSON file.'); }
  if (!object(value)) throw new Error('Auth JSON must contain an object.');
  if (typeof value.auth_method !== 'string' || !value.auth_method.trim()) throw new AuthFieldError('{{field}} must be a non-empty string.', { field: 'auth_method' });
  if (typeof value.id_token_email !== 'string' || !validAgyEmail(value.id_token_email)) throw new AuthFieldError('{{field}} must contain a valid account email.', { field: 'id_token_email' });
  if (!object(value.token)) throw new AuthFieldError('{{field}} must contain an object.', { field: 'token' });
  for (const key of ['access_token', 'refresh_token']) if (typeof value.token[key] !== 'string' || !(value.token[key] as string).trim()) throw new AuthFieldError('{{field}} must be a non-empty string.', { field: `token.${key}` });
  const expiry = value.token.expiry;
  if (typeof expiry !== 'string' || !/^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(expiry) || !validAgyDate(expiry.slice(0, 10)) || !Number.isFinite(Date.parse(expiry))) throw new AuthFieldError('{{field}} must be an RFC 3339 timestamp, including its timezone.', { field: 'token.expiry' });
  return value;
}
export function validateAgyDraft(draft: AgyDraft, mode: 'authorize' | 'upload'): AgyErrors {
  const errors: AgyErrors = {};
  if (!agyPlans.some(plan => plan.value === draft.plan)) errors.plan = 'Choose Pro, Ultra 5x, or Ultra 20x.';
  if (!agyLocations.some(location => location.value === draft.register_location)) errors.register_location = 'Choose a registration location.';
  for (const key of ['register_time', 'plan_start_time', 'plan_end_time'] as const) if (!validAgyDate(draft[key])) errors[key] = 'Choose a valid date.';
  if (validAgyDate(draft.register_time) && validAgyDate(draft.plan_start_time) && draft.register_time > draft.plan_start_time) errors.register_time = 'Registration date must be on or before the plan start date.';
  if (validAgyDate(draft.plan_start_time) && validAgyDate(draft.plan_end_time) && draft.plan_end_time <= draft.plan_start_time) errors.plan_end_time = 'Plan end date must be after the plan start date.';
  if ((mode === 'upload' || draft.account.trim()) && !validAgyEmail(draft.account)) errors.account = 'Enter a valid account email.';
  const proxyError = validateAgyProxy(draft.proxy_url); if (proxyError) errors.proxy_url = proxyError;
  if (draft.remark.length > 2000) errors.remark = 'Remark must be 2,000 characters or fewer.';
  if (mode === 'upload') {
    try {
      const auth = parseAgyAuthJSON(draft.auth_json);
      if (!sameAgyEmail(draft.account, String(auth.id_token_email))) errors.account = 'Account email must match id_token_email in Auth JSON.';
    } catch (cause) { errors.auth_json = cause instanceof AuthFieldError ? cause : cause instanceof Error ? cause.message : 'Check the Auth JSON.'; }
  }
  return errors;
}
export function agyParameters(draft: AgyDraft, mode: 'authorize' | 'upload', authorizedEmail?: string) {
  const parameters: Record<string, unknown> = { account: (authorizedEmail ?? draft.account).trim(), plan: draft.plan, register_location: draft.register_location, register_time: draft.register_time, plan_start_time: draft.plan_start_time, plan_end_time: draft.plan_end_time };
  if (draft.proxy_url.trim()) parameters.proxy_url = draft.proxy_url.trim();
  if (draft.remark.trim()) parameters.remark = draft.remark.trim();
  if (mode === 'upload') {
    parseAgyAuthJSON(draft.auth_json);
    // Keep the original object text: serializing the parsed object could round
    // large integers in extension fields that belong to the upstream provider.
    const value: unknown = JSON.parse(draft.auth_json);
    parameters.auth_json = typeof value === 'string' ? value : draft.auth_json;
  }
  return parameters;
}
