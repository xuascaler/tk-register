# AGY account synchronization

AGY account lists and detail pages use their own account projection, observations,
jobs and scheduler state. Claude continues to use its existing routes, tables,
collection worker and Redis lease.

## Runtime and configuration

`start.sh` starts the existing web server with `TK_REGISTER_PROCESS_ROLE=web`.
After the web health endpoint reports ready, a supervised child starts the same
binary with `TK_REGISTER_PROCESS_ROLE=agy-account-sync`. This is a separate OS
process: it does not start HTTP, Claude workers, migrations, vendor reconciliation
or SMTP import. It attaches to the schema migrated by the web process.

The AGY supervisor restarts a stopped worker with a 2–30 second backoff. AGY
worker failures do not restart Claude or the web server. Container shutdown is
forwarded to the worker. An interrupted running job is recovered after two
minutes; recovery never sends another account Submit request.

AGY reads the existing `account_sync_enabled`,
`account_sync_interval_seconds` (default 300), `account_sync_timezone`,
`account_sync_website_username`, and encrypted
`account_sync_website_password` settings. There is no separate AGY interval
setting. The schedule refreshes when those settings change. Explicit manual
sync requests and post-submit/post-edit observations use the configured website credentials even
when periodic collection is disabled, matching the Claude behavior.

AGY uses `tk-register:{tk-register}:agy-account-sync:lease`, separate from
Claude's collection lease. Periodic and targeted AGY work share this lease.
Manual sync runs within the web request and waits at most five seconds for this
AGY lease; a busy lease returns HTTP 409 without starting collection or creating
a job. Website session caching and provider-wide rate-limit protections remain
shared.

When `TK_REGISTER_LOG_FILE=/path/server.log` is configured, the AGY process writes
`/path/server.agy.log`, with an independent rotation writer. Set
`TK_REGISTER_AGY_LOG_FILE` to override its absolute path. The web and AGY file
paths must differ. If no disk log is configured, output remains on the console.

For a non-container deployment, start the web service first, then run a separate
service with the same database, Redis, encryption-key environment and
`TK_REGISTER_PROCESS_ROLE=agy-account-sync`. Supervise it independently.

## Data and identity

- `agy_synced_accounts`: local account ID, current/latest submission, owner,
  Submit Return ID, platform account ID, last successful sync and last error.
- `agy_account_snapshots`: timestamped cumulative CNY cost, input/output Tokens,
  five-hour/seven-day windows, observed AGY plan and observation cadence. Older
  snapshots retain a null plan after migration.
- `agy_account_post_submit_sync_jobs`: accepted-submit and confirmed-edit read requests, their
  current claim, attempt count, result and next observation time. Existing manual
  jobs remain readable and can finish, but new manual sync requests create no job.
- `agy_account_sync_states`: AGY's durable periodic schedule.

`remote_id` is the Submit Return ID and also the supplier website row ID.
`platform_account_id` is the website's `a1_id`, stored separately after a verified
read. A collection must match the Return ID, normalized account identity, an AGY
provider plan, and an already-known platform mapping. The observed plan may
differ from the original submitted plan. An unrecognized or ambiguous
response cannot silently rebind an account.

Submit acceptance stores the account projection and post-submit job in the same
local transaction. Post-submit work starts no earlier than ten seconds after
acceptance and makes five observations, including when an earlier observation
succeeded. These are reads, never repeat submissions. Existing accepted AGY
submissions are reconciled idempotently at migration/startup.

Confirmed webpage and API account edits create `source=edit` jobs in the same
transaction as the successful edit audit. `edit_audit_id` uniquely identifies
that operation, `submission_id` retains the current accepted binding, and
`submission_trigger_id` is null. They follow the same ten-second/five-observation
schedule as post-submit jobs. The worker validates the audit, account binding
and exact claim, and skips an old edit job superseded by a newer successful
edit. The edit request itself writes no account projection or fabricated
snapshot. See [AGY account editing](agy-account-edit.md).

## Collection and persistence

Only account submission uses `/supplier-account/api/openapi/agy/accounts`.
Synchronization reads the supplier website account endpoint with
`provider=agy&account_type=2`, using the existing website login configuration.
The AGY collector uses read-only website endpoints. The supplier serves AGY
status details through the same reason endpoints it uses for Claude.

