import type { ErrorDefinition, FieldDefinition } from './data';

export const agySubmitEndpoint = {
  title: 'Submit an AGY account',
  method: 'POST',
  path: '/vendors/tk-register-0/agy/accounts',
  description: 'Submit an AGY account using existing Google authentication data and save its submission result.',
  scope: 'agy:submit',
  limit: '100 requests / minute',
  note: 'The account belongs to the TK user identified by the Bearer token. Older tokens may lack agy:submit; rotate the token in Account settings if needed, then update every integration using the old token. Send one JSON object, at most 3 MiB, with no query parameters. Idempotency-Key is ignored: TK creates its own request key and does not replay responses for a client-supplied key. HTTP 200 can contain accepted, failed, or unknown; always inspect data.submission.status.',
} as const;

export const agySubmissionFields: FieldDefinition[] = [
  { name: 'plan', type: 'string', required: true, description: 'agy/pro, agy/ultra-5x, or agy/ultra-20x. The vendor must authorize the selected AGY plan. Legacy agy/ultra is not accepted for new submissions.' },
  { name: 'account', type: 'string', required: true, description: 'The Google account email, at most 254 UTF-8 bytes. TK trims and lowercases it; it must match auth_json.id_token_email after normalization. This is not the TK login email.' },
  { name: 'auth_json', type: 'object | string', required: true, description: 'The complete AGY authentication object, or a string containing its JSON. Maximum 1 MiB. The required fields are listed below; additional authentication fields are preserved.' },
  { name: 'register_location', type: 'string', required: true, description: 'Supported country code: US, VN, SG, GB, MY, DE, ID, HK, ZA, PH, CA, KR, FR, JP, TW, PT, AU, IT, NL, BR, NZ, PK, IN, ES, DK, NP, IL, EG, FI, AE, PE, KH, KE, GE, TH, MX, LT, IE, or NG.' },
  { name: 'register_time', type: 'string', required: true, description: 'Registration date in YYYY-MM-DD format, on or before plan_start_time. Required for every submission; API callers must supply it explicitly. Web forms default to today in Asia/Shanghai.' },
  { name: 'plan_start_time', type: 'string', required: true, description: 'AGY plan start date in YYYY-MM-DD format, on or after register_time and strictly before plan_end_time.' },
  { name: 'plan_end_time', type: 'string', required: true, description: 'AGY plan end date in YYYY-MM-DD format, strictly after plan_start_time.' },
];

export const agyOptionalSubmissionFields: FieldDefinition[] = [
  { name: 'proxy_url', type: 'string', description: 'Optional top-level proxy URL, at most 4,096 UTF-8 bytes. Supports http://, https://, socks5://, and socks5h:// with a host; no query, fragment, or path other than /. Omit it or send an empty string to connect directly.' },
  { name: 'remark', type: 'string', description: 'Optional AGY account notes, at most 2,000 UTF-8 bytes.' },
];

export const agyAuthenticationFields: FieldDefinition[] = [
  { name: 'auth_method', type: 'string', required: true, description: 'The nonempty authentication method from your AGY credentials, at most 64 UTF-8 bytes without control characters. TK does not impose an enum.' },
  { name: 'id_token_email', type: 'string', required: true, description: 'A valid Google account email, at most 254 UTF-8 bytes without whitespace. It must match the top-level account after normalization.' },
  { name: 'token', type: 'object', required: true, description: 'The nested AGY token object containing access_token, refresh_token, and expiry.' },
  { name: 'token.access_token', type: 'string', required: true, description: 'A nonempty Google access token, at most 65,536 UTF-8 bytes without whitespace or control characters.' },
  { name: 'token.refresh_token', type: 'string', required: true, description: 'A nonempty Google refresh token, at most 65,536 UTF-8 bytes without whitespace or control characters.' },
  { name: 'token.expiry', type: 'string', required: true, description: 'Token expiration in RFC3339 format with a timezone, for example 2027-01-01T10:00:00Z. Maximum 80 UTF-8 bytes.' },
];

export const agySubmissionResponseFields: FieldDefinition[] = [
  { name: 'success', type: 'boolean', description: 'True for the HTTP 200 result envelope, including failed or unknown submissions. It does not mean the vendor accepted the account.' },
  { name: 'data.submission.id', type: 'string', description: 'The local TK submission ID, also returned in X-Submission-ID. It is not the Return ID or platform account ID.' },
  { name: 'data.submission.account', type: 'string', description: 'The normalized Google account email saved for this submission.' },
  { name: 'data.submission.plan', type: 'string', description: 'The AGY plan saved for this submission. New submissions use agy/pro, agy/ultra-5x, or agy/ultra-20x; historical records retain their original plan, including agy/ultra.' },
  { name: 'data.submission.status', type: 'string', description: 'accepted: the vendor accepted the submission; failed: the attempt failed; unknown: the result is unconfirmed. Saved history can also contain running. Acceptance does not confirm an active account.' },
  { name: 'data.submission.remote_id', type: 'string | null', description: 'The upstream Return ID after acceptance, encoded as a string. It is separate from the platform account ID obtained during account synchronization; null when not confirmed.' },
  { name: 'data.submission.remote_alias', type: 'string | null', description: 'The returned alias with supplier branding masked, for example agy-xxxx-20261210001. The original suffix is preserved; null when not confirmed.' },
  { name: 'data.executions[].status', type: 'string', description: 'Execution status: succeeded for an accepted submission, failed for a failed attempt, or unknown for an unconfirmed result. A pending execution can be running.' },
  { name: 'data.executions[].http_status', type: 'number | null', description: 'The upstream HTTP status, separate from the TK response status. Null if no upstream HTTP response was received.' },
  { name: 'data.executions[].error_code', type: 'string | null', description: 'The saved execution error code, such as UPSTREAM_REJECTED or UPSTREAM_TIMEOUT. An accepted execution has an empty string; a pending execution may have null.' },
  { name: 'data.executions[].message', type: 'string | null', description: 'A safe explanation of the execution result. Use status and error_code for program logic, not this message.' },
];

