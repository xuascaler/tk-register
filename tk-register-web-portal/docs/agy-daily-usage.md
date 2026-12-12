# AGY daily usage

AGY stores one unadjusted supplier bill. Members and administrators read the same
bill for accounts they can access. No Claude Fable allocation or modified rows
are generated. AGY Accounts Overview aggregates the saved AGY bills and account
states, using its own summaries and background work.

## Collection and isolation

The `agy-account-sync` process runs AGY status collection, its independent
daily bill loop and AGY Overview summary generation. The web process owns
migrations and serves saved results.
AGY daily collection becomes due at **03:30 Asia/Shanghai** for the previous day;
Claude retains its 03:00 schedule. The loop checks durable work every 30 seconds
and recovers the latest seven due dates. Opening a page never queues collection.

`internal/supplier/agy_bill_export.go` downloads one complete day with
`start_ds=end_ds` from the supplier website's `/bill/claude-export` route, which
also contains AGY rows. The downloader and `internal/agybilling` XLSX parser are
independent of Claude's downloader/parser. Login sessions, supplier export
cooldowns and the Redis `bill-export:lease` coordination gate are shared.

The AGY job lease and shared download lease last **20 minutes**. The job is
claimed before attempting the download gate. A busy gate returns it to the queue
without consuming an attempt. The download gate is released when the request
finishes; the job lease protects parsing and database commits. Each account-day
transaction checks the job token and expiry, current identity, platform account
ID, and normalized email. A replaced or expired worker cannot write results or
finish a newer claim. The whole attempt still has a three-minute context timeout;
individual exports have a sixty-second request timeout.

## Storage

- `agy_daily_usage_jobs`: one vendor/date job, scheduling, attempts, lease, errors,
  account/review counts and completion time.
- `agy_account_usage_days`: one account/identity/date, successful collection time,
  last attempt and safe account mapping/collection error.
- `agy_account_daily_usages`: per-model input/output/cache-read/cache-write Token
  counts and `cost_cny`, linked to an account-day.

The platform account ID and normalized email identify a bill. A Submit Return ID
is not a billing identifier. Package changes preserve the existing account
identity and previous daily bills. An identity change excludes previous-life
records from current queries. Mapping conflicts affect only those accounts.

CNY amounts in the XLSX are already **yuan**, saved as `DECIMAL(30,8)`; they are
not divided by one million. Token counters are decimal strings and summed with
arbitrary-precision integers. USD is derived using the configured CNY-per-USD
exchange rate with exact decimal arithmetic and consistent per-model rounding.

The first successful account-day is retained. Retrying an interrupted download
does not add successful values again. Missing or failed days are unavailable,
not zero. A valid complete export without rows for a verified account is a
known zero day. A later failed attempt does not erase saved successful values.

## Account pages and API

`GET /tk-register/api/agy/accounts/:id/daily-usage` and the corresponding
`/api/admin/agy/accounts/:id/daily-usage` route use existing account visibility
checks. Optional `start_date` and `end_date` select at most 90 complete days,
ending no later than yesterday in Asia/Shanghai; the default is seven days.
Responses contain rows, coverage, exact Token strings, per-day/period amounts,
exchange rate, errors and `collection_time: "03:30"`.

The account detail retains its current overview, actions and cumulative trend.
The new daily area and Daily usage tab offer Yesterday / Last 7 days / Last 30
days, five chart metrics, and paginated daily details. Model filtering and model
columns follow the AGY website setting below. The full
tab also accepts a custom date range. All selections query saved local bills;
there are no separate seven-day or thirty-day result caches.

`POST /tk-register/api/v1/vendors/tk-register-0/agy/accounts/daily-usage` accepts
`username`, 1–100 `accounts`, and one `date`, using `accounts:read`. It only reads
the token owner's directly owned AGY accounts and has an independent per-user
limit of 60 requests/minute. It returns totals from the sole AGY dataset;
per-model costs follow the independent AGY API setting below. The in-app API
documentation includes parameters, cURL, responses and
errors. Valid empty bills return `ok` and zero; unavailable bills return
`no_data` and null; missing and inaccessible accounts both return `not_found`.

## Overview and visibility settings

Config → Overview contains two independent AGY switches, both disabled by default:

- `agy_user_overview_model_costs_enabled`: shows model filters, model costs and
  model-level usage on personal Overview and Daily usage pages. When disabled,
  account status, total amounts and aggregate daily charts remain available.
  Administrative AGY pages always retain model details.
- `agy_api_user_overview_model_costs_enabled`: includes `accounts[].models` and
  `model_totals` in the AGY daily usage API. When disabled, those fields are
  omitted and `model_costs_enabled` is false; account and summary totals remain.

Neither switch changes a Claude setting or the underlying saved bill.
`model_usage_source` remains specific to Claude; AGY has no adjusted/raw selector.

Personal Overview uses the existing recursive member scope: each direct member
includes their descendants. Management Overview groups accounts by actual owner
using an independent source selection. Dates default to All time, with day,
seven-day and thirty-day presets; management also supports custom complete days.
Selected models only filter billing data, never account counts or statuses.
Known zero bills display zero; dates without successful collection remain gaps.
Historical successful AGY bills before the TK submission date remain included.

Overview reads `/api/agy/accounts/overview` or
`/api/admin/agy/accounts/overview`. All-source preset reads use saved AGY summaries;
source subsets and management custom dates aggregate locally. Reads never fetch
supplier bills or create collection jobs. Only a pending membership-summary
refresh enables temporary ten-second polling; ordinary pages do not poll.

## Explicit historical backfill

After migrations, an operator can enqueue the latest 30 due days once:

```sh
docker exec -e TK_REGISTER_PROCESS_ROLE=agy-daily-backfill \
  -e TK_REGISTER_AGY_DAILY_BACKFILL_DAYS=30 \
  tk-register /usr/local/bin/tk-register-server
```

This command only seeds missing jobs, with unique vendor/date keys, and preserves
existing job results. It does not download synchronously or run on ordinary
startup. The AGY worker processes the queue newest first, with the normal export
gate, cooldown and retry handling. The 30-day selector may show partial coverage
until this backfill finishes. Failed exhausted jobs require operator review;
opening or refreshing a page does not reset them.
