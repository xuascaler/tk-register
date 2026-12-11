# AGY refresh token import

The Submit account page has one Organization selector. Claude keeps its existing
Authorize & submit and Upload Auth JSON forms. AGY also offers Import RT.

## Browser workflow

- Accept one RT per import in a single-line password input, with a show/hide
  toggle. Reject multiline or whitespace-separated tokens before sending any
  verification request, including paste and drop data before the browser strips
  line breaks. Trim surrounding whitespace; never split, join or take the first
  token from multiple entries.
- Offer Auto (default), Pro, Ultra 5x and Ultra 20x in the plan selector. Auto
  detects the account's plan during RT validation. Manual options use the user's
  selection without querying the plan; account credentials and email are still verified.
  Require a registration location and registration date (`register_time`). New
  RT drafts default registration and plan start dates to today in Asia/Shanghai,
  and the plan end date to six calendar months later, clamping to the last day
  of the target month. All dates remain editable and must satisfy
  `register_time <= plan_start_time < plan_end_time`. Google RT verification
  does not retrieve the account registration date; users must confirm the date.
  The review and result include registration date.
- Optional proxy and remark apply to the account. A proxy or plan selection
  change requires going back and validating again with a new flow. The review
  and result show either Detected plan or Selected plan, with the final value.
- In Auto mode, query Google's `loadCodeAssist` through the same selected proxy after getting
  the token and email. Prefer `paidTier` over `currentTier`; accept only a
  recognized plan: `g1-pro-tier` maps to `agy/pro`, `g1-ultra-lite-tier` to
  `agy/ultra-5x`, and `g1-ultra-tier` to `agy/ultra-20x`. The Ultra distinction
  follows the verified Google tier responses in
  [CC Switch PR #9319](https://github.com/farion1231/cc-switch/pull/9319).
  Unrecognized Ultra variants require manual selection rather than a guessed
  multiplier. Missing, unknown, free or failed detection must not silently
  become a paid plan or a ready submission.
- Leaving and re-entering Import RT starts a new draft. Process next account also
  clears the prior input, credentials, validation and submission results, and
  resets the plan selection to Auto and registration date to today in Asia/Shanghai.
- The verified account has a flow and stable submission request key. Accepted
  submissions are never resent; uncertain outcomes must be checked in submission
  history. Use Process next account to start another import.

## Server endpoints

`POST /tk-register/api/agy/credential-flows/import-rt` uses the logged-in session
and CSRF token. It accepts `vendor_id`, `refresh_token`, optional `proxy_url`, and
optional `plan` (`auto`, `agy/pro`, `agy/ultra-5x`, `agy/ultra-20x`). Omitted or
empty plan means Auto. The former `agy/ultra` value is no longer accepted.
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
`expires_at`, `account_email` and `plan` (`agy/pro`, `agy/ultra-5x` or
`agy/ultra-20x`).
Credentials and proxy details stay in the existing encrypted Redis AGY flow,
bound to the current user, login version, provider and vendor for 30 minutes.
Neither provider response bodies nor credential values are included in errors.

The browser submits `credential_flow_id`, `client_request_key`, and ordinary
account details, including required `register_time`, through the existing
`POST /tk-register/api/agy/submissions`.
The server supplies the bound Auth JSON, proxy and final plan; clients cannot
override these at submission time. Manual selections are stored in the encrypted
flow's `SelectedPlan`; Auto uses `DetectedPlan`. Existing flows with a supported
bound plan remain valid; flows bound to the former `agy/ultra` value must be
validated again with a current plan.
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

No SQL schema changes or historical plan migrations are required. Saved
submission and account records keep their original plan values. Claude handlers,
tables, credential helper, and synchronization logic are unchanged.
