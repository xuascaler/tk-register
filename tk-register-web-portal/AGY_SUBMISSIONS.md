# AGY account submission

AGY submission is independent of Claude/ccmax. On Submit account, each tab has
its own Organization selector, initially Claude. Selecting AGY opens either
Google authorization or the AGY Auth JSON upload form. Both submit through the
same AGY service. Personal and administrator submission history can also select
AGY. AGY account lists, account details and website synchronization are described
in [AGY account sync](docs/agy-account-sync.md). Aggregate Overview and daily
billing remain unavailable for AGY.

## Upstream contract

The authenticated supplier portal documentation was checked on 2026-12-11:
`POST /supplier-account/api/openapi/agy/accounts`.

Required parameters are `plan`, `account`, `auth_json`, `register_location`,
`register_time`, `plan_start_time` and `plan_end_time`. New submissions accept `agy/pro`,
`agy/ultra-5x` and `agy/ultra-20x`, matching the current supplier portal options.
The former `agy/ultra` value is not accepted for new submissions. Historical
submission and account records retain their original plan; no migration is applied.
Registration location uses AGY's separate country list. Dates use `YYYY-MM-DD`,
with `register_time <= plan_start_time < plan_end_time`. The supplier records
registration dates at 00:00:00 on the supplied date; TK sends the date string
without converting it to a UTC timestamp. Optional fields are `proxy_url` and
`remark`. The account must match `auth_json.id_token_email`. No Claude password,
device or payment fields are sent.

All three AGY web forms default the registration date and plan start date to
today in Asia/Shanghai, and the plan end date to six calendar months later.
Registration date remains editable. Re-entering a form or processing the next
account resets its registration date to today. Public API callers must explicitly
supply `register_time`; the API never invents it from today or the plan dates.
The saved submission parameters and execution request retain the date.
Member/admin submission details show it; legacy records without it remain
readable and display an em dash. Historical submissions are not backfilled.

```json
{
  "plan": "agy/pro",
  "account": "user@example.com",
  "register_location": "US",
  "register_time": "2026-12-10",
  "plan_start_time": "2026-12-10",
  "plan_end_time": "2027-01-10",
  "auth_json": {
    "auth_method": "consumer",
    "id_token_email": "user@example.com",
    "token": {
      "access_token": "example-access-token",
      "refresh_token": "example-refresh-token",
      "expiry": "2026-12-10T12:00:00Z"
    }
  }
}
```

Auth JSON may be an object or a JSON string containing an object. Additional
Auth JSON fields are preserved. The documentation does not specify an
`auth_method` enum: upload validates a nonempty value rather than restricting
it to the example `consumer`. The OAuth form generates `consumer`.

The documented success body is top-level JSON:

```json
{"id":12345,"alias":"agy-a1b2c3","msg":"提交成功"}
```

The documentation does not prescribe a particular success HTTP status. TK
requires a 2xx response and a valid positive integer `id` plus nonempty string
`alias`, and stores the ID losslessly as a string. Unicode aliases are supported.
`msg` is not used to decide success. A 2xx response missing these identity fields
is recorded as unconfirmed with a specific incomplete-account-details message.

The UI labels the returned `id` as **Return ID**. The backend replaces
`温州润晨` with `xxxx` in public AGY aliases, preserving their original suffix:
`agy-温州润晨-20261210001` becomes `agy-xxxx-20261210001`. The return ID itself
is unchanged. Submission results, personal/admin history, execution details,
diagnostic text and API responses use the same server-side masking.
History searches accept the displayed alias. Internal stored identities and
encrypted diagnostics retain their original values for reconciliation; existing
history is masked when read, without a database migration. Operational AGY
result logs mask the supplier name as well.

Documented 400 and 403 responses are recorded as rejected. Timeouts, broken
responses and other ambiguous responses stay unconfirmed; they are not retried.

## Authorization

The implementation references Sub2API's Antigravity OAuth flow at commit
`87d122ded648e96a74bcdb1c5ab92fabd29cc1b5`, using its Antigravity desktop client,
scopes, S256 PKCE, offline consent and `http://localhost:8085/callback` redirect.
It does not use the Gemini client or perform project onboarding, tier changes
or privacy-setting changes.