export const agySubmissionErrors: ErrorDefinition[] = [
  { status: '400', code: 'INVALID_REQUEST', description: 'The AGY body is not one valid JSON object, exceeds 3 MiB, or the URL contains query parameters. An oversized request currently returns 400, not 413.' },
  { status: '400', code: 'INVALID_PARAMETERS', description: 'An AGY field is missing, invalid, or unsupported, or auth_json exceeds 1 MiB. register_time is required and must not be after plan_start_time. Do not send username, password, vendor_id, or client_request_key.' },
  { status: '401', code: 'INVALID_API_TOKEN', description: 'An active TK Bearer token is required. The token may be missing, invalid, revoked, or expired, or its owner may be unable to authenticate.' },
  { status: '403', code: 'INSUFFICIENT_SCOPE', description: 'The token lacks agy:submit. Older tokens are not upgraded automatically; rotate the token in Account settings and replace the old token in all integrations.' },
  { status: '405', code: 'METHOD_NOT_ALLOWED', description: 'The AGY submission endpoint accepts POST only. Check the Allow header.' },
  { status: '409', code: 'ACCOUNT_ALREADY_SUBMITTED', description: 'This vendor and AGY account already have an accepted or running submission, even if it belongs to another TK user. Changing Idempotency-Key does not bypass this protection.' },
  { status: '409', code: 'AGY_RESULT_UNCONFIRMED', description: 'An earlier submission for this AGY account has an unknown result. Do not submit it again; check Submission history or contact an administrator.' },
  { status: '409', code: 'VENDOR_DISABLED / VENDOR_NOT_CONFIGURED / UNSUPPORTED_VENDOR', description: 'The AGY vendor is disabled or not configured correctly. An administrator must fix the vendor configuration.' },
  { status: '415', code: 'INVALID_CONTENT_TYPE', description: 'Send the AGY request with Content-Type: application/json; a charset parameter is accepted.' },
  { status: '429', code: 'RATE_LIMITED', description: 'The per-user limit of 100 AGY submissions per minute has been reached. It is shared with the AGY web form. Wait for Retry-After before trying again.' },
  { status: '500', code: 'AGY_RESULT_SAVE_FAILED', description: 'The AGY request was sent, but TK could not confirm its saved result. Do not resubmit; check Submission history or contact an administrator.' },
  { status: '503', code: 'UNAVAILABLE', description: 'A required local service is unavailable. If submission delivery is uncertain, check AGY Submission history before retrying.' },
  { status: '200', code: 'INVALID_PARAMETERS / INVALID_VENDOR', description: 'An execution-level error inside success: true, with submission.status: failed and http_status: null. TK could not prepare the upstream request and did not send it. Review the execution details before a manual retry.' },
  { status: '200', code: 'UPSTREAM_REJECTED', description: 'An execution-level error inside success: true, with submission.status: failed. The vendor explicitly rejected the request with HTTP 400 or 403. Correct the parameters or vendor permission before a new attempt.' },
  { status: '200', code: 'UPSTREAM_TIMEOUT / UPSTREAM_UNCONFIRMED / UPSTREAM_RESPONSE_INCOMPLETE / UPSTREAM_ACCEPTANCE_INCOMPLETE', description: 'An execution-level error inside success: true, with submission.status: unknown. The upstream outcome is not confirmed. Do not retry automatically or rely on Idempotency-Key; check Submission history or contact an administrator.' },
];

export const sampleAGYSubmission = {
  plan: 'agy/pro',
  account: 'agy.user@example.com',
  auth_json: {
    auth_method: 'consumer',
    id_token_email: 'agy.user@example.com',
    token: {
      access_token: 'YOUR_GOOGLE_ACCESS_TOKEN',
      refresh_token: 'YOUR_GOOGLE_REFRESH_TOKEN',
      expiry: '2027-01-01T10:00:00Z',
    },
  },
  register_location: 'US',
  register_time: '2026-12-01',
  plan_start_time: '2026-12-01',
  plan_end_time: '2027-01-01',
  proxy_url: 'socks5://user:password@proxy.example.com:1080',
};

export const agySubmissionResponseNote = 'Response excerpts: additional submission and execution metadata is omitted. All three examples use HTTP 200 with success: true. Inspect data.submission.status and data.executions, not success alone. Example IDs and credentials are placeholders.';

// These are excerpts of the API payload, not a different response schema.
// Keep server-returned messages in English inside the JSON examples.
export function agySubmissionResponse(status: 'accepted' | 'failed' | 'unknown') {
  const accepted = status === 'accepted';
  const failed = status === 'failed';
  return {
    success: true,
    data: {
      submission: {
        id: '1001',
        account: sampleAGYSubmission.account,
        plan: sampleAGYSubmission.plan,
        status,
        remote_id: accepted ? '860077' : null,
        remote_alias: accepted ? 'agy-xxxx-20261210001' : null,
      },
      executions: [{
        status: accepted ? 'succeeded' : status,
        http_status: accepted ? 200 : failed ? 403 : null,
        error_code: accepted ? '' : failed ? 'UPSTREAM_REJECTED' : 'UPSTREAM_TIMEOUT',
        message: accepted
          ? 'The vendor accepted the AGY account. Acceptance does not confirm that it is active.'
          : failed
            ? 'The vendor rejected the AGY submission. Check the account parameters and vendor permission.'
            : 'The AGY submission timed out and its result is unconfirmed. Do not resubmit.',
      }],
    },
  };
}
