# AGY account editor

AGY account details expose **Edit account** before **Update Auth JSON**, in both
Chinese and English. Email, registration region and an existing registration
date are read-only. A legacy account with no registration date has an empty
required date input for its actual date, never a default of today. The editor
supports plan, start/end date and remark, plus optional Auth JSON and proxy
changes. Claude routes, storage and UI behavior are unchanged.

## Session endpoints

- `GET /tk-register/api/agy/accounts/{local_id}/edit`
- `POST /tk-register/api/agy/accounts/{local_id}/edit`
- Administrator equivalents use `/tk-register/api/admin/agy/accounts/...`.

The member endpoint requires account ownership; the administrator endpoint
requires an active administrator session. POST uses the existing session CSRF
protection. These browser-session endpoints keep their existing authentication. The public
[AGY edit API](agy-account-edit-api.md) uses a personal token and optional fields;
both entry points dispatch through the same edit service.

GET fills the form from local records only. It returns current metadata, an
opaque `revision`, credential-editability flags and a masked proxy. It never
returns stored Auth JSON or proxy credentials and never queries the supplier.

POST requires `revision`, `plan`, `plan_start_time`, `plan_end_time`, and `remark`.
`register_time` is preserved when already saved and omitted; when missing,
supply the actual date before saving. An existing date cannot be changed.
All resulting dates must satisfy `register_time <= plan_start_time < plan_end_time`.
Missing registration dates return `400 REGISTRATION_DATE_REQUIRED` without
sending a supplier write. GET remains compatible with legacy empty dates.
Optional `auth_json` is a non-empty JSON object (or encoded JSON string), limited
to 1 MiB; omission or a blank string preserves current credentials. Optional
`proxy_url` distinguishes omission (keep), a complete URL (replace), and an empty
string (remove/use a direct connection). Other read-only fields, duplicate keys and
unknown fields are rejected. An unchanged form cannot be submitted.

Only currently supported plans are accepted. Historical plans remain readable.
Credentials and proxy are editable before a platform account is assigned, or
when the saved account status is banned, offline or login failed. Metadata can
still be edited in other states; the supplier validates the final write.

## Local values and history

Metadata comes from the latest successful `agy_account_edit_audits` row for the
current binding, falling back to the accepted submission. The plan shown by the editor, account list and detail page comes from the
latest successful snapshot with a plan, falling back to the accepted submission.
A successful edit audit does not prematurely change this displayed plan. The
public API merges omitted fields with the latest confirmed local edit values,
so a second partial edit does not discard the first while sync is pending. Auth JSON and
proxy state use their latest successful audit, falling back to the encrypted
submission only when no applicable audit exists. An explicitly cleared remark
or proxy remains cleared.

Each dispatched edit appends an edit audit containing full before/after metadata
and the result. Replaced Auth JSON appends an encrypted auth audit; a replaced
or removed proxy appends an encrypted proxy audit. Unchanged credentials/proxy
do not create child audits. On confirmed success, child records, the edit outcome and a unique post-edit
synchronization job are committed in one local transaction. Existing submissions, audits and usage snapshots are retained.

Changing a plan preserves the local ID, Return ID, platform ID, identity key and
submission association. Scheduled/manual AGY collections record the observed
plan without requiring equality to the historical submitted plan. Startup
reconciliation uses the snapshot-first plan precedence.

## Write and failure behavior

The server sends one supplier website PUT addressed by the stored Return ID. It
does not read the supplier account to refill the form. Unchanged Auth JSON and
proxy are omitted from the request. AGY edits share the existing AGY credential
and sync leases; Claude's lease is separate.

Ownership, binding and the form revision are rechecked immediately before the
write. A stale form returns `ACCOUNT_CHANGED`; the user can reload its current
values. Supplier rejection preserves the previous effective local values.
An uncertain write result is recorded as `unknown` and is never automatically
replayed. A previous unknown or abandoned pending edit blocks further edits
until its upstream result is reviewed; there is no automatic resolution UI.

Success saves the edit audit and queues a targeted job in
`agy_account_post_submit_sync_jobs`, using `source=edit` and the unique
`edit_audit_id`. The job retains the current submission and account identity;
`submission_trigger_id` is null so it cannot collide with the original Submit
job. The edit handler does not directly update `agy_synced_accounts`.

The independent AGY worker starts no earlier than ten seconds after success and
makes up to five observations, normally ten seconds after the previous round.
It records real supplier snapshots and updates the account projection. A newer
successful edit supersedes an older edit job. The five-minute periodic schedule
continues. Sync failure retains prior good data and does not undo edit success.

The normal response includes `updated: true`, `local_saved: true`,
`refresh_status: queued`, and `sync_job_id`. The UI says the edit succeeded and
synchronization is queued. Saved account details can still contain old data.
If the supplier accepted the edit but local saving or task confirmation failed,
HTTP 200 returns `refresh_status: unconfirmed` and `sync_job_id: null`. The UI
warns without resending; a definite upstream acceptance must not become an
automatically repeated edit.

## Verification

Tests cover local-only form reads, ownership/admin/CSRF boundaries, stale forms,
shared leases, a single upstream PUT, unknown-result handling, encrypted child
audits, proxy removal, old-schema migration and plan/history preservation.
The opt-in `TestAGYAccountEditBrowserFixture` serves a local test account with a
fake upstream for browser verification; it is skipped in ordinary test runs.
