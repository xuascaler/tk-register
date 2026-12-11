# AGY account edit API

`POST /tk-register/api/v1/vendors/tk-register-0/agy/accounts/edit` changes selected
settings of an existing accepted AGY account owned by the token user. Webpage
editing and this API use the same AGY edit service, audit and post-edit sync
workflow. Claude behavior is unchanged.

The website reference at `#/docs/edit-agy-account` supports English and Simplified
Chinese. Its copyable curl example uses the current deployment origin.

## Authentication and request

Use `Authorization: Bearer <TK personal token>` and `Content-Type: application/json`.
The scope is `agy:accounts:edit`. New and existing valid tokens receive it without
changing the raw token or revision; expired and revoked tokens remain unusable.
A token can edit only its owner's accounts, including administrator tokens.
The per-user limit is 100 AGY edit requests per minute, separate from Claude.

The body is one object, at most 3 MiB. Unknown or repeated keys, query parameters,
JSON null values and trailing content are rejected. Do not send `revision`,
Return ID, platform ID, registration region or a replacement account email.
No Idempotency-Key is required; this endpoint does not deduplicate writes using that header. At least one editable field is required.

| Field | Required | Behavior |
| --- | --- | --- |
| `username` | Yes | TK login email matching the token owner; valid ASCII email, maximum 50 bytes. |
| `account` | Yes | Submitted AGY email identifying an owned account; maximum 254 UTF-8 bytes after trimming. |
| `plan` | No | Omit to keep; otherwise `agy/pro`, `agy/ultra-5x`, or `agy/ultra-20x`. Empty values are invalid. |
| `register_time` | No, unless missing locally | Omit to keep an existing date. For a legacy account with no date, supply its actual `YYYY-MM-DD` once, on or before the resulting `plan_start_time`. Existing dates cannot be changed. Empty strings and null are invalid. |
| `plan_start_time` | No | Omit to keep; otherwise a valid `YYYY-MM-DD`, on or after the retained registration date. Empty values are invalid. |
| `plan_end_time` | No | Omit to keep; otherwise `YYYY-MM-DD`, after the resulting start date. |
| `remark` | No | Omit to keep; `""` clears. Maximum 2,000 characters, no null characters. |
| `auth_json` | No | Omit to keep; otherwise replace the complete AGY object, or its encoded JSON string, at most 1 MiB. Empty values are invalid. |
| `proxy_url` | No | Omit to keep; a complete valid URL replaces; `""` removes the proxy and uses direct connection. |

`null` never means unchanged. Auth JSON is a complete replacement, not a nested
patch: `id_token_email` must match `account`, with valid `auth_method`,
`token.access_token`, `token.refresh_token` and timezone-qualified `token.expiry`.
Extra authentication fields are preserved. Original secrets are not returned.

When only one date is supplied it is checked together with all retained dates;
the resulting values must satisfy `register_time <= plan_start_time < plan_end_time`.
Editing never applies the Submit date defaults. A legacy account with no saved
registration date remains readable, but an edit that omits it returns
`400 REGISTRATION_DATE_REQUIRED` before contacting the supplier. Supply the
actual registration date once through this endpoint or the account editor;
subsequent edits may omit it. Existing dates cannot be replaced with a new value.
No effective change returns
`400 ACCOUNT_EDIT_NO_CHANGES` without contacting the supplier or creating a job.

## Examples

```sh
curl --silent --show-error --include --request POST \
  'https://YOUR_TK_HOST/tk-register/api/v1/vendors/tk-register-0/agy/accounts/edit' \
  -H "Authorization: Bearer ${TK_REGISTER_API_TOKEN}" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
{
  "username": "member@example.com",
  "account": "agy.user@example.com",
  "plan": "agy/ultra-5x",
  "remark": "Updated account note"
}
JSON
```

The same endpoint accepts these partial bodies. For legacy accounts missing a
registration date, add the actual date once:

```json
{"username":"member@example.com","account":"agy.user@example.com","register_time":"2026-12-01"}
```

```json
{"username":"member@example.com","account":"agy.user@example.com","plan_end_time":"2027-06-11"}
```

```json
{"username":"member@example.com","account":"agy.user@example.com","remark":""}
```

```json
{"username":"member@example.com","account":"agy.user@example.com","proxy_url":"http://USER:PASSWORD@proxy.example.com:8080"}
```

```json
{"username":"member@example.com","account":"agy.user@example.com","proxy_url":""}
```

```json
{
  "username": "member@example.com",
  "account": "agy.user@example.com",
  "auth_json": {
    "auth_method": "consumer",
    "id_token_email": "agy.user@example.com",
    "token": {
      "access_token": "YOUR_GOOGLE_ACCESS_TOKEN",
      "refresh_token": "YOUR_GOOGLE_REFRESH_TOKEN",
      "expiry": "2027-01-01T10:00:00Z"
    }
  }
}
```

Replace placeholders with the intended account and credentials. These requests
perform real edits; the service never automatically replays the supplier write.

## Local merge and upstream write

The server obtains the AGY credential and collection locks, reads the latest
confirmed local configuration and merges supplied fields. It computes and checks
the revision internally and revalidates the token before dispatch. Callers do not
fetch or provide a revision. The browser form retains its own stale-form check.

