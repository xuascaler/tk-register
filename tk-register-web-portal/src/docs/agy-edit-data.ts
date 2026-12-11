import type { ErrorDefinition, FieldDefinition } from './data';
import { sampleAGYSubmission } from './agy-data';

export const agyEditEndpoint = {
  title: 'Edit AGY account',
  method: 'POST',
  path: '/vendors/tk-register-0/agy/accounts/edit',
  description: 'Edit selected settings of an owned AGY account and queue background synchronization.',
  scope: 'agy:accounts:edit',
  limit: '100 requests / minute',
  note: 'Omitted settings are preserved. A confirmed edit saves its audit and queues AGY synchronization; the response does not wait for new account data. Existing valid tokens receive this permission without replacing their token value.',
} as const;

export const agyEditFields: FieldDefinition[] = [
  { name: 'username', type: 'string', required: true, description: 'Your TK Register login email: a valid ASCII email address of at most 50 bytes. It must match the token’s owner, including when that user is an administrator.' },
  { name: 'account', type: 'string', required: true, description: 'The submitted AGY account email, not its alias, Return ID, or platform account ID. Maximum 254 UTF-8 bytes after trimming; no internal Unicode whitespace or control characters.' },
  { name: 'plan', type: 'string', description: 'Omit to keep the plan. To change it, send agy/pro, agy/ultra-5x, or agy/ultra-20x. Empty strings and null are invalid.' },
  { name: 'register_time', type: 'string', description: 'Omit to keep the saved registration date. If it is missing, supply the actual date as YYYY-MM-DD, on or before the resulting plan_start_time. Existing registration dates cannot be changed. Empty strings and null are invalid; editing never defaults this field to today.' },
  { name: 'plan_start_time', type: 'string', description: 'Omit to keep the start date. Otherwise send YYYY-MM-DD. Empty strings and null are invalid. Editing does not apply submission date defaults.' },
  { name: 'plan_end_time', type: 'string', description: 'Omit to keep the end date. Otherwise send YYYY-MM-DD, later than the resulting start date. The server validates the combined dates when only one is supplied. Empty strings and null are invalid.' },
  { name: 'remark', type: 'string', description: 'Omit to keep the remark; send an empty string to clear it. Maximum 2,000 characters, without null characters. JSON null is invalid.' },
  { name: 'auth_json', type: 'object | string', description: 'Omit to keep credentials. Otherwise supply the complete AGY authentication object or its encoded JSON string, at most 1 MiB. id_token_email must match account. Nested partial updates, empty values, and null are invalid.' },
  { name: 'proxy_url', type: 'string', description: 'Omit to keep the proxy; send a complete proxy URL to replace it, or an empty string to remove it and connect directly. Never send a masked proxy. JSON null is invalid.' },
];

export const agyEditNotes = {
  unconfirmed: 'If the supplier accepted the edit but local persistence or job confirmation failed, HTTP 200 can return updated: true with refresh_status: unconfirmed and sync_job_id: null. Do not resend the edit automatically. The edit may already be effective; inspect the account and audit, and ask an administrator to check the synchronization task.',
  request: 'Send username, account, and at least one editable setting in one JSON object, at most 3 MiB. Duplicate keys, query parameters, unknown fields, and JSON null are rejected. Account email and registration location are read-only. Do not send revision. No Idempotency-Key is required; the endpoint does not deduplicate writes using that header.',
  local: 'The server merges omitted settings with confirmed local configuration under the AGY account lock. It does not fetch the supplier account to fill missing fields. Changes made directly on the supplier website that TK has not recorded cannot be preserved by this local merge. If a legacy account has no registration date, an edit without register_time returns 400 REGISTRATION_DATE_REQUIRED. Supply its actual date once; later edits can omit it. No registration date is invented from today or the plan dates.',
  credentials: 'Credentials and proxy can be changed before a platform account is assigned, or when the saved status permits editing: banned, offline, or login failed. Plan, dates, and remark remain editable in other states; the supplier validates the final write.',
  permissions: 'The token accesses only its owner’s AGY accounts. New and existing valid tokens have agy:accounts:edit; revoked or expired tokens remain unusable. The server checks token validity again before writing. Callers do not need to fetch a revision.',
  examples: 'Each example edits an existing account once. Omit every setting you want to keep. Replace all placeholders before sending credentials. No new submission is created.',
  confirmed: 'updated: true confirms the supplier edit. refresh_status: queued confirms that a synchronization job was saved with the successful audit in one local transaction. It does not confirm an active account or freshly collected status.',
  sync: 'The independent AGY worker starts no earlier than ten seconds after success and makes up to five observations, normally ten seconds after each completed round. Rate limits can delay collection. The existing five-minute schedule also continues. These jobs read account data and never repeat the edit.',
  plan: 'Account lists, details, and the edit dialog show the latest valid snapshot plan, falling back to the accepted submission plan. Edit audits do not immediately change the displayed plan. Until synchronization completes, the previous plan may still appear.',
  audit: 'Each dispatched edit appends an edit audit. Changed Auth JSON and changed or removed proxy settings also append their encrypted audits; unchanged secrets create no child audits. Previous submissions, audits, account identity, and usage history are retained.',
  retries: 'Do not automatically retry an edit after a timeout, connection loss, or unconfirmed result. The supplier may already have accepted it. A failed synchronization does not undo a successful edit; do not repeat the edit to refresh status. Keep the request and audit identifiers for support.',
};

