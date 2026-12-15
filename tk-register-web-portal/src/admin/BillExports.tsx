import { t, translateMessage } from '../i18n';
import { AlertCircle, Check, ChevronDown, Download, FileSpreadsheet, LoaderCircle, Network, Search, Users, X } from 'lucide-react';
import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent } from 'react';
import { APIError, errorMessage, request } from '../api';
import Select from '../submissions/Select';
import OrganizationSelect from '../agy/OrganizationSelect';
import type { Organization } from '../agy/types';
import { dateTime, Empty } from '../submissions/shared';
import { ErrorNotice, Loading } from '../ui';
import { Pagination } from './shared';
import type { AdminUser, Page } from './types';
import { billExportPath, billExportOrganization, billExportUsers, sameBillExportUsers, toggleBillExportUser, beijingDate, billAmount, billResultLabel, billSubmittedTime, exportDateError, exportRunning, offsetDate, type BillExportJob, type BillExportResults, type BillExportReview, type BillExportSource, type BillExportSummary, type BillExportUser, type BillExportView } from './bill-exports';
import './bill-exports.css';

function UsersPicker({ value, onChange, disabled, invalid }: {
  value: BillExportUser[]; onChange: (value: BillExportUser[]) => void; disabled: boolean; invalid: boolean;
}) {
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const [search, setSearch] = useState('');
  const [query, setQuery] = useState('');
  const [open, setOpen] = useState(false);
  const [items, setItems] = useState<AdminUser[]>([]);
  const [page, setPage] = useState(1);
  const [total, setTotal] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);
  const [allUsers, setAllUsers] = useState<BillExportUser[] | null>(null);
  const [allError, setAllError] = useState('');
  const [allAttempt, setAllAttempt] = useState(0);
  const selectedIDs = new Set(value.map(user => user.id));
  const allSelected = !!allUsers?.length && sameBillExportUsers(value, allUsers);
  // Fetch one complete, minimal snapshot independently of the paginated search.
  // Loading it never changes the selection; All is enabled only when it is ready.
  useEffect(() => {
    if (!open || disabled) return;
    const controller = new AbortController();
    setAllUsers(null); setAllError('');
    request<{ items: BillExportUser[] }>('/admin/bill-exports/users', { signal: controller.signal })
      .then(result => { if (!controller.signal.aborted) setAllUsers(result.items); })
      .catch(cause => { if (!controller.signal.aborted) setAllError(errorMessage(cause)); });
    return () => controller.abort();
  }, [open, disabled, allAttempt]);
  useEffect(() => {
    const timer = window.setTimeout(() => { setQuery(search.trim()); setPage(1); }, 250);
    return () => window.clearTimeout(timer);
  }, [search]);
  useEffect(() => {
    if (!open || disabled || query !== search.trim()) return;
    const controller = new AbortController();
    setBusy(true); setError('');
    request<Page<AdminUser>>(`/admin/users?${new URLSearchParams({ search: query, page: String(page) })}`, { signal: controller.signal })
      .then(result => {
        if (controller.signal.aborted) return;
        setItems(previous => page === 1 ? result.items : [...previous, ...result.items.filter(item => !previous.some(saved => String(saved.id) === String(item.id)))]);
        setTotal(result.total);
      })
      .catch(cause => { if (!controller.signal.aborted) { setError(errorMessage(cause)); if (page === 1) setItems([]); } })
      .finally(() => { if (!controller.signal.aborted) setBusy(false); });
    return () => controller.abort();
  }, [open, query, search, page, attempt, disabled]);
  useEffect(() => {
    if (disabled) setOpen(false);
    else if (open) input.current?.focus();
  }, [open, disabled]);
  useEffect(() => {
    const outside = (event: Event) => { if (event.target instanceof Node && !root.current?.contains(event.target)) setOpen(false); };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('focusin', outside);
    return () => { document.removeEventListener('pointerdown', outside); document.removeEventListener('focusin', outside); };
  }, []);
  function close() { setOpen(false); trigger.current?.focus(); }
  function keys(event: KeyboardEvent<HTMLDivElement>) {
    if (event.key === 'Escape' && open) { event.preventDefault(); event.stopPropagation(); close(); }
    if (open && event.key === 'Enter' && event.target instanceof HTMLInputElement) event.preventDefault();
    if (event.target === input.current && event.key === 'ArrowDown') {
      event.preventDefault(); root.current?.querySelector<HTMLInputElement>('.bill-user-option input:not(:disabled)')?.focus();
    }
  }
  return <>
    <div className='bill-user-picker' ref={root} onKeyDown={keys}>
      <label id='bill-export-users-label' htmlFor='bill-export-users'>{t("Users")}</label>
      <button ref={trigger} id='bill-export-users' type='button' className='bill-users-trigger' disabled={disabled} aria-labelledby='bill-export-users-label' aria-haspopup='dialog' aria-expanded={open && !disabled} aria-controls='bill-user-menu' aria-invalid={invalid} onClick={() => setOpen(previous => !previous)}><Users aria-hidden='true' /><span>{value.length ? t(value.length === 1 ? '{{count}} user selected' : '{{count}} users selected', { count: value.length }) : t("Select users")}</span><ChevronDown aria-hidden='true' /></button>
      {/* Keep pointer focus inside the menu until a label activates its checkbox. */}
      {open && !disabled && <div className='bill-user-menu' id='bill-user-menu' role='dialog' tabIndex={-1} aria-label={t("Select users")}>
        <div className='bill-user-search'><Search aria-hidden='true' /><input ref={input} id='bill-user-search' type='search' autoComplete='off' spellCheck={false} autoCapitalize='none' aria-label={t("Search user email")} placeholder={t("Search user email")} value={search} onChange={event => { setSearch(event.target.value); setItems([]); setBusy(true); }} /></div>
        <div className='bill-user-actions'>
          <span>{allUsers ? t('All users ({{count}})', { count: allUsers.length }) : t('All users')}</span>
          <div><button type='button' disabled={!allUsers?.length || allSelected} aria-label={t('Select all users')} title={t('Select all users, including users outside the search results.')} onClick={() => { if (allUsers) onChange(allUsers); }}>{!allUsers && !allError && <LoaderCircle className='spin' aria-hidden='true' />}{t('All', { context: 'billExportUsers' })}</button><button type='button' disabled={!value.length} onClick={() => onChange([])}>{t('Clear')}</button></div>
        </div>
        {allError && <div className='bill-user-message'><span role='alert'>{t('Could not load all users.')} {allError}</span><button type='button' className='text-button' onClick={() => setAllAttempt(v => v + 1)}>{t('Reload all users')}</button></div>}
        <div className='bill-user-options' aria-busy={busy}>
          {items.map(item => {
            const selected = selectedIDs.has(String(item.id));
            return <label className='bill-user-option' key={item.id}><input type='checkbox' checked={selected} aria-label={item.email} onChange={() => onChange(toggleBillExportUser(value, { id: String(item.id), email: item.email }))} /><span>{item.email}<small>{t("User #")}{item.id}</small></span></label>;
          })}
          {busy ? <p className='bill-user-message' role='status'><LoaderCircle className='spin' aria-hidden='true' />{t("Loading users…")}</p> : error ? <div className='bill-user-message'><span role='alert'>{error}</span><button type='button' className='text-button' onClick={() => setAttempt(v => v + 1)}>{t("Try again")}</button></div> : !items.length ? <p className='bill-user-message'>{t("No matching users.")}</p> : items.length < total ? <button type='button' className='bill-users-more' onClick={() => setPage(v => v + 1)}>{t("Load more users")}</button> : null}
        </div>
        <div className='bill-user-menu-footer'><span aria-live='polite'>{t('{{count}} selected', { count: value.length })}</span><button type='button' onClick={close}>{t("Done")}</button></div>
      </div>}
    </div>
    {!!value.length && <div className='bill-selected-users'><div className='bill-user-chips' aria-label={t("Selected users")}>{value.map(user => <span className='bill-user-chip' key={user.id}><span>{user.email}</span><button type='button' disabled={disabled} aria-label={t('Remove {{email}}', { email: user.email })} onClick={() => { onChange(value.filter(item => item.id !== user.id)); trigger.current?.focus(); }}><X aria-hidden='true' /></button></span>)}</div><button type='button' className='bill-users-clear' disabled={disabled} onClick={() => { onChange([]); setOpen(true); }}>{t("Clear all")}</button></div>}
  </>;
}

