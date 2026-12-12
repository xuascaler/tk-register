import type { FieldDefinition } from './data';

export const agyDailyUsageEndpoint = {
  title: 'Read AGY daily usage', method: 'POST', path: '/vendors/tk-register-0/agy/accounts/daily-usage',
  description: 'Read saved daily bills for up to 100 of your AGY accounts on one date.',
  scope: 'accounts:read', limit: '60 requests / minute',
  note: 'Reads one unadjusted AGY bill dataset. Per-model costs follow the independent AGY API setting and are disabled by default. This request reads local data only; it does not contact the supplier or start collection. AGY daily bills are scheduled at 03:30 Asia/Shanghai.',
} as const;

export const agyDailyUsageFields: FieldDefinition[] = [
  { name: 'username', type: 'string', required: true, description: 'Your TK Register login email: a valid ASCII email address of at most 50 bytes. It must match the token’s owner, including when that user is an administrator.' },
  { name: 'accounts', type: 'string[]', required: true, description: 'One to 100 submitted AGY account emails, before deduplication. Maximum 254 UTF-8 bytes per email after trimming; no internal whitespace or control characters. Identifiers are matched case-insensitively, preserving the first occurrence of duplicates. Do not send aliases, Return IDs, or platform account IDs.' },
  { name: 'date', type: 'string', required: true, description: 'One complete calendar date in YYYY-MM-DD format, interpreted in Asia/Shanghai (Beijing time). Yesterday and earlier dates are accepted; today and future dates are rejected.' },
];

export const agyDailyUsageResponseFields: FieldDefinition[] = [
  { name: 'username', type: 'string', description: 'The normalized TK Register email of the token owner.' },
  { name: 'date', type: 'string', description: 'The requested billing date in YYYY-MM-DD format.' },
  { name: 'timezone', type: 'string', description: 'Asia/Shanghai. The response covers one Beijing calendar day.' },
  { name: 'exchange_rate_cny_per_usd', type: 'string', description: 'The system exchange rate used for this response, in CNY per USD; for example "7.2". Decimal string, not a JSON number.' },
  { name: 'model_costs_enabled', type: 'boolean', description: 'Whether per-model AGY costs are included. Controlled by agy_api_user_overview_model_costs_enabled; false by default, independent of website and Claude settings.' },
  { name: 'summary', type: 'object', description: 'Availability counts and the sum of the available daily bills. Unavailable accounts are not treated as zero.' },
  { name: 'accounts', type: 'object[]', description: 'One result per unique normalized requested account, in first occurrence order. Missing and inaccessible accounts both use status not_found.' },
  { name: 'model_totals', type: 'object[]', description: 'Costs grouped by model across available AGY bills. Present only when model_costs_enabled is true; empty when no bill is available.' },
];

export const agyDailyUsageAccountFields: FieldDefinition[] = [
  { name: 'account', type: 'string', description: 'The normalized requested AGY account email.' },
  { name: 'status', type: 'string', description: 'ok for a saved bill, no_data for an owned account without a bill, or not_found for a missing or inaccessible account.' },
  { name: 'cost_cny', type: 'string | null', description: 'Daily CNY cost with eight decimal places. An available zero is "0.00000000"; no_data and not_found use null.' },
  { name: 'cost_usd', type: 'string | null', description: 'Daily USD cost with two decimal places. An available zero is "0.00"; no_data and not_found use null.' },
  { name: 'models', type: 'object[]', description: 'Present only when model_costs_enabled is true. Contains saved per-model costs; empty for no_data, not_found, or a collected day with no bill lines.' },
];

export const agyDailyUsageNotes = {
  ownership: 'The API reads only AGY accounts submitted by the token owner. Website member visibility and administrator privileges do not expand this API scope. Existing valid accounts:read tokens work without regeneration.',
  schedule: 'The independent AGY worker collects the previous Beijing day at 03:30. Missing days are not zero-cost days. Earlier bills appear only after they have been collected or backfilled; selecting a date does not start a download.',
  examples: 'Replace username with your TK Register email and accounts with your submitted AGY emails. Choose yesterday or an earlier Beijing date. This POST only reads saved bills and never submits an account or downloads a new bill.',
  models: 'AGY uses one unadjusted supplier bill dataset for all users. The independent agy_api_user_overview_model_costs_enabled setting is false by default. When disabled, model_costs_enabled is false and models and model_totals are omitted; account and summary amounts remain available. Website model-detail settings, Claude settings and Fable adjustments do not apply.',
  amounts: 'Bill cost_cny is already in CNY yuan, with eight decimal places. Do not divide it by one million. cost_usd has two decimal places and uses the returned exchange rate. Use decimal arithmetic for amounts.',
  missing: 'A collected empty day returns ok and zero amounts; models is [] only when model details are enabled. An uncollected or unresolved bill returns no_data with null amounts. A missing or inaccessible account returns not_found. Neither result starts collection.',
  limits: '60 AGY daily-usage requests per minute per user, separate from Claude daily usage, account lookups, and submissions. Requests using different tokens for the same user share this AGY limit.',
};

export const sampleAGYDailyUsage = {
  username: 'member@example.com', accounts: ['agy.user@example.com', 'zero@example.com', 'waiting@example.com', 'missing@example.com'], date: '2026-12-11',
};

export function agyDailyUsageResponse(rate: number, modelCostsEnabled = false) {
  const costUSD = (72 / rate).toFixed(2), firstUSD = (18 / rate).toFixed(2);
  const models = [
    { model: 'gemini-example', cost_cny: '18.00000000', cost_usd: firstUSD },
    { model: 'claude-example', cost_cny: '54.00000000', cost_usd: ((Math.round(Number(costUSD) * 100) - Math.round(Number(firstUSD) * 100)) / 100).toFixed(2) },
  ];
  return { success: true, data: {
    username: sampleAGYDailyUsage.username, date: sampleAGYDailyUsage.date, timezone: 'Asia/Shanghai', exchange_rate_cny_per_usd: String(rate), model_costs_enabled: modelCostsEnabled,
    summary: { status: 'partial', requested_accounts: 4, available_accounts: 2, no_data_accounts: 1, not_found_accounts: 1, cost_cny: '72.00000000', cost_usd: costUSD },
    accounts: [
      { account: sampleAGYDailyUsage.accounts[0], status: 'ok', cost_cny: '72.00000000', cost_usd: costUSD, ...(modelCostsEnabled ? { models } : {}) },
      { account: sampleAGYDailyUsage.accounts[1], status: 'ok', cost_cny: '0.00000000', cost_usd: '0.00', ...(modelCostsEnabled ? { models: [] } : {}) },
      { account: sampleAGYDailyUsage.accounts[2], status: 'no_data', cost_cny: null, cost_usd: null, ...(modelCostsEnabled ? { models: [] } : {}) },
      { account: sampleAGYDailyUsage.accounts[3], status: 'not_found', cost_cny: null, cost_usd: null, ...(modelCostsEnabled ? { models: [] } : {}) },
    ], ...(modelCostsEnabled ? { model_totals: models } : {}),
  } };
}