1. Enter the account, plan, dates and registration location; optionally enter
   an HTTP, HTTPS, SOCKS5 or SOCKS5H proxy.
2. Generate an authorization link. When a proxy was supplied, TK checks that
   connection first.
3. Open Google's page, sign in and grant consent. The browser uses its own
   network connection. The TK proxy applies to server requests.
4. Copy the complete localhost callback URL from the browser address bar and
   paste it into TK. A local callback server is not required.
5. TK checks callback state, exchanges the code and reads Google userinfo
   through the bound proxy. An email mismatch must be resolved before submission.
6. Submit the authorized account. The upstream API bearer token remains on the
   server; it is distinct from the Google access/refresh tokens.

Authorization drafts are encrypted in Redis for at most 30 minutes and bound
to the signed-in user, authentication version, AGY, vendor and proxy. Credentials
and the PKCE verifier are never returned to the browser. Exchange uses a lease
and a durable pre-request state to prevent concurrent/repeated code redemption.
An ambiguous code exchange requires a new authorization. The original TTL is
not extended when a draft changes. Submissions are bound to one request key.

The client does not read environment proxy settings, follow redirects or fall
back from a failed configured proxy to a direct connection. Proxy DNS answers
are checked for non-public destinations and pinned. The fixed Google endpoints
use normal TLS certificate validation. `ANTIGRAVITY_OAUTH_CLIENT_SECRET` may
override the public desktop client default; it must correspond to that client.

## Storage and outcomes

`agy_submissions` stores owner, source, vendor, request key/fingerprint, account
metadata, outcome and upstream ID/alias. Auth JSON and proxy credentials are
encrypted; browser history only receives redacted parameters.
`agy_protocol_executions` records the one outbound attempt, HTTP status, safe
diagnostics and result. AGY never writes to `account_credentials`, Claude
`submissions`/`protocol_executions`, or Claude synchronization tables/jobs.

`agy_account_auth_json_audits` stores an immutable, complete Auth JSON snapshot
for each newly accepted Submit execution, including extension fields from the
normalized object sent upstream. Its fields link the snapshot to the operation:

| Fields | Purpose |
| --- | --- |
| `account_id`, `submission_id`, `execution_id` | Local AGY account, submission and successful execution. |
| `owner_id`, `actor_id`, `vendor_id`, `identity_key` | Account ownership, submitting user, vendor and account identity. |
| `request_id`, `source`, `credential_source`, `api_token_id` | Request reference, `web`/`api` source, `json`/`oauth` credential source and optional API token reference. |
| `operation`, `status`, `remote_id` | `submit`, `accepted` and the upstream Return ID. |
| `auth_json_ciphertext`, `created_at`, `finished_at` | Encrypted Auth JSON (`LONGTEXT`) and audit timestamps. |

The snapshot uses separate AGY audit encryption context (AAD) bound to its owner,
account and operation references. The ciphertext is excluded from JSON
serialization and is never returned through the API. Each successful execution
has one audit row; replaying an existing result does not create another.
`failed`, `unknown` and `running` submissions do not create audit snapshots.

`agy_account_proxy_url_audits` uses the same operation/ownership fields and
append-only rules, with `proxy_url_ciphertext` (`LONGTEXT`) instead of
`auth_json_ciphertext`. Each newly accepted Submit execution records the exact
normalized top-level `proxy_url` sent upstream, including any proxy credentials.
The encrypted payload is `{"proxy_url":"..."}`; omitted or explicitly empty
proxy URLs produce `{"proxy_url":""}` to record a direct connection. Both forms
are encrypted with separate AGY proxy-audit AAD bound to the account, owner and
operation. This does not change proxy validation or use a proxy extension inside
Auth JSON. Proxy snapshots are excluded from JSON/API responses. Merely testing
a proxy or starting an authorization flow does not append an audit record.

The intent, execution and local AGY account placeholder are committed before the
upstream call. The final execution, submission outcome and account projection
are saved together in a separate local transaction; acceptance also creates a
post-submit website-read job and both encrypted audit snapshots in that same
transaction. A failure writing either audit or the job rolls back the entire
result transaction without retrying the upstream submission. The migration only
creates the audit tables; it does not backfill
previously accepted submissions or remove their encrypted data from
`agy_submissions`. These audits apply to future accepted submissions and add no
API fields or credential-update buttons.

