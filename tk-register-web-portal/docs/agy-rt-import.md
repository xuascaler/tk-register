# AGY refresh token import

The Submit account page has one Organization selector. Claude keeps its existing
Authorize & submit and Upload Auth JSON forms. AGY also offers Import RT.

## Browser workflow

- Accept one RT per import in a single-line password input, with a show/hide
  toggle. Reject multiline or whitespace-separated tokens before sending any
  verification request, including paste and drop data before the browser strips
  line breaks. Trim surrounding whitespace; never split, join or take the first
  token from multiple entries.
- Offer Auto (default), Pro and Ultra in the plan selector. Auto detects the
  account's plan during RT validation. Pro and Ultra use the user's selection
  without querying the plan; account credentials and email are still verified.
  Require a registration location. New RT drafts default to today
  in Asia/Shanghai and six calendar months later, clamping to the last day of the
  target month. Both dates remain editable.
- Optional proxy and remark apply to the account. A proxy or plan selection
  change requires going back and validating again with a new flow. The review
  and result show either Detected plan or Selected plan, with the final value.
- In Auto mode, query Google's `loadCodeAssist` through the same selected proxy after getting
  the token and email. Prefer `paidTier` over `currentTier`; accept only a
  recognized Pro or Ultra tier. Missing, unknown, free, or failed detection must
  not silently become a paid plan or a ready submission.
- Leaving and re-entering Import RT starts a new draft. Process next account also
  clears the prior input, credentials, validation and submission results, and
  resets the plan selection to Auto.
- The verified account has a flow and stable submission request key. Accepted
  submissions are never resent; uncertain outcomes must be checked in submission
  history. Use Process next account to start another import.

## Server endpoints

`POST /tk-register/api/agy/credential-flows/import-rt` uses the logged-in session
and CSRF token. It accepts `vendor_id`, `refresh_token`, optional `proxy_url`, and
optional `plan` (`auto`, `agy/pro`, `agy/ultra`). Omitted or empty plan means Auto.
Other selections are rejected before contacting Google.
This is a web credential-flow endpoint, not a new bearer-token public API.

The AGY client exchanges the RT using the configured Antigravity OAuth desktop
client and selected proxy, then fetches the Google account email through the same
transport. An RT issued to a different OAuth client may be rejected. A returned
replacement RT is retained; otherwise the input RT is preserved. Expiry uses the
actual token response lifetime. No Google project, privacy or subscription
settings are changed.

Only complete credentials with a verified account email and supported resolved
plan become a `ready` flow. The response contains `flow_id`, `status`,
`expires_at`, `account_email` and `plan` (`agy/pro` or `agy/ultra`).
Credentials and proxy details stay in the existing encrypted Redis AGY flow,
bound to the current user, login version, provider and vendor for 30 minutes.
Neither provider response bodies nor credential values are included in errors.

The browser submits `credential_flow_id`, `client_request_key`, and ordinary
account details through the existing `POST /tk-register/api/agy/submissions`.
The server supplies the bound Auth JSON, proxy and final plan; clients cannot
override these at submission time. Manual selections are stored in the encrypted
flow's `SelectedPlan`; Auto uses `DetectedPlan`. Older Auto flows remain valid.
The browser sends the plan selection during RT validation, not during submission.
If a submit request includes a plan, it must exactly match the flow's bound value.
Legacy RT flows without a bound plan require validation again. Existing OAuth and JSON submission
forms continue to use their existing plan selection.
The existing upstream submission is invoked once, with no automatic retry.

Accepted submissions follow the existing AGY result transaction: submission and
execution result, synced-account projection, appended Auth JSON and proxy audits,
and initial post-submit sync job. Their credential source is `refresh_token`.
The independent AGY worker continues to observe the account. Upstream acceptance
does not mean the account is active.

No SQL schema changes are required. Claude handlers, tables, credential helper,
and synchronization logic are unchanged.