const viewNames: Record<BillExportView, string> = { summary: 'Account summary', details: 'Bill details', review: 'Needs review' };
const phaseNames: Record<string, string> = { queued: 'Queued', fetching: 'Reading bills', filtering: 'Preparing export', completed: 'Ready', failed: 'Failed', expired: 'Expired' };

function billSourceLabel(job: BillExportJob) {
  if (!job.model_usage_source) return '';
  return job.model_usage_source === 'raw' ? t(' · Raw') : t(' · Cache');
}

function ExportResults({ job, view, onView }: { job: BillExportJob; view: BillExportView; onView: (view: BillExportView) => void }) {
  const jobPath = billExportPath(billExportOrganization(job), job.id);
  const [result, setResult] = useState<BillExportResults | null>(null);
  const [resultView, setResultView] = useState(view);
  const [page, setPage] = useState(1);
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);
  useEffect(() => { setPage(1); setResult(null); }, [view, jobPath]);
  useEffect(() => {
    const controller = new AbortController();
    setBusy(true); setError(''); setResult(null);
    request<BillExportResults>(`${jobPath}/results?${new URLSearchParams({ view, page: String(page) })}`, { signal: controller.signal })
      .then(value => { if (!controller.signal.aborted) { setResult(value); setResultView(view); } })
      .catch(cause => { if (!controller.signal.aborted) setError(errorMessage(cause)); })
      .finally(() => { if (!controller.signal.aborted) setBusy(false); });
    return () => controller.abort();
  }, [jobPath, view, page, attempt]);
  function changeView(value: BillExportView) { setPage(1); onView(value); }
  function tabKey(event: KeyboardEvent<HTMLButtonElement>, index: number) {
    const views = Object.keys(viewNames) as BillExportView[];
    const next = event.key === 'ArrowRight' ? (index + 1) % views.length : event.key === 'ArrowLeft' ? (index + views.length - 1) % views.length : event.key === 'Home' ? 0 : event.key === 'End' ? views.length - 1 : -1;
    if (next < 0) return;
    event.preventDefault(); changeView(views[next]); document.getElementById(`bill-tab-${views[next]}`)?.focus();
  }
  return <div className='bill-result-data'>
    <div className='tabs bill-result-tabs' role='tablist' aria-label={t("Export results")}>{(Object.keys(viewNames) as BillExportView[]).map((name, index) => <button id={`bill-tab-${name}`} key={name} type='button' role='tab' aria-selected={view === name} aria-controls='bill-result-panel' tabIndex={view === name ? 0 : -1} onKeyDown={event => tabKey(event, index)} onClick={() => changeView(name)}>{t(viewNames[name])}<span className={`tab-count ${name === 'review' && job.review_account_count ? 'bill-review-count' : ''}`}>{name === 'summary' ? job.summary_count : name === 'details' ? job.row_count : job.review_account_count}</span></button>)}</div>
    <div id='bill-result-panel' role='tabpanel' aria-labelledby={`bill-tab-${view}`} aria-busy={busy}>
      <ErrorNotice>{error}</ErrorNotice>
      {busy || (result !== null && resultView !== view) ? <Loading label={t('Loading {{name}}…', { name: t(viewNames[view]).toLowerCase() })} /> : error ? <button type='button' className='button secondary bill-result-retry' onClick={() => setAttempt(v => v + 1)}>{t("Try again")}</button> : result && <>
        {!result.items.length ? <Empty title={view === 'review' ? t("No accounts need review") : t("No bill records")}>{view === 'review' ? t("This export contains no accounts flagged for review.") : t("No bill rows are available for these accounts and dates.")}</Empty> : <div className='admin-table-wrap bill-table-wrap'>
          {view === 'summary' ? <table className='admin-table bill-summary-table'><caption className='sr-only'>{t("Selected accounts and their owners’ billing summary")}</caption><thead><tr><th scope='col'>{t("Username")}</th><th scope='col'>{t("Account / plan")}</th><th scope='col'>{t("Platform ID")}</th><th scope='col' title={t("Latest submission time when this export was requested, in Beijing time")}>{t("Submitted")}</th><th scope='col'>{t("Bill rows")}</th><th scope='col'>{t("Amount (CNY)")}</th><th scope='col'>{t("Result")}</th></tr></thead><tbody>{(result.items as BillExportSummary[]).map((item, index) => <tr key={`${item.account}-${index}`}><td data-label={t("Username")} className='bill-username'>{item.username || '—'}</td><td className='admin-primary-cell' data-label={t("Account / plan")}><span className='bill-account-email'>{item.account}</span><span className='admin-cell-note'>{item.plan}</span></td><td data-label={t("Platform ID")}>{item.platform_account_id || '—'}</td><td data-label={t("Submitted (Beijing)")} className='bill-submitted-time'>{billSubmittedTime(item.latest_submitted_at)}</td><td data-label={t("Bill rows")} className='bill-number'>{item.row_count}</td><td data-label={t("Amount (CNY)")} className='bill-number bill-amount'>{billAmount(item.amount_cny)}</td><td data-label={t("Result")}><span className={`bill-result-label ${item.status === 'needs_review' ? 'is-review' : item.status === 'matched' ? 'is-matched' : ''}`}>{t(billResultLabel(item))}</span>{item.reason && <span className='admin-cell-note'>{translateMessage(item.reason)}</span>}</td></tr>)}</tbody></table>
            : view === 'details' ? <table className='bill-details-table'><caption className='sr-only'>{t("Bill details for the selected accounts, in CNY")}</caption><thead><tr>{result.columns?.map((column, index) => <th scope='col' key={`${column}-${index}`}>{column}</th>)}</tr></thead><tbody>{(result.items as string[][]).map((row, index) => <tr key={index}>{row.map((cell, column) => <td key={column}>{cell || '—'}</td>)}</tr>)}</tbody></table>
              : <table className='admin-table bill-review-table'><caption className='sr-only'>{t("Accounts flagged for review")}</caption><thead><tr><th scope='col'>{t("Username")}</th><th scope='col'>{t("Account")}</th><th scope='col'>{t("Platform ID")}</th><th scope='col'>{t("Reason")}</th></tr></thead><tbody>{(result.items as BillExportReview[]).map((item, index) => <tr key={`${item.account}-${index}`}><td data-label={t("Username")} className='bill-username'>{item.username || '—'}</td><td className='admin-primary-cell' data-label={t("Account")}><span className='bill-account-email'>{item.account}</span></td><td data-label={t("Platform ID")}>{item.platform_account_id || '—'}</td><td data-label={t("Reason")}>{translateMessage(item.reason)}</td></tr>)}</tbody></table>}
        </div>}
        <Pagination data={result} noun={view === 'details' ? 'bill row' : 'account'} busy={busy} onPage={setPage} />
      </>}
    </div>
  </div>;
}

