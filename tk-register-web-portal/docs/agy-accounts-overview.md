# AGY Accounts Overview

AGY Overview uses the existing Accounts layout and chart controls with independent
AGY endpoints, summaries, settings and background work. AGY has one saved supplier
bill dataset. There is no Fable allocation or Raw/Modified selection.

## Pages, endpoints and scopes

The personal page is `#/accounts?organization=agy`; management uses
`#/account-pool/accounts?organization=agy`. Both default to Overview and All time.
Switching to Account list preserves that workspace's Source selection. Existing
account detail actions, account sync, and account-list navigation remain separate.

The session-authenticated routes are:

| Method and route | Purpose |
| --- | --- |
| `GET /tk-register/api/agy/accounts/overview` | Personal Overview for the viewer and their visible member tree |
| `GET /tk-register/api/admin/agy/accounts/overview` | Administrator Overview across users |
| `GET /tk-register/api/admin/agy/accounts/overview/sources` | Administrator source choices |

Personal source choices use the existing `/tk-register/api/members/sources`
endpoint and recursive visibility rules. `myself` contains only the viewer's own
accounts. Each direct member contains their own accounts and those of their
sub-users. For A → B → C, A sees B and C together under B. Descendant identities
are not exposed through separate personal source rows.

Management has an independent Source selection. It groups accounts by their
actual owner: A, B and C each have a separate row containing only their own
accounts. The current administrator is labeled `myself`; other users are labeled
with their email. Users without AGY accounts remain selectable. Every account is
counted once. These management routes require an administrator browser session;
personal API tokens do not grant management access.

Overview accepts `sources=all` (or omitted), `sources=none`, or comma-separated
source identifiers. Presets are `period=day|week|month|all_time`. Personal requests
default to `all_time`. For one completed calendar day, use
`GET /tk-register/api/agy/accounts/overview?date=2026-12-05&sources=all`.
The personal endpoint accepts one `date` in YYYY-MM-DD format from 1970-01-01
through yesterday. Omit `period`, `range`, `start_date` and `end_date` when using
`date`. Only management accepts custom ranges via `start_date` and `end_date`,
ending no later than yesterday. The UI explicitly
requests `all_time` initially. A bare management endpoint request defaults to
`week`. `range=all` is accepted for All time. A preset cannot be combined with
custom dates. When model details are allowed, `models=all`, `models=none`, or a
comma-separated selection is supported. The UI filters its loaded model rows
locally.

All date boundaries use Asia/Shanghai. Day means yesterday; week and month mean
seven and thirty complete days ending yesterday. All time begins at the earliest
successful bill for the selected sources and current account identities. Saved
AGY bills from before submission remain eligible. Account counts and statuses
follow Source only, while spend and usage also follow date/model selection.
Overview spend is the sum of saved daily bills, not the lifetime cumulative
amount displayed elsewhere on the account page.

## Independent visibility settings

Config → Overview contains these two rows in the existing settings table. Both
are boolean settings with default `false`, using the existing Save changes action:

| Key | Effect |
| --- | --- |
| `agy_user_overview_model_costs_enabled` | Enables model filters, costs and usage details on personal AGY Overview and account Daily usage pages |
| `agy_api_user_overview_model_costs_enabled` | Includes per-model costs in the AGY Daily usage API |

With the website switch off, personal responses omit per-model rows and costs.
The page retains account counts, status totals, spend, daily aggregate Token
counts, and the total usage chart. Model selection is unavailable. Personal
Overview offers the same four presets and single-date picker with either switch
position. Selecting a preset applies it immediately. A specific date takes
effect on Apply. Cancel keeps the previous selection. Management
always retains model details, regardless of this switch. An administrator viewing
a personal page still follows the personal switch.

The API switch applies to
`POST /tk-register/api/v1/vendors/tk-register-0/agy/accounts/daily-usage`.
When disabled, `model_costs_enabled` is false and `accounts[].models` and
`model_totals` are omitted. Account and summary amounts remain available. This
switch is independent of the website switch. See [AGY daily usage](agy-daily-usage.md)
for the underlying bill collection and API contract.

The switches are checked when responding, including when reading cached
summaries. They neither remove bills nor require summary regeneration. Claude's
`user_overview_model_costs_enabled`, `api_user_overview_model_costs_enabled`, and
`model_usage_source` remain independent; selecting Claude Raw does not lock or
change either AGY switch.

## Four persisted preset summaries

`agy_overview_summaries` stores one record per viewer, view type (personal or
administrative), and period (`day`, `week`, `month`, `all_time`). Each record
contains the actual date range, generation time, membership visibility version,
batch ID, account-data timestamp and versioned payload. A viewer's four periods
are calculated from one consistent database snapshot and published atomically.

Summary payloads retain precise decimal CNY amounts and integer Token strings.
They do not freeze USD conversion: reads use the current exchange rate and the
existing pure billing projection to reconcile displayed totals. AGY money is
already in CNY yuan and is not divided by one million.