Scheduled collection reads a bounded paginated inventory. Explicit manual sync
and post-submit/post-edit work use targeted reads. A failed inventory may retain only
complete pages that the collector explicitly marks safe; incomplete or
unvalidated records cannot become successful observations.

Before saving, a transaction locks and checks the current account identity and
accepted submission. Background job results also check the exact running job
claim. Manual sync checks the same account identity and accepted submission when
saving either a success or a failure; a changed binding or submission returns
HTTP 409 without writing the stale result. Older observations cannot clear a
newer error or overwrite newer status. A superseded job cannot finish or write
against a reclaimed attempt.
Same-account history is retained when the binding remains unchanged, including
when the current plan changes. Existing identity keys are not recalculated for
plan changes. Account lists, details, the edit dialog and startup reconciliation use the
latest successful snapshot with a plan, falling back to the accepted
submission's plan. An edit audit does not prematurely replace the displayed
plan. Editing preserves the existing identity key and original usage history.

The website's `extra.cpa_usage.cost` is in micro-CNY: divide by 1,000,000 before
storing `cost_total` with `currency=CNY`. Response DTOs derive USD using TK's
current configured CNY-per-USD rate. Missing values remain null; a valid zero
remains zero. Charts directly plot cumulative observations, split on missing
values, counter resets and long collection gaps, and preserve raw observations
when reducing the chart to a bounded number of points.

## Supplier error reasons

Scheduled and post-write reads save account status and usage without waiting
for a reason. The AGY worker checks for missing reasons on the latest successful
observation. It uses the verified website row ID in the following GET requests
under `/supplier-account/api/supplier/accounts/{supplier_record_id}`.

| Saved status | Endpoint |
| --- | --- |
| `login_failed`, `bound_failed`, `banned`, `offline` | `/claude-status-reason` |
| `sync_failed` | `/check-fail-reason` |

The worker uses a cached website session, honors supplier cooldowns and
yields to active or imminent AGY collection. Its Redis lease (45 seconds),
cursor and one-minute retry keys use the independent `agy-account-reasons:`
namespace. A round takes up to 25 seconds and considers up to 20 accounts.
Reads are serialized with a one-second gap and an eight-second timeout.
The next round starts ten seconds after the previous one finishes.

Before writing, TK rechecks the account binding, snapshot and status under
the account lock. Only `agy_account_snapshots.upstream_error_message` changes.
A null value means the reason has yet to be collected. An empty string means
the supplier returned no reason. Both empty and non-empty results carry over
while the account identity and exact status remain unchanged. Recovery or a
status change stops that inheritance. Historical observations are preserved.

Manual sync refreshes a supported reason even if a previous result exists.
If only that read fails, TK keeps the updated account data, retains any
same-state reason, and includes a warning in `data.message` for the caller.
The status popover displays saved data without requesting the supplier.

## Session-authenticated endpoints

Use `/tk-register/api/agy/accounts` for member scope and
`/tk-register/api/admin/agy/accounts` for administrator scope. Member requests
include recursive visible accounts and sort the viewer's own accounts first.
Administrator user-email search also includes descendant owners, with directly
matching owners first. IDs in these routes are TK's local AGY account IDs.

- `GET /`: `page`, `search`, `status`, and member `sources` filters; returns an
  account page with the same public shape used by Claude account lists.
- `GET /{id}?days=7|30|90`: account metadata, current snapshot, cumulative trend
  segments and first page of raw observations.
- `GET /{id}/snapshots?days=7|30|90&page=1&page_size=50`: raw snapshot page.
- `POST /{id}/sync`: requires the normal session CSRF token and completes one
  targeted website read within the HTTP request. Success returns HTTP 200 with
  `data.account` (the current `AccountDTO`), after persisting the observation.
  The browser applies the returned account directly; there is no manual job or
  polling. Supplier failures return a non-2xx response and preserve the last
  successful snapshot. Busy collection or changed account/submission returns
  HTTP 409. Post-submit and periodic background collection are unchanged.
- `GET /{id}/sync/{job_id}`: retained for existing background jobs; returns
  sanitized `job_id`, `account_id`, `status`, `message`, and `finished_at`.
  Pending/running status does not imply that the previous snapshot was refreshed.

The separate [account editor](agy-account-edit.md) supports metadata and
permitted credential and proxy changes.
