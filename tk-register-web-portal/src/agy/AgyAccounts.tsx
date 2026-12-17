import { ArrowLeft, ArrowUpRight, Clock3, FilePenLine, Network, Power, RefreshCw, Search, SquarePen } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { APIError, displayError, type DisplayError, request } from '../api';
import { t, currentLanguage, useLanguage } from '../i18n';
import { ErrorNotice, Loading } from '../ui';
import { AdminBadge } from '../admin/shared';
import { MemberScopeProvider, useMemberScope } from '../members/MemberScope';
import SourceFilter from '../members/SourceFilter';
import Select from '../submissions/Select';
import { AccountPagination } from '../accounts/AccountPagination';
import { ErrorPopover } from '../accounts/ErrorPopover';
import { UsageTrend, metricNames } from '../accounts/UsageTrend';
import { formatCost, formatPercent, formatTime, formatTokens, knownNumber, statusLabel, statusTone, supplierStatusDetail, type Metric } from '../accounts/helpers';
import type { AccountDetails, AccountPage, SyncedAccount } from '../accounts/types';
import { localizedAgySyncMessage, syncAgyAccount } from './account-sync';
import { readAgyAccountListReturn, useAgyAccountListNavigation } from './account-navigation';
import AgyAuthJSONEditor from './AgyAuthJSONEditor';
import AgyAccountEditor from './AgyAccountEditor';
import { AgyDailyUsage } from './AgyDailyUsage';
import AgyAccountsOverview from './AgyAccountsOverview';
import type { AgyAccountEditResult } from './edit-account';
import type { AgyAuthJSONResult } from './auth-json';
import '../accounts/auth-json.css';
import './agy-accounts.css';

function endpointFor(admin: boolean) { return admin ? '/admin/agy/accounts' : '/agy/accounts'; }

function AccountStatus({ account }: { account: SyncedAccount }) {
  if (!account.snapshot) return <span className='usage-status pending'>{t(account.current_submission_id ? 'Awaiting first sync' : 'Awaiting acceptance')}</span>;
  const status = account.snapshot.account_status;
  const label = statusLabel(status);
  const className = `usage-status ${statusTone(status)}`;
  if (!status || status === 'active') return <span className={className}>{label}</span>;
  const reason = account.snapshot.upstream_error_message?.trim();
  return <ErrorPopover label={label} title={t('Supplier status · {{label}}', { label })} className={className}
    message={reason || (reason == null ? t('No supplier error details have been collected yet.') : t('The supplier did not provide an additional reason.'))}
    detail={account.snapshot.upstream_status_raw ? supplierStatusDetail(account.snapshot.upstream_status_raw) : undefined}
    note={reason ? t('Last reported supplier reason. Manual Sync checks for an updated reason when available.') : t('This is the supplier account status, separate from whether TK Register collected the data successfully.')} />;
}

function UsageWindow({ value, label }: { value: number | null | undefined; label: string }) {
  return <div className='usage-window' aria-label={`${label}: ${formatPercent(value)}`}>
    <span className='usage-window-label'>{label}</span><span className='usage-number'>{formatPercent(value)}</span>
    {knownNumber(value) && <span className='usage-meter' aria-hidden='true'><span style={{ width: `${Math.max(0, Math.min(100, value))}%` }} /></span>}
  </div>;
}

function SubmittedTime({ value }: { value: string | null | undefined }) {
  if (!value || !Number.isFinite(Date.parse(value))) return <span className='usage-date'>—</span>;
  const date = new Date(value);
  return <time className='usage-submitted-time' dateTime={value} title={formatTime(value)}>
    {new Intl.DateTimeFormat(currentLanguage(), { month: 'short', day: 'numeric', year: 'numeric' }).format(date)}
    <span>{new Intl.DateTimeFormat(currentLanguage(), { hour: '2-digit', minute: '2-digit' }).format(date)}</span>
  </time>;
}

