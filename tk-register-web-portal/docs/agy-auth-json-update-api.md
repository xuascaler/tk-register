# AGY Auth JSON update API

`POST /tk-register/api/v1/vendors/tk-register-0/agy/accounts/auth-json` replaces the Google credentials of an existing, accepted AGY account owned by the caller. It keeps the account identity and usage history, creates no submission, and starts no additional synchronization.

The interactive reference is available at `#/docs/update-agy-auth-json` in English and Simplified Chinese. Its cURL example uses the current deployment origin.

## Authentication and limits

- Send the TK personal API token as `Authorization: Bearer <token>` and `Content-Type: application/json`.
- The required scope is `agy:auth-json:update`. New tokens include it. A one-time migration grants it to existing tokens with `agy:submit`, without changing their token value or revision. Later explicit restrictions are not repeatedly undone.
- A token accesses only its owner's account, including when the owner is an administrator. Website visibility of members' accounts does not expand this API's permission.
- Limit: 100 AGY credential-update requests per minute per user, separate from Claude updates and all submissions. Tokens of the same user share this limit. Local throttling returns `429 RATE_LIMITED`, `Retry-After`, and `retry_after` in seconds.
- `Idempotency-Key` is not required and does not provide response replay. The server generates a request identifier and never automatically repeats the upstream credential write.

## Request

Send exactly three top-level fields, each once. Query parameters and unknown or duplicate top-level JSON keys are rejected. The request body is limited to 3 MiB.

| Field | Required | Meaning |
| --- | --- | --- |
| `username` | Yes | TK login email, normalized and matched to the token owner. Valid ASCII email, at most 50 bytes. |
| `account` | Yes | Submitted AGY email, normalized and matched exactly. Maximum 254 UTF-8 bytes after trimming. Do not use an alias, Return ID, or platform ID. |
| `auth_json` | Yes | Complete AGY authentication object, or a string containing that object. Maximum 1 MiB; partial replacement is not supported. |

The Auth JSON requirements match AGY submission:

- Nonempty `auth_method`.
- `id_token_email` must be a valid email and match `account` after normalization.
- `token` must be an object containing nonempty `access_token`, `refresh_token`, and RFC3339 `expiry` with a timezone.
- Additional authentication fields are preserved. Token values are never returned in API responses or error bodies.

```sh
curl --silent --show-error --include --request POST \
  'https://YOUR_TK_HOST/tk-register/api/v1/vendors/tk-register-0/agy/accounts/auth-json' \
  -H "Authorization: Bearer ${TK_REGISTER_API_TOKEN}" \
  -H 'Content-Type: application/json' \
  --data-binary @- <<'JSON'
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
JSON
```

Replace the host, account identifiers, Google tokens, and expiry with the intended values. This example performs a real credential update when supplied with valid credentials.

## Supplier behavior and eligibility

The backend uses the supplier website session, queries `provider=agy` / `account_type=2`, and validates the exact account and current binding. It updates the website record with `PUT /supplier-account/api/supplier/accounts/{record_id}`. This uses the website row ID corresponding to the Return ID, not the distinct platform `a1_id`.

The supplier account must be unlocked. If `a1_id` is positive, the current `a1_status` must be `ban`, `offline`, or `login_failed`. In particular, `bound_failed` with a positive platform ID is not editable. An account without a positive platform ID can be eligible. Eligibility is checked against a fresh supplier read, not the saved TK status.

The replacement is sent as the complete JSON string in `cpa_auth_json`. The server preserves the supplier's current registration date, plan, plan dates, registration location, model, and notes from the fresh read. The registration date is included as `cpa_register_time`. If it is missing, the API returns `400 REGISTRATION_DATE_REQUIRED` before writing credentials. Add the account's actual registration date through [Edit account](agy-account-edit-api.md), then retry the credential update. The Auth JSON update body remains exactly `username`, `account`, and `auth_json`; do not add a `register_time` request field. It omits `cpa_proxy_url`, retaining the existing proxy without writing a blank value or a masked password back. This operation adds no proxy audit.

This is a read-then-write operation. TK's local locking coordinates its own AGY updates and synchronization, but cannot protect against someone concurrently editing the same account directly on the supplier website. Claude update and synchronization logic remain separate.

## Confirmed response

