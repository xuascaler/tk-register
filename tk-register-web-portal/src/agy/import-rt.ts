import { agyLocations, validAgyDate, validateAgyProxy } from './validation';
import type { AgyPlan, AgyRTPlanSelection } from './types';

export const agyImportPlans = [{ value: 'auto', label: 'Auto' }, { value: 'agy/pro', label: 'Pro' }, { value: 'agy/ultra', label: 'Ultra' }] as const;
export type AgyImportDraft = { plan: AgyRTPlanSelection; register_location: string; plan_start_time: string; plan_end_time: string; proxy_url: string; remark: string };
export type AgyImportErrors = Partial<Record<keyof AgyImportDraft, string>>;

export function validAgyImportPlan(value: unknown): value is AgyPlan {
  return value === 'agy/pro' || value === 'agy/ultra';
}

export function validateRefreshToken(text: string): string | undefined {
  const token = text.trim();
  if (!token) return 'Enter a refresh token.';
  if (/\s/.test(token)) return 'One refresh token at a time. Multiline input is not supported.';
  if (token.length > 8192 || token.includes('\0')) return 'Enter a valid refresh token.';
}

export function agyImportDates(now = new Date()) {
  const parts = new Intl.DateTimeFormat('en-US', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' }).formatToParts(now);
  const part = (name: string) => Number(parts.find(item => item.type === name)?.value);
  const year = part('year'), month = part('month'), day = part('day');
  const end = new Date(Date.UTC(year, month - 1 + 6, 1));
  const lastDay = new Date(Date.UTC(end.getUTCFullYear(), end.getUTCMonth() + 1, 0)).getUTCDate();
  end.setUTCDate(Math.min(day, lastDay));
  return { plan_start_time: `${year}-${String(month).padStart(2, '0')}-${String(day).padStart(2, '0')}`, plan_end_time: end.toISOString().slice(0, 10) };
}

export function emptyAgyImportDraft(now = new Date()): AgyImportDraft {
  return { plan: 'auto', register_location: 'US', ...agyImportDates(now), proxy_url: '', remark: '' };
}

export function validateAgyImportDraft(draft: AgyImportDraft): AgyImportErrors {
  const errors: AgyImportErrors = {};
  if (!agyImportPlans.some(option => option.value === draft.plan)) errors.plan = 'Choose Auto, Pro, or Ultra.';
  if (!agyLocations.some(location => location.value === draft.register_location)) errors.register_location = 'Choose a registration location.';
  for (const key of ['plan_start_time', 'plan_end_time'] as const) if (!validAgyDate(draft[key])) errors[key] = 'Choose a valid date.';
  if (validAgyDate(draft.plan_start_time) && validAgyDate(draft.plan_end_time) && draft.plan_end_time <= draft.plan_start_time) errors.plan_end_time = 'Plan end date must be after the plan start date.';
  const proxyError = validateAgyProxy(draft.proxy_url); if (proxyError) errors.proxy_url = proxyError;
  if (draft.remark.length > 2000) errors.remark = 'Remark must be 2,000 characters or fewer.';
  return errors;
}

export function agyImportParameters(draft: AgyImportDraft, accountEmail: string): Record<string, unknown> {
  const parameters: Record<string, unknown> = { account: accountEmail.trim(), register_location: draft.register_location, plan_start_time: draft.plan_start_time, plan_end_time: draft.plan_end_time };
  if (draft.proxy_url.trim()) parameters.proxy_url = draft.proxy_url.trim();
  if (draft.remark.trim()) parameters.remark = draft.remark.trim();
  return parameters;
}