type AgyWorkspaceProps = { userID: number; admin?: boolean; tab: 'overview' | 'list'; onTab: (value: 'overview' | 'list') => void; onOpen: (id: string) => void };
export default function AgyAccountsWorkspace(props: AgyWorkspaceProps) {
  // Management owner filters are independent of the personal recursive member scope.
  return props.admin ? <MemberScopeProvider endpoint='/admin/agy/accounts/overview/sources'><AgyWorkspace {...props} /></MemberScopeProvider> : <AgyWorkspace {...props} />;
}

function AgyWorkspace({ userID, admin = false, tab, onTab, onOpen }: AgyWorkspaceProps) {
  useLanguage();
  return <section className='agy-accounts-workspace'>
    <div className='title-row'><div>{admin && <p className='eyebrow admin-breadcrumb'>{t('Account pool')}</p>}<h1>{t('Accounts')}</h1><p className='subtitle'>{admin ? t('All accounts, with status and usage grouped by their current owner.') : t('Your accounts and accounts available through your members.')}</p></div>{admin && <AdminBadge />}</div>
    <div className='member-settings-tabs account-usage-tabs' role='tablist' aria-label={t('Accounts views')}>
      {(['overview', 'list'] as const).map(value => <button key={value} type='button' role='tab' id={`agy-accounts-tab-${value}`} aria-selected={tab === value} aria-controls={`agy-accounts-panel-${value}`} tabIndex={tab === value ? 0 : -1} onClick={() => onTab(value)} onKeyDown={event => {
        if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) return;
        event.preventDefault(); const next = event.key === 'Home' ? 'overview' : event.key === 'End' ? 'list' : tab === 'overview' ? 'list' : 'overview';
        onTab(next); requestAnimationFrame(() => document.getElementById(`agy-accounts-tab-${next}`)?.focus());
      }}>{t(value === 'overview' ? 'Overview' : 'Account list')}</button>)}
    </div>
    <div role='tabpanel' id={`agy-accounts-panel-${tab}`} aria-labelledby={`agy-accounts-tab-${tab}`}>
      {tab === 'overview' ? <AgyAccountsOverview admin={admin} /> : <AgyAccountList userID={userID} admin={admin} onOpen={onOpen} />}
    </div>
  </section>;
}