```json
{
  "success": true,
  "data": {
    "updated": true,
    "audit_id": "2001",
    "updated_at": "2026-12-10T08:00:00Z",
    "refresh_status": "not_requested",
    "refresh_message": "Auth JSON updated. Account status is updated by scheduled background checks.",
    "account": null
  }
}
```

`updated: true` means the supplier confirmed the write. It does not mean the account is active or its credentials have passed a subsequent login attempt. `refresh_status` is `not_requested`: no new sync job is created; the existing AGY schedule continues to collect status and usage.

Normally `account` contains the saved [AGY account lookup](agy-account-lookup-api.md) `data` object. Its snapshot can predate the credential change or be null when no successful collection exists. The whole `account` is null if local readback fails, as shown above; this does not undo the confirmed credential update. Inspect `last_success_at` and `snapshot.collected_at` for freshness.

## Audit

After authorization, validation, and locking, the operation appends an `operation=update` record to `agy_account_auth_json_audits` before dispatching the supplier write. The complete replacement Auth JSON is encrypted and the result is recorded on that operation. Earlier credential snapshots and original submission history are preserved.

The response includes `X-Request-ID`. Whenever an update audit exists, `X-Auth-JSON-Audit-ID` identifies it, including rejected or unconfirmed outcomes. A confirmed response also includes `data.audit_id`. Early validation and authorization errors may have no audit ID.

An `unknown` outcome records uncertainty; it does not designate the credentials as confirmed effective. Credentials are never exposed by this API response. Retain request and audit identifiers when requesting support.

## Errors and retries

Errors use `{"success":false,"message":"...","code":"..."}`. Handle the status and code rather than exact message wording.

| HTTP | Code | Action |
| --- | --- | --- |
| 400 | `INVALID_REQUEST`, `INVALID_PARAMETERS` | Correct the body, identifiers, size, or AGY credential fields. |
| 400 | `REGISTRATION_DATE_REQUIRED` | Add the actual registration date through Edit account first. Do not include it in this credential-update request. |
| 400 | `AUTH_JSON_EMAIL_MISMATCH` | Use credentials whose `id_token_email` matches `account`. |
| 401 | `INVALID_API_TOKEN` | Supply an active personal token. |
| 403 | `INSUFFICIENT_SCOPE` | Check `agy:auth-json:update` permission. |
| 404 | `ACCOUNT_NOT_FOUND`, `AUTH_JSON_ACCOUNT_NOT_FOUND` | Check the owned local account and exact upstream match. Inaccessible local accounts use the same not-found result. |
| 405 | `METHOD_NOT_ALLOWED` | Use POST. |
| 409 | `ACCOUNT_NOT_ACCEPTED`, `AUTH_JSON_UNSUPPORTED` | An accepted account with a supported vendor and plan is required. |
| 409 | `ACCOUNT_OWNERSHIP_CONFLICT`, `AUTH_JSON_ACCOUNT_AMBIGUOUS` | Resolve the ambiguous account identity before updating. |
| 409 | `AUTH_JSON_UPDATE_RUNNING`, `SYNC_RUNNING` | Wait for the existing AGY operation to finish. |
| 409 | `AUTH_JSON_NOT_EDITABLE`, `ACCOUNT_CHANGED` | Recheck current supplier eligibility or local account identity. |
| 415 | `INVALID_CONTENT_TYPE` | Use `application/json`; a charset parameter is accepted. |
| 429 | `RATE_LIMITED` | Wait for `Retry-After`. |
| 429 | `SUPPLIER_RATE_LIMITED` | The write has not started. Wait for `Retry-After`; `retry_stage` identifies `login`, `accounts`, or `login_lock`. |
| 502 | `AUTH_JSON_UPDATE_REJECTED` | The supplier explicitly rejected the write. Review the account before a manual retry. |
| 502 | `AUTH_JSON_LOGIN_FAILED`, `AUTH_JSON_UNAVAILABLE` | Login, transport, or response processing failed without a confirmed update. |
| 503 | `SYNC_NOT_CONFIGURED`, `UNAVAILABLE` | Supplier website credentials or a local dependency are unavailable. |
| 504 | `AUTH_JSON_UPDATE_UNCONFIRMED` | The write may have reached the supplier. Check the account and audit before any manual retry. |

Do not automatically retry credential writes after a timeout or connection loss. Do not repeat the update merely to refresh account status; use the saved lookup or existing AGY synchronization workflow.