No supplier account GET is made for form refill or omitted values. The supplier
website PUT uses the saved Return ID, not the platform ID. Metadata is supplied
according to the existing supplier format; unchanged Auth JSON and proxy are
omitted. Changes made directly at the supplier that TK has not recorded cannot
be protected by this local merge.

Credentials and proxy are editable before a positive platform ID exists, or
when the saved status is banned, offline or login failed. Metadata can still
be edited in other states; the supplier validates the final write.

## Confirmed response and synchronization

```json
{
  "success": true,
  "data": {
    "updated": true,
    "audit_id": "3001",
    "sync_job_id": "4001",
    "updated_at": "2026-12-11T12:00:00Z",
    "local_saved": true,
    "refresh_status": "queued",
    "refresh_message": "Account edited. Sync is queued; account status and plan will update after synchronization.",
    "account": null
  }
}
```

`updated` confirms the supplier write. `queued` confirms a persisted task, not a
completed collection or healthy account. `account` follows saved AGY account
data and may contain an older snapshot; it is null if readback is unavailable.
No authentication or proxy secrets are returned.

The independent AGY worker starts after at least ten seconds, and performs up
to five observations at the existing post-submit cadence, normally ten seconds
after each round. Rate-limit backoff can delay it. Periodic five-minute sync also
continues. The handler does not directly change `agy_synced_accounts`; the worker
updates the projection and appends actual `agy_account_snapshots` observations.
A failed sync does not undo an accepted edit.

Account lists, details and the edit dialog use the latest valid snapshot plan,
falling back to the accepted submission plan. The edit audit does not make a new
plan appear before synchronization. Account IDs, `identity_key`, submission
association and usage history stay intact.

If the supplier accepts the edit but local persistence or task confirmation
fails, HTTP 200 can instead return `updated: true`, `refresh_status: unconfirmed`
and `sync_job_id: null`. `local_saved` reports whether local finalization was
confirmed. Do not automatically resend the edit; ask an administrator to check
the audit and synchronization task.

## Audit and failure handling

An edit audit is appended before dispatch and finalized with its actual result.
Changed Auth JSON and changed/removed proxy append encrypted child audits;
unchanged secrets do not. On explicit success, parent/child audit outcomes and
the uniquely linked post-edit job commit in one local transaction. The original
submission and older audits are never overwritten.

The job has `source=edit`, a unique `edit_audit_id`, the current `submission_id`,
and no `submission_trigger_id`. A newer successful edit supersedes an older edit
job. The existing claim and binding checks prevent stale results from writing.

Responses include `X-Request-ID` and, once an audit exists,
`X-Account-Edit-Audit-ID`. Preserve both when requesting support.

| HTTP | Code | Action |
| --- | --- | --- |
| 400 | `INVALID_REQUEST`, `INVALID_PARAMETERS`, `AUTH_JSON_EMAIL_MISMATCH` | Correct the body and credentials. |
| 400 | `REGISTRATION_DATE_REQUIRED` | Supply the actual missing registration date once. No supplier write is sent. |
| 400 | `ACCOUNT_EDIT_NO_CHANGES` | No effective change; no edit or sync job was sent. |
| 401/403 | `INVALID_API_TOKEN`, `INSUFFICIENT_SCOPE` | Check token validity and permission. |
| 404 | `ACCOUNT_NOT_FOUND` | Check identifiers and ownership. |
| 405/415 | `METHOD_NOT_ALLOWED`, `INVALID_CONTENT_TYPE` | Use POST and application/json. |
| 409 | `ACCOUNT_NOT_ACCEPTED`, `ACCOUNT_OWNERSHIP_CONFLICT`, `ACCOUNT_EDIT_UNSUPPORTED` | Resolve eligibility or binding. |
| 409 | `ACCOUNT_EDIT_RUNNING`, `AUTH_JSON_UPDATE_RUNNING`, `SYNC_RUNNING` | Wait for the existing operation. |
| 409 | `ACCOUNT_CHANGED`, `ACCOUNT_EDIT_NOT_EDITABLE`, `ACCOUNT_CREDENTIALS_NOT_EDITABLE` | Review current configuration and eligibility before trying again. |
| 429 | `RATE_LIMITED`, `SUPPLIER_RATE_LIMITED` | Wait for Retry-After. |
| 502 | `ACCOUNT_EDIT_REJECTED`, `ACCOUNT_EDIT_LOGIN_FAILED`, `ACCOUNT_EDIT_UNAVAILABLE` | Inspect explicit rejection or pre-write availability failure. |
| 503 | `SYNC_NOT_CONFIGURED`, `UNAVAILABLE` | Check website credentials or required local dependencies. |
| 409 / 504 | `ACCOUNT_EDIT_UNCONFIRMED` | 409 blocks a new write while a previous edit remains pending or uncertain; 504 means this write could not be confirmed. Do not retry automatically. |

Errors use `{"success":false,"message":"...","code":"..."}`. An unknown audit
result is not treated as success and does not create a success sync job. A prior
uncertain edit blocks blind further editing until its result is reviewed.

The separate [Auth JSON update API](agy-auth-json-update-api.md) retains its
existing behavior and does not gain an extra sync job from this change.