function AgyAccountList({ userID, admin, onOpen }: { userID: number; admin: boolean; onOpen: (id: string) => void }) {
  const memberScope = useMemberScope();
  const navigation = useAgyAccountListNavigation(userID, admin, memberScope.selection);
  const { page, search: query, status, sources } = navigation.filters;
  const endpoint = endpointFor(admin);
  const [data, setData] = useState<AccountPage | null>(null);
  const [search, setSearch] = useState(query);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<DisplayError>('');
  const [attempt, setAttempt] = useState(0);
  const [syncingID, setSyncingID] = useState<string | null>(null);
  const [feedback, setFeedback] = useState<Record<string, { success: boolean; message: DisplayError; retryAt?: number }>>({});
  const [now, setNow] = useState(Date.now);
  const revision = useRef(0);
  const pending = useRef<AbortController | null>(null);
  const restored = useRef(false);
  const scope = `${endpoint}:${page}:${query}:${status}:${sources}`;
  const [loadedScope, setLoadedScope] = useState('');
  useEffect(() => setSearch(query), [query]);
  useEffect(() => { if (!admin && memberScope.selection !== sources) memberScope.setSelection(sources); }, [admin, sources, memberScope.selection, memberScope.setSelection]);
  useEffect(() => {
    if (search.trim() === query) return;
    const timer = window.setTimeout(() => navigation.change({ search: search.trim(), page: 1 }, true), 300);
    return () => window.clearTimeout(timer);
  }, [search, query, navigation.change]);
  useEffect(() => {
    const controller = new AbortController(); const version = ++revision.current;
    pending.current?.abort(); pending.current = null; setSyncingID(null); setFeedback({});
    setLoading(true); setError('');
    const params = new URLSearchParams({ page: String(page), search: query, status, sources: admin ? 'all' : sources });
    request<AccountPage>(`${endpoint}?${params}`, { signal: controller.signal }).then(result => {
      if (controller.signal.aborted || version !== revision.current) return;
      const last = Math.max(1, Math.ceil(result.total / result.page_size));
      if (page > last) { navigation.change({ page: last }, true); return; }
      setData(result); setLoadedScope(scope);
    }).catch(cause => { if (!controller.signal.aborted && version === revision.current) setError(displayError(cause)); })
      .finally(() => { if (!controller.signal.aborted && version === revision.current) setLoading(false); });
    return () => { controller.abort(); pending.current?.abort(); pending.current = null; };
  }, [scope, attempt]);
  useEffect(() => {
    if (!data || loading || restored.current) return;
    restored.current = true;
    const saved = readAgyAccountListReturn(userID, admin);
    if (saved?.hash === window.location.hash) requestAnimationFrame(() => window.scrollTo({ top: saved.scrollY, behavior: 'instant' }));
  }, [data, loading, userID, admin]);
  useEffect(() => {
    if (!Object.values(feedback).some(value => (value.retryAt || 0) > Date.now())) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [feedback]);
  async function sync(account: SyncedAccount) {
    if (pending.current || loading || loadedScope !== scope || !account.current_submission_id || (feedback[account.id]?.retryAt || 0) > Date.now()) return;
    const controller = new AbortController(); pending.current = controller;
    const version = revision.current;
    setSyncingID(account.id);
    setFeedback(values => { const next = { ...values }; delete next[account.id]; return next; });
    try {
      const result = await syncAgyAccount(endpoint, account.id, controller.signal);
      if (controller.signal.aborted || revision.current !== version) return;
      setData(value => value && { ...value, items: value.items.map(row => row.id === account.id ? result.account : row) });
      setFeedback(values => ({ ...values, [account.id]: { success: !result.account.last_error, message: result.account.last_error || result.message || '' } }));
    } catch (cause) {
      if (!controller.signal.aborted && revision.current === version) setFeedback(values => ({ ...values, [account.id]: { success: false, message: displayError(cause), retryAt: cause instanceof APIError && cause.retryAfter ? Date.now() + cause.retryAfter * 1000 : undefined } }));
    } finally {
      if (pending.current === controller) { pending.current = null; setSyncingID(null); }
    }
  }
  return <section className='usage-accounts agy-account-list'>
    <div className={`usage-toolbar ${admin ? '' : 'member-accounts-toolbar'}`}>
      <label className='usage-search'><Search aria-hidden='true' /><span className='sr-only'>{t('Search accounts')}</span><input type='search' value={search} onChange={event => setSearch(event.target.value)} maxLength={254} placeholder={admin ? t('Search account or user email') : t('Search by account email')} aria-describedby={admin ? 'agy-account-search-hint' : undefined} /></label>
      {!admin && <SourceFilter id='agy-account-source' onChange={value => navigation.change({ sources: value, page: 1 })} />}
      <Select id='agy-account-status' label={t('Account status')} hiddenLabel={admin} value={status} onChange={value => navigation.change({ status: value, page: 1 })} options={[{ value: '', label: t('All account statuses') }, ...['active', 'offline', 'banned', 'sync_failed', 'login_failed', 're_login_failed', 'bound_failed', 'cooking_failed', 'pending', 'unknown'].map(value => ({ value, label: statusLabel(value) }))]} />
      {admin && <p className='usage-search-hint' id='agy-account-search-hint'>{t("Searching by user email includes all sub-users. Matching users' own accounts appear first.")}</p>}
    </div>
    <ErrorNotice>{error}</ErrorNotice>
    {error && <button className='button pale usage-load-retry' disabled={loading} onClick={() => setAttempt(value => value + 1)}>{t('Try again')}</button>}
    {!data ? loading && <Loading label={t('Loading accounts…')} /> : <div className={`usage-list-shell ${loading ? 'usage-list-loading' : ''}`} aria-busy={loading}>
      <div className='usage-table-scroll'><table className={`usage-accounts-table ${admin ? 'usage-admin-table' : 'member-accounts-table'}`}>
        <caption className='sr-only'>{t('AGY accounts and their latest successfully collected data')}</caption>
        <thead><tr><th scope='col'>{t('Account / plan')}</th><th scope='col'>{t(admin ? 'User' : 'Source')}</th><th scope='col'>{t('Status')}</th><th scope='col'>{t('Usage windows')}</th><th scope='col' className='usage-total-cell'>{t('Total spent')}</th><th scope='col'>{t('Submitted')}</th><th scope='col'>{t('Last updated')}</th><th scope='col' className='usage-sync-heading'>{t('Sync')}</th></tr></thead>
        <tbody>{data.items.map(account => {
          const busy = syncingID === account.id;
          const result = feedback[account.id];
          const message = localizedAgySyncMessage(result?.message || account.last_error);
          const failure = result ? !result.success : Boolean(account.last_error);
          const remaining = Math.max(0, Math.ceil(((result?.retryAt || 0) - now) / 1000));
          return <tr key={account.id} aria-busy={busy}>
            <td className='usage-account-cell'><button className='usage-email' onClick={() => { navigation.remember(); onOpen(account.id); }}>{account.account}<ArrowUpRight aria-hidden='true' /></button><span className='usage-secondary'>{account.plan}</span><span className='usage-small'>{t('Account ID')} {account.platform_account_id || '—'}</span></td>
            <td data-label={t(admin ? 'User' : 'Source')} className='usage-owner-cell'><span className='usage-owner-email'>{admin ? account.user_email || '—' : account.account_source?.id && account.account_source.id !== 'myself' ? account.account_source.label : t('myself')}</span></td>
            <td data-label={t('Status')}><AccountStatus account={account} />{failure && account.snapshot && <span className='usage-small'>{t('Last known')}</span>}</td>
            <td data-label={t('Usage windows')}><UsageWindow label={t('5 hours')} value={account.snapshot?.usage_5h_percent} /><UsageWindow label={t('7 days')} value={account.snapshot?.usage_7d_percent} /></td>
            <td data-label={t('Total spent')} className='usage-total-cell'><strong className='usage-money'>{formatCost(account.snapshot?.cost_total_usd, 'USD')}</strong>{failure && account.snapshot && <span className='usage-small'>{t('Last known total')}</span>}</td>
            <td data-label={t('Submitted')}><SubmittedTime value={account.latest_submitted_at} /></td>
            <td data-label={t('Last updated')}><span className='usage-date'>{formatTime(account.last_success_at, undefined, true)}</span><div className='usage-row-feedback' aria-live='polite'>
              {busy ? <span className='usage-row-sync'>{t('Updating account…')}</span>
                : failure ? <ErrorPopover label={t('Sync failed')} title={t('Account synchronization failed')} className='usage-sync-error' message={message} note={account.snapshot ? t('Showing the last successful data.') : t('No data has been collected yet.')} />
                : result?.message ? <ErrorPopover label={t('Details unavailable')} title={t('Account updated')} className='usage-sync-error' message={message} />
                : result ? <span className='usage-row-success'>{t('Updated')}</span>
                : !account.snapshot ? <span className='usage-small'>{t(account.current_submission_id ? 'Awaiting first sync' : 'Awaiting acceptance')}</span> : null}
            </div></td>
            <td className='usage-sync-cell'><button type='button' className='button pale usage-sync-button' disabled={loading || loadedScope !== scope || syncingID !== null || !account.current_submission_id || remaining > 0} aria-label={t('Sync {{account}}', { account: account.account })} onClick={() => void sync(account)}><RefreshCw className={busy ? 'usage-spinning' : ''} aria-hidden='true' />{t(busy ? 'Updating…' : 'Sync')}</button>{remaining > 0 && <span className='usage-sync-cooldown'>{t('Try again in {{seconds}}s', { seconds: remaining })}</span>}</td>
          </tr>;
        })}</tbody>
      </table></div>
      {!data.items.length && <div className='usage-empty'><h2>{t(query || status ? 'No matching accounts' : 'No accounts yet')}</h2><p>{t(query || status ? 'Try another email or account status.' : 'Your submitted accounts will appear here with their latest available data.')}</p></div>}
      {data.total > 0 && <AccountPagination page={data.page} total={data.total} pageSize={data.page_size} scope={loadedScope} loading={loading || loadedScope !== scope} onPage={value => navigation.change({ page: value })} />}
    </div>}
    <p className='usage-footnote'><Clock3 aria-hidden='true' />{t('Use Sync to update an individual account. Automatic collection follows the configured schedule. Failed updates retain the last successful data.')}</p>
  </section>;
}

export function AgyAccountDetails({ id, userID, onBack, onSubmission, admin = false }: { id: string; userID: number; onBack: () => void; onSubmission: (id: string) => void; admin?: boolean }) {
  useLanguage();
  const endpoint = endpointFor(admin);
  const [data, setData] = useState<AccountDetails | null>(null);
  const [days, setDays] = useState('7');
  const [metric, setMetric] = useState<Metric>('cost_total_usd');
  const [tab, setTab] = useState<'overview' | 'daily'>('overview');
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<DisplayError>('');
  const [notice, setNotice] = useState<{ success: boolean; message: string } | null>(null);
  const [editorOpen, setEditorOpen] = useState(false);
  const [accountEditorOpen, setAccountEditorOpen] = useState(false);
  const [editRefresh, setEditRefresh] = useState<{ accountID: string; endpoint: string; until: number } | null>(null);
  const [refreshWarning, setRefreshWarning] = useState('');
  const [syncing, setSyncing] = useState(false);
  const [retryAt, setRetryAt] = useState(0);
  const [now, setNow] = useState(Date.now);
  const [attempt, setAttempt] = useState(0);
  const pending = useRef<AbortController | null>(null);
  const revision = useRef(0);
  useEffect(() => setTab('overview'), [endpoint, id]);
  useEffect(() => () => { pending.current?.abort(); revision.current++; }, [endpoint, id]);
  useEffect(() => {
    const controller = new AbortController(); const version = ++revision.current;
    setLoading(true); setError('');
    request<AccountDetails>(`${endpoint}/${encodeURIComponent(id)}?days=${days}`, { signal: controller.signal }).then(result => { if (!controller.signal.aborted && revision.current === version) setData(result); })
      .catch(cause => { if (!controller.signal.aborted && revision.current === version) setError(displayError(cause)); })
      .finally(() => { if (!controller.signal.aborted && revision.current === version) setLoading(false); });
    return () => controller.abort();
  }, [endpoint, id, days, attempt]);
  useEffect(() => {
    if (retryAt <= Date.now()) return;
    const timer = window.setInterval(() => { setNow(Date.now()); if (Date.now() >= retryAt) window.clearInterval(timer); }, 1000);
    return () => window.clearInterval(timer);
  }, [retryAt]);
  // Only read saved data while the post-edit worker observes upstream changes.
  // This bounded polling does not create another collection or repeat the edit.
  useEffect(() => {
    if (!editRefresh || editRefresh.accountID !== id || editRefresh.endpoint !== endpoint || editorOpen || accountEditorOpen) return;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let controller: AbortController | null = null;
    const schedule = () => {
      if (!stopped && Date.now() < editRefresh.until) timer = setTimeout(() => void refresh(), 10_000);
    };
    const refresh = async () => {
      if (stopped || Date.now() >= editRefresh.until) return;
      if (pending.current || document.hidden) { schedule(); return; }
      controller = new AbortController(); pending.current = controller;
      const version = revision.current;
      try {
        const latest = await request<AccountDetails>(`${endpoint}/${encodeURIComponent(id)}?days=${days}`, { signal: controller.signal });
        if (!stopped && !controller.signal.aborted && revision.current === version) setData(latest);
      } catch {
        // Keep confirmed edit success and the previous observation on read errors.
      } finally {
        if (pending.current === controller) pending.current = null;
        controller = null; schedule();
      }
    };
    schedule();
    return () => {
      stopped = true; clearTimeout(timer); controller?.abort();
      if (pending.current === controller) pending.current = null;
    };
  }, [editRefresh, endpoint, id, days, editorOpen, accountEditorOpen]);
  async function sync() {
    if (pending.current || loading || !data?.account.current_submission_id || retryAt > Date.now()) return;
    const controller = new AbortController(); pending.current = controller; const version = revision.current;
    setSyncing(true); setError(''); setNotice(null);
    try {
      const result = await syncAgyAccount(endpoint, id, controller.signal);
      if (controller.signal.aborted || revision.current !== version) return;
      setData(value => value && { ...value, account: result.account });
      const latest = await request<AccountDetails>(`${endpoint}/${encodeURIComponent(id)}?days=${days}`, { signal: controller.signal });
      if (controller.signal.aborted || revision.current !== version) return;
      setData(latest); setNotice({ success: !result.account.last_error && !result.message, message: result.account.last_error || result.message || 'Account data updated.' });
    } catch (cause) {
      if (!controller.signal.aborted && revision.current === version) { setError(displayError(cause)); if (cause instanceof APIError && cause.retryAfter) setRetryAt(Date.now() + cause.retryAfter * 1000); }
    } finally { if (pending.current === controller) { pending.current = null; setSyncing(false); } }
  }
  async function credentialsSaved(result: AgyAuthJSONResult | AgyAccountEditResult, accountEdit = false) {
    setEditorOpen(false); setAccountEditorOpen(false); setError(''); setRetryAt(0); setRefreshWarning('');
    if (!('account' in result)) {
      // Credential updates leave the current detail untouched until the user refreshes.
      setEditRefresh(null);
      setNotice({ success: true, message: 'Auth JSON updated' });
      return;
    }
    setData(current => current && { ...current, account: result.account || current.account });
    if (accountEdit) setEditRefresh(result.refresh_status === 'queued' ? { accountID: id, endpoint, until: Date.now() + 120_000 } : null);
    setNotice({ success: !(accountEdit && result.refresh_status === 'unconfirmed'), message: result.refresh_message || (accountEdit ? result.refresh_status === 'unconfirmed' ? 'The supplier accepted the edit, but its local sync task could not be confirmed. Reload the account before trying again; do not automatically resend the edit.' : 'Account edited. Synchronization queued.' : 'Auth JSON updated. Account status is updated by scheduled background checks.') });
    // Updating credentials is already confirmed. Reading the saved details does
    // not trigger collection or turn a subsequent read failure into update failure.
    const controller = new AbortController(); pending.current = controller;
    const version = revision.current; setLoading(true);
    try {
      const latest = await request<AccountDetails>(`${endpoint}/${encodeURIComponent(id)}?days=${days}`, { signal: controller.signal });
      if (!controller.signal.aborted && revision.current === version) setData(latest);
    } catch {
      if (!controller.signal.aborted && revision.current === version) setRefreshWarning(accountEdit ? 'Account updated, but the latest page data could not be loaded. Refresh this page to try again.' : 'Auth JSON updated, but the latest page data could not be loaded. Refresh this page to try again.');
    } finally { if (pending.current === controller) { pending.current = null; if (!controller.signal.aborted && revision.current === version) setLoading(false); } }
  }
  const account = data?.account, snapshot = account?.snapshot;
  const remaining = Math.max(0, Math.ceil((retryAt - now) / 1000));
  return <section className='usage-detail agy-account-detail'>
    <button className='usage-back' onClick={onBack}><ArrowLeft aria-hidden='true' />{t(admin ? 'Account pool / Accounts' : 'Accounts')}</button>
    {!account || !data ? <><ErrorNotice>{error}</ErrorNotice>{loading ? <Loading label={t('Loading account…')} /> : <button className='button pale' onClick={() => setAttempt(value => value + 1)}>{t('Try again')}</button>}</> : <>
      <div className='title-row usage-detail-title'><div><h1>{account.account}</h1><p className='subtitle'>{account.plan} <span aria-hidden='true'>·</span> {account.vendor_name}</p></div><div className='usage-detail-actions'><AccountStatus account={account} /><button type='button' className='button pale' disabled={syncing || loading || !account.current_submission_id || remaining > 0} onClick={() => void sync()}><RefreshCw className={syncing ? 'usage-spinning' : ''} aria-hidden='true' />{t(syncing ? 'Updating…' : 'Sync now')}</button></div></div>
      <div className='usage-meta'><span>{t(admin ? 'User' : 'Source')} <strong>{admin ? account.user_email || '—' : account.account_source?.id && account.account_source.id !== 'myself' ? account.account_source.label : t('myself')}</strong></span><span>{t('Account ID')} <strong>{account.platform_account_id || '—'}</strong></span><span>{t('Last updated')} <strong>{formatTime(account.last_success_at, data.timezone)}</strong></span><button className='usage-text-button' disabled={!account.latest_submission_id} onClick={() => onSubmission(account.latest_submission_id)}>{t('View submission')}<ArrowUpRight aria-hidden='true' /></button></div>
      <ErrorNotice>{error}</ErrorNotice>
      {error && <button className='button pale usage-load-retry' disabled={loading || syncing} onClick={() => setAttempt(value => value + 1)}>{t('Refresh')}</button>}
      {notice && <p className={`notice ${notice.success ? 'success' : ''}`} role='status'>{localizedAgySyncMessage(notice.message)}</p>}
      {refreshWarning && <p className='notice account-auth-refresh-warning' role='status'>{t(refreshWarning)}</p>}
      {syncing && <p className='notice' role='status'>{t('Updating account…')}</p>}
      {remaining > 0 && <p className='usage-small' role='status'>{t('Try again in {{seconds}}s', { seconds: remaining })}</p>}
      {account.last_error && <div className='usage-stale-notice' role='status'><strong>{t('Latest update failed')}</strong><p>{snapshot ? t('Showing the last successful data from {{time}}.', { time: formatTime(account.last_success_at, data.timezone) }) : t('No data has been collected for this account yet.')}</p><ErrorPopover label={t('Sync failed')} title={t('Account synchronization failed')} className='usage-sync-error' message={localizedAgySyncMessage(account.last_error)} detail={t('Last saved attempt: {{time}}', { time: formatTime(account.last_attempt_at, data.timezone) })} /></div>}
      <div className='member-settings-tabs account-usage-tabs agy-detail-tabs' role='tablist' aria-label={t('Account information')}><button type='button' role='tab' id='agy-account-overview' aria-selected={tab === 'overview'} aria-controls='agy-account-detail-panel' onClick={() => setTab('overview')}>{t('Overview')}</button><button type='button' role='tab' id='agy-account-daily' aria-selected={tab === 'daily'} aria-controls='agy-account-detail-panel' onClick={() => setTab('daily')}>{t('Daily usage')}</button></div>
      <div role='tabpanel' id='agy-account-detail-panel' aria-labelledby={tab === 'overview' ? 'agy-account-overview' : 'agy-account-daily'}>
        {tab === 'overview' && <>
        {(admin || account.can_manage === true) && <section className='account-authentication agy-authentication' aria-label={t('Authentication')}><div className='account-auth-copy'><h2>{t('Authentication')}</h2><p>{t('Manage account details, credentials, and proxy.')}</p>{account.auth_json_updated_at && <span className='account-auth-updated'>{t('Last updated')} {formatTime(account.auth_json_updated_at, data.timezone)}</span>}{!account.current_submission_id && <span className='account-auth-updated'>{t('Available after the account submission is accepted.')}</span>}</div><div className='account-auth-actions'><button type='button' className='button pale' disabled={loading || syncing || !account.current_submission_id} onClick={() => setAccountEditorOpen(true)}><SquarePen aria-hidden='true' />{t('Edit account')}</button><button type='button' className='button pale' disabled={loading || syncing || !account.current_submission_id} onClick={() => setEditorOpen(true)}><FilePenLine aria-hidden='true' />{t('Update Auth JSON')}</button><button type='button' className='button pale' disabled><Network aria-hidden='true' />{t('Update Proxy URL')}</button><button type='button' className='button pale' disabled><Power aria-hidden='true' />{t('Take offline')}</button></div></section>}
        <div className='usage-metrics'><div><span>{t('Total spent')}</span><strong>{formatCost(snapshot?.cost_total_usd, 'USD')}</strong><small>{t(account.last_error && snapshot ? 'Last known cumulative total' : 'Cumulative total')}</small></div><div><span>{t('Input tokens')}</span><strong>{formatTokens(snapshot?.input_tokens_total, true)}</strong><small>{formatTokens(snapshot?.input_tokens_total)} {t('tokens')}</small></div><div><span>{t('Output tokens')}</span><strong>{formatTokens(snapshot?.output_tokens_total, true)}</strong><small>{formatTokens(snapshot?.output_tokens_total)} {t('tokens')}</small></div></div>
        <div className='usage-windows-panel'><div><UsageWindow label={t('5-hour usage')} value={snapshot?.usage_5h_percent} /><span className='usage-small'>{t('Resets')} {formatTime(snapshot?.reset_5h_at, data.timezone)}</span></div><div><UsageWindow label={t('7-day usage')} value={snapshot?.usage_7d_percent} /><span className='usage-small'>{t('Resets')} {formatTime(snapshot?.reset_7d_at, data.timezone)}</span></div></div>
        <section className='usage-trend-panel' aria-labelledby='agy-trend-title'><div className='usage-trend-heading'><div><h2 id='agy-trend-title'>{t('Cumulative usage')}</h2><p className='usage-small'>{t('Saved observations, collected every {{seconds}} seconds when enabled.', { seconds: data.interval_seconds.toLocaleString(currentLanguage()) })}</p></div><Select id='agy-date-range' label={t('Date range')} hiddenLabel value={days} onChange={setDays} disabled={syncing || loading} options={[{ value: '7', label: t('Last 7 days') }, { value: '30', label: t('Last 30 days') }, { value: '90', label: t('Last 90 days') }]} /></div><div className='usage-metric-tabs' role='group' aria-label={t('Trend metric')}>{(Object.keys(metricNames) as Metric[]).map(value => <button type='button' key={value} aria-pressed={metric === value} onClick={() => setMetric(value)}>{t(metricNames[value])}</button>)}</div>{loading ? <Loading label={t('Loading usage history…')} /> : <UsageTrend key={`${id}:${days}`} data={data} endpoint={`${endpoint}/${encodeURIComponent(id)}/snapshots`} days={days} metric={metric} />}</section>
        </>}
        <AgyDailyUsage key={`${userID}:${endpoint}:${id}`} endpoint={`${endpoint}/${encodeURIComponent(id)}`} compact={tab === 'overview'} onOpen={() => setTab('daily')} />
      </div>
      {editorOpen && <AgyAuthJSONEditor key={`${userID}:${endpoint}:${id}`} userID={userID} account={account} endpoint={endpoint} onClose={() => setEditorOpen(false)} onSaved={result => void credentialsSaved(result)} />}
      {accountEditorOpen && <AgyAccountEditor key={`${userID}:${endpoint}:${id}:edit`} account={account} endpoint={endpoint} onClose={() => setAccountEditorOpen(false)} onSaved={result => void credentialsSaved(result, true)} />}
    </>}
  </section>;
}