export default function BillExports({ isSuperAdmin }: { isSuperAdmin: boolean }) {
  const today = beijingDate();
  const [users, setUsers] = useState<BillExportUser[]>([]);
  const [start, setStart] = useState(offsetDate(today, -6));
  const [end, setEnd] = useState(today);
  const [includeSubUsers, setIncludeSubUsers] = useState(false);
  const [organization, setOrganization] = useState<Organization>('claude');
  const [sources, setSources] = useState<Record<Organization, BillExportSource>>({ claude: 'raw', agy: 'raw' });
  const source = sources[organization];
  const [job, setJob] = useState<BillExportJob | null>(null);
  const [creating, setCreating] = useState(false);
  const [downloading, setDownloading] = useState(false);
  const [error, setError] = useState('');
  const [pollError, setPollError] = useState('');
  const [downloadError, setDownloadError] = useState('');
  const [validation, setValidation] = useState(false);
  const [pollAttempt, setPollAttempt] = useState(0);
  const [view, setView] = useState<BillExportView>('summary');
  const pending = useRef<AbortController | null>(null);
  const downloadingRequest = useRef<AbortController | null>(null);
  const submitting = useRef(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; pending.current?.abort(); downloadingRequest.current?.abort(); };
  }, []);
  const running = exportRunning(job);
  useEffect(() => {
    if (!job || !running) return;
    const id = job.id;
    const controller = new AbortController();
    let timer = 0;
    let failures = 0;
    setPollError('');
    const poll = async () => {
      try {
        const latest = await request<BillExportJob>(billExportPath(organization, id), { signal: controller.signal });
        if (controller.signal.aborted) return;
        if (latest.id !== id || billExportOrganization(latest) !== organization) {
          setPollError('The export does not match the selected organization.');
          return;
        }
        failures = 0; setPollError(''); setJob(latest);
        if (exportRunning(latest)) timer = window.setTimeout(poll, 2000);
      } catch (cause) {
        if (controller.signal.aborted) return;
        failures += 1;
        if (failures >= 3) setPollError(errorMessage(cause));
        else timer = window.setTimeout(poll, failures * 3000);
      }
    };
    timer = window.setTimeout(poll, 1000);
    return () => { controller.abort(); window.clearTimeout(timer); };
  }, [job?.id, running, pollAttempt, organization]);
  function changed() { setError(''); setValidation(false); }
  function changeOrganization(next: Organization) {
    changed();
    setOrganization(next);
    setJob(null);
    setView('summary');
    setPollError('');
    setDownloadError('');
  }
  function shortcut(days: number, yesterday = false) {
    changed(); const last = yesterday ? offsetDate(today, -1) : today; setEnd(last); setStart(offsetDate(last, -(days - 1)));
  }
  async function generate(event: FormEvent) {
    event.preventDefault();
    if (submitting.current) return;
    setValidation(true); setError(''); setDownloadError('');
    const problem = exportDateError(start, end);
    if (!users.length || problem) { setError(!users.length ? 'Select at least one user.' : problem); return; }
    submitting.current = true; setCreating(true);
    downloadingRequest.current?.abort(); setDownloading(false);
    const controller = new AbortController(); pending.current = controller;
    try {
      const result = await request<BillExportJob>(billExportPath(organization), { method: 'POST', body: { user_ids: users.map(user => user.id), start_date: start, end_date: end, include_sub_users: includeSubUsers, ...(isSuperAdmin ? { model_usage_source: source } : {}) }, signal: controller.signal });
      if (controller.signal.aborted) return;
      if (billExportOrganization(result) !== organization) {
        setJob(null);
        setError('The export does not match the selected organization.');
        return;
      }
      setJob(result); setView('summary'); setValidation(false); setPollError('');
    } catch (cause) { if (!controller.signal.aborted) setError(errorMessage(cause)); }
    finally { submitting.current = false; if (mounted.current) setCreating(false); }
  }
  async function download() {
    if (!job || job.status !== 'completed' || downloading) return;
    const controller = new AbortController(); downloadingRequest.current = controller; setDownloading(true); setDownloadError('');
    try {
      const response = await fetch(`/tk-register/api${billExportPath(billExportOrganization(job), job.id)}/download`, { credentials: 'same-origin', cache: 'no-store', signal: controller.signal });
      if (!response.ok) {
        const body = await response.json().catch(() => null);
        if (response.status === 401) window.dispatchEvent(new Event('tk-session-expired'));
        throw new APIError(body?.message || 'The export could not be downloaded. Please try again.', response.status);
      }
      const blob = await response.blob();
      if (controller.signal.aborted) return;
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url; link.download = job.download_filename;
      document.body.appendChild(link); link.click(); link.remove(); window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    } catch (cause) { if (!controller.signal.aborted) setDownloadError(errorMessage(cause)); }
    finally { if (mounted.current) setDownloading(false); }
  }
  const locked = creating || running;
  const jobUsers = billExportUsers(job);
  const settingsChanged = !!job && (!sameBillExportUsers(users, jobUsers) || start !== job.start_date || end !== job.end_date || includeSubUsers !== !!job.include_sub_users || (isSuperAdmin && source !== job.model_usage_source));
  return <section className='bill-exports'>
    <div className='section-heading bill-export-heading'><div><h2>{t(organization === 'agy' ? 'AGY bill exports' : 'Claude bill exports')}</h2><p className='muted small'>{t("Export account bills for selected users and dates.")}</p></div><span className='bill-vendor'>TK Register 0</span></div>
    <form className='panel bill-export-form' onSubmit={generate} noValidate>
      <div className='bill-export-fields'>
        <UsersPicker value={users} disabled={locked} invalid={validation && !users.length} onChange={value => { changed(); setUsers(value); }} />
        <div className='bill-date-field bill-start-field'><label htmlFor='bill-start-date'>{t("Start date")}</label><input id='bill-start-date' type='date' value={start} max={end || today} disabled={locked} aria-invalid={validation && !!exportDateError(start, end)} aria-describedby='bill-date-help' onChange={event => { changed(); setStart(event.target.value); }} /></div>
        <div className='bill-date-field bill-end-field'><label htmlFor='bill-end-date'>{t("End date")}</label><input id='bill-end-date' type='date' value={end} min={start || undefined} max={today} disabled={locked} aria-invalid={validation && !!exportDateError(start, end)} aria-describedby='bill-date-help' onChange={event => { changed(); setEnd(event.target.value); }} /></div>
        <div className='bill-shortcuts' aria-label={t("Date shortcuts")}><button type='button' disabled={locked} onClick={() => shortcut(1, true)}>{t("Yesterday")}</button><button type='button' disabled={locked} onClick={() => shortcut(7)}>{t("Last 7 days")}</button><button type='button' disabled={locked} onClick={() => shortcut(30)}>{t("Last 30 days")}</button></div>
      </div>
      <div className='bill-export-options'>
        <label className='switch bill-sub-users'><input id='bill-include-sub-users' type='checkbox' role='switch' checked={includeSubUsers} disabled={locked} aria-labelledby='bill-include-sub-users-label' aria-describedby='bill-include-sub-users-help' onChange={event => { changed(); setIncludeSubUsers(event.target.checked); }} /><span><strong id='bill-include-sub-users-label'>{t("Include all sub-users")}</strong><small id='bill-include-sub-users-help'>{t("Include every level of sub-users under each selected user.")}</small></span></label>
        <OrganizationSelect id='bill-export-organization' value={organization} disabled={locked || downloading} onChange={changeOrganization} />
        {isSuperAdmin && <div className='bill-source-picker'><Select id='bill-export-source' label={t("Data source")} value={source} disabled={locked} options={[{ value: 'raw', label: t('Raw') }, { value: 'cache', label: t('Cache') }]} onChange={value => { changed(); setSources(previous => ({ ...previous, [organization]: value === 'cache' ? 'cache' : 'raw' })); }} /></div>}
      </div>
      <div className='bill-date-options'><p id='bill-date-help'>{t("Beijing time · Up to 60 days, including both dates.")}</p></div>
      <ErrorNotice>{error}</ErrorNotice>
      <div className='bill-form-footer'><p>{t(includeSubUsers ? '{{count}} selected {{users}} and all their sub-users.' : '{{count}} selected {{users}} only.', { count: users.length, users: t(users.length === 1 ? 'user' : 'users') })}<br />{t("Each account is counted once.")}</p><button type='submit' className='button primary' disabled={locked}>{creating || running ? <LoaderCircle className='spin' aria-hidden='true' /> : <FileSpreadsheet aria-hidden='true' />}{creating ? t("Creating export…") : running ? t("Export in progress") : t("Generate export")}</button></div>
    </form>
    {job ? <section className='panel bill-export-result' aria-label={t("Bill export")}>
      <div className='bill-result-heading'><div><div className='bill-result-title'><h2>{jobUsers.length === 1 ? jobUsers[0].email : t('{{count}} users', { count: jobUsers.length })}</h2><span className={`bill-job-status is-${job.status}`}>{job.status === 'completed' ? <Check aria-hidden='true' /> : job.status === 'failed' || job.status === 'expired' ? <AlertCircle aria-hidden='true' /> : <LoaderCircle className='spin' aria-hidden='true' />}{t(phaseNames[job.status] || job.status)}</span></div>{jobUsers.length > 1 && <p className='bill-result-users'>{jobUsers.map(user => user.email).join(' · ')}</p>}<p className='muted small'>{billExportOrganization(job) === 'agy' ? 'AGY' : 'Claude'} · {job.start_date} – {job.end_date} {t("· Beijing time")}{billSourceLabel(job)}{job.finished_at ? t(' · Generated {{time}}', { time: dateTime(job.finished_at) }) : ''}</p><p className='bill-result-scope'><Network aria-hidden='true' />{job.include_sub_users ? t("Includes all sub-users") : jobUsers.length === 1 ? t("Selected user only") : t("Selected users only")}</p>{job.status === 'completed' && <p className='bill-download-expiry'>{job.expires_at ? t('Available until {{time}}', { time: dateTime(job.expires_at) }) : t("Downloads are available for 7 days.")}</p>}</div>{job.status === 'completed' && <button type='button' className='button secondary' onClick={download} disabled={downloading}>{downloading ? <LoaderCircle className='spin' aria-hidden='true' /> : <Download aria-hidden='true' />}{downloading ? t("Downloading…") : t("Download Excel")}</button>}</div>
      {settingsChanged && <p className='bill-settings-changed' role='status'>{t("Settings changed. Generate a new export to apply them.")}</p>}
      {downloadError && <div className='bill-result-notice'><ErrorNotice>{downloadError}</ErrorNotice></div>}
      {running ? <div className='bill-export-progress' role='status'><ol>{['queued', 'fetching', 'filtering'].map((phase, index) => { const current = ['queued', 'fetching', 'filtering'].indexOf(job.status); return <li className={index < current ? 'is-complete' : index === current ? 'is-current' : ''} key={phase}><span>{index < current ? <Check aria-hidden='true' /> : index + 1}</span>{t(phaseNames[phase])}</li>; })}</ol><p>{job.status === 'queued' ? t("Your export is queued.") : job.status === 'fetching' ? t("Reading bills for the selected dates.") : t("Matching the selected accounts and preparing the Excel file.")}</p><p className='muted small'>{t("Keep this page open until the export is ready to download.")}</p>{pollError && <div className='bill-poll-error'><ErrorNotice>{pollError}</ErrorNotice><button type='button' className='button secondary' onClick={() => setPollAttempt(v => v + 1)}>{t("Check status")}</button></div>}</div>
        : job.status === 'failed' || job.status === 'expired' ? <div className='bill-export-failed'><AlertCircle aria-hidden='true' /><div><h3>{job.status === 'expired' ? t("This export has expired") : t("Export could not be generated")}</h3><p>{job.status === 'expired' ? t("Export files are available for 7 days. Generate a new export to download these bills again.") : job.error || t("The bills could not be retrieved. Please try again.")}</p>{job.status === 'failed' && <p className='muted small'>{t("Review the message, then generate a new export.")}</p>}</div></div>
          : <>
            <div className='bill-export-metrics'><div><span>{t("Selected accounts")}</span><strong>{job.account_count}</strong></div><div><span>{t("Accounts with bills")}</span><strong>{job.matched_account_count}</strong></div><div><span>{t("Bill rows")}</span><strong>{job.row_count}</strong></div><div className='bill-total'><span>{t("Period total · CNY")}</span><strong>{billAmount(job.total_cny)}</strong></div></div>
            {!!job.review_account_count && <div className='bill-review-notice'><AlertCircle aria-hidden='true' /><p>{t(job.review_account_count === 1 ? "1 account needs review." : "{{count}} accounts need review.", { count: job.review_account_count })} {t("The total includes flagged amounts shown in the summary. A dash means the account was excluded.")}</p><button type='button' onClick={() => setView('review')}>{t("View accounts")}</button></div>}
            <ExportResults key={billExportPath(billExportOrganization(job), job.id)} job={job} view={view} onView={setView} />
          </>}
    </section> : <div className='panel bill-export-empty'><FileSpreadsheet aria-hidden='true' /><h3>{t(organization === 'agy' ? 'Prepare an AGY bill export' : 'Prepare a Claude bill export')}</h3><p>{t("Choose users and dates to see account totals, bill details, and any accounts that need review.")}</p></div>}
  </section>;
}
