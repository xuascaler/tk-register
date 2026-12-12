import type { ErrorDefinition, FieldDefinition } from './data';
import { sampleAGYSubmission } from './agy-data';

export const agyAuthJSONUpdateEndpoint = {
  title: 'Update AGY Auth JSON',
  method: 'POST',
  path: '/vendors/tk-register-0/agy/accounts/auth-json',
  description: 'Replace an owned AGY account’s Google authentication data.',
  scope: 'agy:auth-json:update',
  limit: '100 requests / minute',
  note: 'Updates an existing accepted AGY account. It preserves the supplier’s current registration date, plan, plan dates, registration location, notes, and proxy. If the registration date is missing, first add the actual date through Edit account. A successful update creates a background synchronization task without creating a new submission. The response returns only the update result. A confirmed credential update does not guarantee that the account is active.',
} as const;

export const agyAuthJSONUpdateFields: FieldDefinition[] = [
  { name: 'username', type: 'string', required: true, description: 'Your TK Register login email: a valid ASCII email address of at most 50 bytes. It must match the token’s owner, including when that user is an administrator.' },
  { name: 'account', type: 'string', required: true, description: 'The submitted AGY account email, not its alias, Return ID, or platform account ID. Maximum 254 UTF-8 bytes after trimming; no internal Unicode whitespace or control characters.' },
  { name: 'auth_json', type: 'object | string', required: true, description: 'The complete replacement AGY authentication object, or a string containing its JSON. Maximum 1 MiB. id_token_email must match account after normalization. Partial updates are not supported; additional authentication fields are preserved.' },
];

export const agyAuthJSONUpdateResponseFields: FieldDefinition[] = [
  { name: 'updated', type: 'boolean', required: true, description: 'true confirms that the supplier accepted the replacement credentials. Account status and usage are collected separately in the background.' },
];

export const agyAuthJSONUpdateErrors: ErrorDefinition[] = [
  { status: '400', code: 'INVALID_REQUEST / INVALID_PARAMETERS', description: 'Send only username, account, and a complete valid AGY auth_json, each once, with no query parameters. The request body must fit within 3 MiB and auth_json within 1 MiB. Check auth_method, id_token_email, and token.access_token, token.refresh_token, and token.expiry.' },
  { status: '400', code: 'REGISTRATION_DATE_REQUIRED', description: 'The supplier account has no registration date. Add the actual register_time through Edit account before updating Auth JSON. Do not add register_time to this credential-update request.' },
  { status: '400', code: 'AUTH_JSON_EMAIL_MISMATCH', description: 'auth_json.id_token_email does not match account after normalization. Supply Google credentials for the requested AGY account.' },
  { status: '401', code: 'INVALID_API_TOKEN', description: 'The token is missing, invalid, revoked, or expired, or the user cannot authenticate. Supply an active personal token.' },
  { status: '403', code: 'INSUFFICIENT_SCOPE', description: 'The token is valid but lacks agy:auth-json:update. Check its permissions before retrying.' },
  { status: '404', code: 'ACCOUNT_NOT_FOUND / AUTH_JSON_ACCOUNT_NOT_FOUND', description: 'No owned local account matches, the username is not the token owner, or the supplier has no exact match for this account.' },
  { status: '405', code: 'METHOD_NOT_ALLOWED', description: 'Use POST for this endpoint.' },
  { status: '409', code: 'ACCOUNT_NOT_ACCEPTED / AUTH_JSON_UNSUPPORTED', description: 'The account has no accepted submission, or its vendor or plan does not support this operation.' },
  { status: '409', code: 'ACCOUNT_OWNERSHIP_CONFLICT / AUTH_JSON_ACCOUNT_AMBIGUOUS', description: 'Account ownership or supplier identity is ambiguous. An administrator must resolve it before credentials can be changed.' },
  { status: '409', code: 'AUTH_JSON_UPDATE_RUNNING / SYNC_RUNNING', description: 'Another update or collection is running. Wait for it to finish before starting a new request.' },
  { status: '409', code: 'AUTH_JSON_NOT_EDITABLE / ACCOUNT_CHANGED', description: 'The supplier does not allow editing in the current state, or the local account changed during the operation. Check the account before trying again.' },
  { status: '415', code: 'INVALID_CONTENT_TYPE', description: 'Send Content-Type: application/json.' },
  { status: '429', code: 'RATE_LIMITED', description: 'The per-user limit of 100 AGY Auth JSON updates per minute has been reached. This limit is separate from Claude updates and all submissions. Wait for Retry-After.' },
  { status: '429', code: 'SUPPLIER_RATE_LIMITED', description: 'A supplier cooldown or another login in progress prevented the write from starting. Wait for Retry-After. retry_stage identifies login, accounts, or login_lock.' },
  { status: '502', code: 'AUTH_JSON_UPDATE_REJECTED', description: 'The supplier explicitly rejected the replacement credentials. The error response does not include its credential-bearing body.' },
  { status: '502', code: 'AUTH_JSON_LOGIN_FAILED / AUTH_JSON_UNAVAILABLE', description: 'Supplier login, connection, or response processing failed. No update was confirmed. Contact an administrator if the issue persists.' },
  { status: '503', code: 'SYNC_NOT_CONFIGURED / UNAVAILABLE', description: 'Supplier website login has not been configured, or a required local service is unavailable.' },
  { status: '503 / 504', code: 'AUTH_JSON_UPDATE_UNCONFIRMED', description: 'The supplier write or its local audit and synchronization task could not be confirmed. The credentials may already have changed. Contact an administrator with X-Request-ID before another update; do not retry automatically.' },
];

export const sampleAGYAuthJSONUpdate = {
  username: 'member@example.com',
  account: sampleAGYSubmission.account,
  auth_json: sampleAGYSubmission.auth_json,
};