All-source preset requests read the saved summary. They do not generate work,
download supplier bills, or fall back to scanning the billing tables when the
summary is missing. Presets with source subsets and management custom dates aggregate saved
local AGY records on demand. Changing only model selection can reuse an
all-source preset. Source data comes from `agy_synced_accounts`,
`agy_account_usage_days` and `agy_account_daily_usages`, matched to the account's
current `identity_key`.

Missing summaries return `summary_available: false`; the page shows unavailable
values and an empty chart. A valid saved summary returns `summary_available: true`,
`summary_generated_at` and `summary_period`. Its actual saved dates and timestamp
remain visible even if the latest daily build has not finished. Successful empty
bills are zero; dates without successful collection remain missing and produce
chart gaps. One account's mapping failure does not turn missing usage into zero.

## Personal single-date cache

`agy_overview_daily_summaries` stores a row per viewer and billing date, with
coverage, amounts and Token counts grouped by visible source and model. A personal
build collects these rows during the existing All time scan and publishes them
in the same transaction as the four presets. It updates corrected dates, keeps
unchanged rows, and removes obsolete dates. The cutoff date always has a row,
even for a viewer with no bills, to mark a completed build.

Single-date requests read this cache for all source selections. The response
uses `summary_period=date` and sets both date fields to the requested day.
The latest personal day preset supplies account statuses and counts. Amounts
and Token counts reflect only the selected date. Current visibility, model
settings and exchange rates still apply. Missing coverage shows a dash and
a successful empty bill shows zero. An unpublished or invalidated cache returns
`summary_available: false`. Requests never trigger billing or rebuild work.

On upgrade, the AGY worker uses idle passes under the summary lease to populate
history for personal presets missing their cutoff row. It reads local bills
through each saved cutoff and skips completed viewers on restart. This leaves
management presets, scheduled billing jobs and Claude data untouched.

## AGY summary worker

The `agy-account-sync` process runs a separate AGY summary loop alongside its
existing status and daily-bill loops. It checks work every 30 seconds. Daily bill
collection is due at **03:30 Asia/Shanghai**; once the current due bill job succeeds,
its `agy_daily_usage_jobs.overview_state` becomes `pending`. Summary generation
therefore runs after bill completion, rather than exactly at 03:30.

The loop generates a personal view for every user and a management view for each
administrator. It uses the independent Redis key suffix
`agy-overview-summary:lease`, with a **35-minute** coordination lease, a
**30-minute** batch timeout, and a **90-second** per-view timeout. These are summary
limits, separate from bill-download/task leases. Publishing checks the daily-job
claim, expiry and membership version. An old worker cannot publish after its
claim expires or replace a summary for a newer billing date.

Daily summary failures are recorded on the AGY billing job and are not retried.
Previous successful summaries remain available; other users can still complete.
An expired running claim becomes failed. The next daily bill creates a new
follow-up. Historical backfill does not rebuild all four summaries for every old
bill. Initial schema setup queues the latest existing successful bill once and
marks older uninitialized jobs skipped; it does not reset completed or failed
summary attempts on restart.

## Membership refresh and browser polling

Membership invalidation also upserts a separate durable request into
`agy_overview_refresh_requests` for each affected personal viewer. Requests
coalesce by user and carry the visibility version. This does not change Claude's
existing refresh queue or its processing.

An old personal summary with a different membership version is unavailable.
If an AGY refresh request is pending, the Overview response includes
`summary_refreshing: true`. Only then does the AGY Overview page query the local
Overview endpoint again after **10 seconds**. It repeats while that flag remains
true and stops when the refresh completes, the page unmounts, or the response no
longer requests polling. This is not an account-status or supplier-bill sync.
Ordinary Overview responses do not poll.

The summary loop processes one membership request per pass before daily work.
A successful personal build removes the matching request. Failure preserves it
and delays another attempt by one minute; a newer membership change is not
cleared by an older build. Membership refresh and daily publication share the
AGY coordination gate. Administrative grouping does not depend on recursive
membership and has no membership-refresh polling requirement.

## Claude isolation and maintenance checks

AGY uses independent summary tables, refresh requests, billing job state,
coordination key and worker loop. It never reads Claude billing tables or invokes
Claude's allocation or summary workers. Shared pieces are existing identity and
visibility infrastructure, response DTOs, pure money/Token projection helpers,
and display/date/chart components. AGY owns its Overview request component and
routes. Claude's existing schedule, data-source rules, API behavior and UI
implementation remain unchanged.

Relevant code is in `server/agy_accounts_overview.go`,
`server/agy_overview_summary_worker.go`, `server/internal/core/agy_accounts_overview.go`,
`server/internal/core/agy_overview_summaries.go`,
`server/internal/core/agy_overview_daily.go`, `src/agy/AgyOverviewDateFilter.tsx`
and `src/agy/AgyAccountsOverview.tsx`. The AGY worker startup is
`server/agy_account_process.go`.

Frontend checks are `npm test`, `npm run build`, and these browser suites:
`tests/agy-overview.acceptance.mjs`, `tests/agy-accounts.integration.mjs`,
`tests/agy-i18n.integration.mjs`, and `tests/agy-docs.integration.mjs`.
Backend checks run from `server` with `go test ./...`.
