# AGY Account Lookup API

Read the saved status and latest successful collection snapshot for one AGY
account submitted by the authenticated TK user. The website reference is at
`#/docs/agy-account-lookup`, under **API documentation → AGY account lookup**, in
English and Simplified Chinese.

| Property | Value |
| --- | --- |
| Method | `GET` |
| Path | `/tk-register/api/v1/vendors/tk-register-0/agy/accounts/lookup` |
| Authentication | Personal TK API token: `Authorization: Bearer <token>` |
| Required scope | `accounts:read` |
| Query parameters | Exactly one `username` and one `account` |
| Request body | None |
| Response | TK `success` / `data` JSON envelope |
| Rate limit | 600 AGY lookups per minute per authenticated user |
| Data source | Saved `agy_synced_accounts` and `agy_account_snapshots` data |

This endpoint does not contact the supplier, submit an account, trigger a
synchronization, or create a synchronization job. Existing AGY background
collection remains responsible for updating the saved data. It does not read
Claude account or snapshot tables.

## Authentication and ownership

Use a personal TK API token from **Account settings**. A browser session cookie
or supplier token is not a substitute. Existing valid tokens with `accounts:read`
can use the endpoint without regeneration; `agy:submit` is not required.

The token identifies the requester. `username` must match that user's TK login
email. Only accounts submitted by that same user can be returned. An
administrator's personal token does not gain access to other users' accounts,
and parent/member visibility in the website does not extend this API permission.

The same `404 ACCOUNT_NOT_FOUND` response covers a missing account, an account
belonging to another user, and a `username` that does not match the token owner.

## Request

| Parameter | Meaning |
| --- | --- |
| `username` | Required TK login email, matching the personal token's owner. |
| `account` | Required submitted AGY account email. Not an alias, Return ID, or platform account ID. |

Both values are trimmed and matched case-insensitively. Matching is exact, not
a substring or wildcard search. Send each parameter once, with no additional
parameters and no body. The full raw query string is limited to 4,096 bytes;
`account` is limited to 254 UTF-8 bytes after trimming and must contain no
internal Unicode whitespace or control characters. URL-encode both values,
including `+` as `%2B` when it is part of an email address.

The example uses the Tokyo TK service at `https://cmdcs.ai`. Replace both sample
addresses with your own values, and change the base URL only when using another
deployment. Set `TK_REGISTER_API_TOKEN` to the personal token in your shell.

```sh
TK_REGISTER_BASE_URL='https://cmdcs.ai'

curl --silent --show-error --include --get \
  "${TK_REGISTER_BASE_URL}/tk-register/api/v1/vendors/tk-register-0/agy/accounts/lookup" \
  --header "Authorization: Bearer ${TK_REGISTER_API_TOKEN}" \
  --header 'Accept: application/json' \
  --data-urlencode 'username=member@example.com' \
  --data-urlencode 'account=agy.user@example.com'
```

`--get` places the encoded values in the query string, not a request body. No
`Content-Type` or `Idempotency-Key` header is needed. The Tokyo domain uses a
trusted HTTPS certificate; keep certificate verification enabled and do not add
`--insecure` (`-k`). For another deployment using a private CA, provide its CA
certificate with `--cacert /path/to/ca.pem`.

## Successful response

HTTP 200 means the local owned account was found and read. It does not mean the
supplier account is active, that submission succeeded, or that the latest
collection attempt succeeded. All IDs are JSON strings. Values below are examples.

```json
{
  "success": true,
  "data": {
    "id": "1001",
    "username": "member@example.com",
    "account": "agy.user@example.com",
    "vendor": "tk-register-0",
    "plan": "agy/pro",
    "remote_id": "860077",
    "platform_account_id": "41169",
    "submission_status": "accepted",
    "snapshot": {
      "id": "5001",
      "account_id": "1001",
      "platform_account_id": "41169",
      "snapshot_date": "2026-12-10",
      "collected_at": "2026-12-10T05:00:00+08:00",
      "source_updated_at": null,
      "account_status": "active",
      "upstream_status_raw": "active",
      "upstream_error_message": null,
      "collection_interval_seconds": 300,
      "input_tokens_total": 120000,
      "output_tokens_total": 240000,
      "cost_total": 72,
      "currency": "CNY",
      "cost_total_usd": 10,
      "exchange_rate_cny_per_usd": 7.2,
      "usage_5h_percent": 15,
      "reset_5h_at": "2026-12-10T09:00:00+08:00",
      "usage_7d_percent": 42,
      "reset_7d_at": "2026-12-17T00:00:00+08:00",
      "data_source": "website"
    },
    "last_success_at": "2026-12-10T05:00:00+08:00",
    "last_attempt_at": "2026-12-10T05:00:00+08:00",
    "last_error": null,
    "interval_seconds": 300
  }
}
```

### Account fields