For an explicitly authorized historical backfill, the operator-only
`server/cmd/tkagyauditbackfill` utility reads the existing database and encryption
key from the service environment. It does not run migrations, start workers or
contact an upstream service. Preview with
`tkagyauditbackfill --expect-database tk_register`; add `--apply` only after a
database backup and deployment of both audit tables. The preview also works
before those tables exist. The command validates every accepted submission,
successful execution, account binding and encrypted payload before inserting
anything. It preserves the original completion time, verifies existing snapshots
instead of replacing them, and writes missing snapshots in one transaction.
Failed, running and unknown submissions are excluded. After applying, another
preview should report no missing snapshots; rerunning apply adds no duplicates.

Post-submit observations continue in the separate AGY worker. The account list
and detail page Sync action instead completes one
website read in the HTTP request and returns the refreshed account; it does not
create an additional job or repeat Submit. Neither database errors nor network
errors cause an automatic retry of the upstream submission. Local result-save errors log the known
upstream ID and alias and diagnostic stage without SQL or credentials.

| Status | Meaning |
| --- | --- |
| `running` | A submission has started; do not send another request. |
| `accepted` | Upstream returned success with an ID and alias; this does not establish account activity. |
| `failed` | Upstream explicitly rejected the submission. |
| `unknown` | The result is unconfirmed; review the submission before taking further action. |

Browser submissions with the same user/request key and parameters return the
existing result. Different parameters with the same key are rejected. The
external API generates a fresh internal request key for each request, matching
the Claude API. A new key cannot bypass a running,
accepted or unconfirmed AGY account for the same vendor, including across users.
Interrupted running records are recovered to unknown after their execution
window; recovery never schedules another outbound submit.

## TK API

The separate [AGY Account Lookup API](docs/agy-account-lookup-api.md) reads one
owned account's saved status and snapshot using `accounts:read`. It does not
contact the supplier or start synchronization.

The website reference is available at `#/docs/submit-agy-account` under
**API documentation → Submit AGY account**. It includes Parameters, cURL example,
Response, and Errors in English and Simplified Chinese. Examples use the current
site origin and document the external endpoint below, not the browser routes.

Browser routes use the existing TK session, CSRF checks and visibility rules:

- `GET /tk-register/api/agy/vendors`
- `POST /tk-register/api/agy/proxy-test`
- `POST /tk-register/api/agy/credential-flows`
- `GET /tk-register/api/agy/credential-flows/:id`
- `POST /tk-register/api/agy/credential-flows/:id/exchange`
- `POST /tk-register/api/agy/submissions`
- `GET /tk-register/api/agy/submissions` and `/:id`
- Administrator reads use `/tk-register/api/admin/agy/submissions` and `/:id`.

The external endpoint is:

```http
POST /tk-register/api/v1/vendors/tk-register-0/agy/accounts
Authorization: Bearer <TK API token>
Content-Type: application/json
```

The body contains the account parameters shown above. The token needs
`agy:submit`; newly generated/rotated tokens include it. Existing tokens are
not silently expanded: rotate a token to obtain the new scope. Existing
Claude token scope checks and routes are unchanged.

As with the Claude submission API, clients do not supply an idempotency key.
TK generates the internal request key; an `Idempotency-Key` header, if supplied,
is ignored and is not forwarded upstream. Repeating an accepted, running or
unconfirmed account submission returns a conflict instead of replaying the
earlier result. After an explicitly failed submission, a manual retry creates
a new local submission record. The browser's request-key behavior is unchanged.

This endpoint returns the **TK response envelope**, not an upstream pass-through.
A handled request returns HTTP 200 with `data.submission` and `data.executions`;
clients must check `data.submission.status` for accepted/failed/unknown/running.
Validation, authentication, conflicts and local persistence failures use error
HTTP statuses. `X-Submission-ID` identifies the local record. No client should
automatically resubmit after a network failure or an unconfirmed result.