export const agyEditResponseFields: FieldDefinition[] = [
  { name: 'updated', type: 'boolean', description: 'true when the supplier confirmed the edit; this does not confirm account health.' },
  { name: 'audit_id', type: 'string', description: 'Local edit audit ID. This is not the Return ID or platform account ID.' },
  { name: 'sync_job_id', type: 'string | null', description: 'The saved post-edit synchronization job ID, or null when task creation could not be confirmed. One edit audit creates at most one job.' },
  { name: 'refresh_status', type: 'string', description: 'queued after the task has been saved; unconfirmed if local persistence or task confirmation failed. Neither value means collection has completed.' },
  { name: 'refresh_message', type: 'string', description: 'Human-readable edit and synchronization confirmation. Use structured fields for program logic.' },
  { name: 'updated_at', type: 'string', description: 'Time the edit was confirmed, not the latest account collection time.' },
  { name: 'local_saved', type: 'boolean', description: 'true when the successful audit and synchronization job were committed locally.' },
  { name: 'account', type: 'object | null', description: 'Saved AGY account data, which can contain an older snapshot. Null if saved details could not be read. Credentials are never returned.' },
];

export const agyEditErrors: ErrorDefinition[] = [
  { status: '400', code: 'INVALID_REQUEST / INVALID_PARAMETERS', description: 'Correct invalid or duplicate fields, null values, unsupported plans, dates, credentials, or body size. Supply at least one editable field.' },
  { status: '400', code: 'REGISTRATION_DATE_REQUIRED', description: 'This account has no saved registration date. Supply its actual register_time once through Edit account, then omitted values can be preserved. No supplier write is sent while the date is missing.' },
  { status: '400', code: 'AUTH_JSON_EMAIL_MISMATCH', description: 'The replacement credentials identify a different account. id_token_email must match account.' },
  { status: '400', code: 'ACCOUNT_EDIT_NO_CHANGES', description: 'The supplied settings do not change the saved configuration. No supplier edit or synchronization job is created.' },
  { status: '401', code: 'INVALID_API_TOKEN', description: 'Supply an active personal token. Missing, invalid, revoked, and expired tokens cannot edit accounts.' },
  { status: '403', code: 'INSUFFICIENT_SCOPE', description: 'The token lacks agy:accounts:edit. Existing valid tokens receive this permission through migration.' },
  { status: '404', code: 'ACCOUNT_NOT_FOUND', description: 'No owned AGY account matches the supplied identifiers. Missing and inaccessible accounts share this response.' },
  { status: '405', code: 'METHOD_NOT_ALLOWED', description: 'Use POST for this endpoint.' },
  { status: '409', code: 'ACCOUNT_NOT_ACCEPTED / ACCOUNT_OWNERSHIP_CONFLICT / ACCOUNT_EDIT_UNSUPPORTED', description: 'An accepted account with an unambiguous owned binding is required.' },
  { status: '409', code: 'ACCOUNT_EDIT_RUNNING / AUTH_JSON_UPDATE_RUNNING / SYNC_RUNNING', description: 'Another AGY edit, credential update, or collection is running. Wait for it to finish before sending a new request.' },
  { status: '409', code: 'ACCOUNT_CHANGED', description: 'The account or its effective configuration changed before the supplier write. The stale operation is rejected; review current data before retrying.' },
  { status: '409', code: 'ACCOUNT_EDIT_NOT_EDITABLE / ACCOUNT_CREDENTIALS_NOT_EDITABLE', description: 'The saved account state does not allow the requested credential or proxy change.' },
  { status: '415', code: 'INVALID_CONTENT_TYPE', description: 'Send Content-Type: application/json.' },
  { status: '429', code: 'RATE_LIMITED / SUPPLIER_RATE_LIMITED', description: 'Wait for Retry-After. AGY edit limits are separate from Claude operations.' },
  { status: '502', code: 'ACCOUNT_EDIT_REJECTED', description: 'The supplier explicitly rejected the edit. The previous effective configuration is retained; no success synchronization job is created.' },
  { status: '502', code: 'ACCOUNT_EDIT_LOGIN_FAILED / ACCOUNT_EDIT_UNAVAILABLE', description: 'The supplier editor could not be reached or authenticated before a confirmed write.' },
  { status: '503', code: 'SYNC_NOT_CONFIGURED / UNAVAILABLE', description: 'Supplier website credentials or a required local dependency are unavailable.' },
  { status: '409 / 504', code: 'ACCOUNT_EDIT_UNCONFIRMED', description: '409 means a previous edit is still pending or unconfirmed and blocks another write; 504 means this supplier write could not be confirmed. Do not retry automatically. Inspect the account and audit.' },
];

export const sampleAGYEdit = { username: 'member@example.com', account: 'agy.user@example.com', plan: 'agy/ultra-5x', remark: 'Updated account note' };
const identity = { username: sampleAGYEdit.username, account: sampleAGYEdit.account };
export const agyEditExamples = [
  { title: 'Add a missing registration date', body: { ...identity, register_time: '2026-12-01' } },
  { title: 'Change only the plan', body: { ...identity, plan: 'agy/ultra-5x' } },
  { title: 'Change only the end date', body: { ...identity, plan_end_time: '2027-06-11' } },
  { title: 'Clear the remark', body: { ...identity, remark: '' } },
  { title: 'Replace the proxy', body: { ...identity, proxy_url: 'http://USER:PASSWORD@proxy.example.com:8080' } },
  { title: 'Remove the proxy', body: { ...identity, proxy_url: '' } },
  { title: 'Replace the complete Auth JSON', body: { ...identity, auth_json: { ...sampleAGYSubmission.auth_json, id_token_email: identity.account } } },
];
export const agyEditResponse = {
  success: true,
  data: { updated: true, audit_id: '3001', sync_job_id: '4001', updated_at: '2026-12-11T12:00:00Z', local_saved: true, refresh_status: 'queued', refresh_message: 'Account edited. Synchronization queued.', account: null },
};