| Field | Meaning |
| --- | --- |
| `id` | Stable local AGY account ID, distinct from the local submission ID and both remote IDs. |
| `username` | Normalized TK login email of the token owner. |
| `account` | Saved submitted AGY account identifier. Matching is normalized even if the saved display value preserves case. |
| `vendor` | `tk-register-0`. |
| `plan` | Saved AGY plan, such as `agy/pro`, `agy/ultra-5x` or `agy/ultra-20x`. Historical records may still return `agy/ultra`; their saved values are not rewritten. |
| `remote_id` | Submit's upstream **Return ID**, or `null` when unavailable. |
| `platform_account_id` | Separate platform account ID obtained by website synchronization, or `null` when not yet identified. |
| `submission_status` | Latest saved submission state: for example `accepted`, `failed`, `running`, or `unknown`. |
| `snapshot` | Latest successful saved snapshot for the current account identity, or `null`. |
| `last_success_at` | Most recent successful collection time, or `null`. Successful collection does not imply a healthy supplier account. |
| `last_attempt_at` | Most recent collection attempt time, successful or not, or `null`. |
| `last_error` | Sanitized collection failure message, or `null`. |
| `interval_seconds` | Current configured collection interval in seconds, normally 300. This field alone does not indicate that scheduled collection is enabled. |

The response does not contain an alias, account password, Auth JSON, access or
refresh token, personal token value, or supplier login credential.

### Snapshot fields

| Field | Meaning |
| --- | --- |
| `id`, `account_id` | Local snapshot ID and local AGY account ID; `account_id` matches `data.id`. |
| `platform_account_id` | Platform ID associated with the observation, or `null`. |
| `snapshot_date` | Collection date in the configured timezone, formatted `YYYY-MM-DD`. |
| `collected_at` | Actual collection time in RFC3339 format. |
| `source_updated_at` | Reliable supplier usage-update time, or `null` if unavailable. |
| `account_status` | Normalized saved supplier state, such as `active`, `banned`, `bound_failed`, `sync_failed`, or `unknown`; may be `null`. This is separate from submission status and collection-request failures. |
| `upstream_status_raw` | Original supplier state; may be `null` in older observations. |
| `upstream_error_message` | Saved supplier failure reason, sanitized by the backend, or `null`. See `last_error` for TK collection-request failures. |
| `collection_interval_seconds` | Optional interval recorded with the observation. Older snapshots can omit it. |
| `input_tokens_total`, `output_tokens_total` | Cumulative token counters, or `null` for unavailable metrics. |
| `cost_total`, `currency` | Cumulative spend normalized from supplier micro-units into the accompanying currency, such as CNY. Unavailable values are `null`. |
| `cost_total_usd` | For CNY data, `cost_total / exchange_rate_cny_per_usd`. Null if the amount is unavailable or currency is not CNY. Known zero remains `0`. |
| `exchange_rate_cny_per_usd` | Configured CNY-per-USD conversion rate used for this response. The example uses `7.2`. |
| `usage_5h_percent`, `usage_7d_percent` | Usage percentages in the five-hour and seven-day windows; `15` means 15%, not 0.15. May be `null`. |
| `reset_5h_at`, `reset_7d_at` | RFC3339 window reset times, or `null`. |
| `data_source` | `website` for this integration. |

The API preserves USD calculation precision; clients can format it for display.
Do not convert `cost_total_usd` again. These counters and amounts are cumulative,
not usage since the previous lookup and not daily bills.

## Freshness and failures

- An owned account with a failed submission can still be found. Its
  `submission_status` remains `failed`; an account without a successful
  collection has `snapshot: null`.
- If a newer collection fails, the current identity's previous successful
  snapshot is retained. `last_error` and `last_attempt_at` describe the newer
  attempt. Use `last_success_at` and `snapshot.collected_at` to show data age.
- Missing data is `null`; a valid measured zero stays `0`. Missing observations
  must not be interpreted as zero cost or zero token usage.
- Snapshots from a prior account identity are retained internally but are not
  returned as the current identity's latest data.
- Repeating a lookup does not refresh the snapshot. This endpoint returns one
  latest saved observation, not a trend or a daily-billing query.

## Errors and limits

```json
{
  "success": false,
  "code": "ACCOUNT_NOT_FOUND",
  "message": "The requested account was not found."
}
```

Handle HTTP status and `code`; message wording is not a stable contract.

| HTTP | Code | Meaning |
| --- | --- | --- |
| 400 | `INVALID_REQUEST` | Missing, invalid, repeated, or unsupported query parameters, oversized query, or a request body. |
| 401 | `INVALID_API_TOKEN` | Missing, invalid, revoked, or expired token, or an owner unable to authenticate. |
| 403 | `INSUFFICIENT_SCOPE` | Valid token without `accounts:read`. |
| 404 | `ACCOUNT_NOT_FOUND` | Missing or inaccessible account, including a username mismatch. |
| 405 | `METHOD_NOT_ALLOWED` | Method is not GET. `Allow: GET` is returned. |
| 429 | `RATE_LIMITED` | Per-user AGY lookup limit reached. |
| 503 | `UNAVAILABLE` | Local database or rate-limit service unavailable, or the local lookup could not complete. |

The limit is **600 AGY lookups per minute per user**, independent of Claude
lookup and submission limits. The user's different tokens share this allowance;
rotating a token does not reset the active window. A rate-limit response includes
`Retry-After` and JSON `retry_after`, both in seconds.

Read requests can be retried after a delay for transient failures. A successful
HTTP 200 containing `last_error` reports a saved collection failure; repeatedly
polling will not repair it. Keep `X-Request-ID` when seeking support. Responses
use `Cache-Control: no-store`.

For account submission, see [AGY submissions](../AGY_SUBMISSIONS.md). For the
existing Claude contract, see [Claude Account Lookup API](account-lookup-api.md).
