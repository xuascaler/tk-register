import { agyLocations, agyPlans, validAgyDate, validateAgyProxy } from './validation';
import type { AgyPlan, AgyRTPlanSelection } from './types';
import { agyPlanDates } from './plan-dates';
export { agyPlanDates as agyImportDates } from './plan-dates';

export const agyImportPlans = [{ value: 'auto', label: 'Auto' }, ...agyPlans] as const;
export type AgyImportDraft = { plan: AgyRTPlanSelection; register_location: string; register_time: string; plan_start_time: string; plan_end_time: string; proxy_url: string; remark: string };
export type AgyImportErrors = Partial<Record<keyof AgyImportDraft, string>>;

export function validAgyImportPlan(value: unknown): value is AgyPlan {
  return agyPlans.some(plan => plan.value === value);
}

export function validateRefreshToken(text: string): string | undefined {
  const token = text.trim();
  if (!token) return 'Enter a refresh token.';
  if (/\s/.test(token)) return 'One refresh token at a time. Multiline input is not supported.';
  if (token.length > 8192 || token.includes('\0')) return 'Enter a valid refresh token.';
}

export function emptyAgyImportDraft(now = new Date()): AgyImportDraft {
  return { plan: 'auto', register_location: 'US', ...agyPlanDates(now), proxy_url: '', remark: '' };
}

export function validateAgyImportDraft(draft: AgyImportDraft): AgyImportErrors {
  const errors: AgyImportErrors = {};
  if (!agyImportPlans.some(option => option.value === draft.plan)) errors.plan = 'Choose Auto, Pro, Ultra 5x, or Ultra 20x.';
  if (!agyLocations.some(location => location.value === draft.register_location)) errors.register_location = 'Choose a registration location.';
  for (const key of ['register_time', 'plan_start_time', 'plan_end_time'] as const) if (!validAgyDate(draft[key])) errors[key] = 'Choose a valid date.';
  if (validAgyDate(draft.register_time) && validAgyDate(draft.plan_start_time) && draft.register_time > draft.plan_start_time) errors.register_time = 'Registration date must be on or before the plan start date.';
  if (validAgyDate(draft.plan_start_time) && validAgyDate(draft.plan_end_time) && draft.plan_end_time <= draft.plan_start_time) errors.plan_end_time = 'Plan end date must be after the plan start date.';
  const proxyError = validateAgyProxy(draft.proxy_url); if (proxyError) errors.proxy_url = proxyError;
  if (draft.remark.length > 2000) errors.remark = 'Remark must be 2,000 characters or fewer.';
  return errors;
}

export function agyImportParameters(draft: AgyImportDraft, accountEmail: string): Record<string, unknown> {
  const parameters: Record<string, unknown> = { account: accountEmail.trim(), register_location: draft.register_location, register_time: draft.register_time, plan_start_time: draft.plan_start_time, plan_end_time: draft.plan_end_time };
  if (draft.proxy_url.trim()) parameters.proxy_url = draft.proxy_url.trim();
  if (draft.remark.trim()) parameters.remark = draft.remark.trim();
  return parameters;
}
