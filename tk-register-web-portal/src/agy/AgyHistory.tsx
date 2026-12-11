import { useEffect, useState } from 'react';
import { ArrowLeft, ArrowRight, ChevronLeft, ChevronRight, Plus, RefreshCw, Search } from 'lucide-react';
import { displayError, request, type DisplayError } from '../api';
import { currentLanguage, t, translateMessage, useLanguage } from '../i18n';
import { ErrorNotice, Loading } from '../ui';
import Select from '../submissions/Select';
import SourceFilter from '../members/SourceFilter';
import { useMemberScope } from '../members/MemberScope';
import type { AgySubmissionDetail, AgySubmissionPage } from './types';
import { validAgyDate } from './validation';
import './agy.css';

function timestamp(value?: string | null) {
  return value && Number.isFinite(Date.parse(value))
    ? new Date(value).toLocaleString(currentLanguage(), { timeZone: 'Asia/Shanghai', year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
    : '—';
}

const statusLabels: Record<string, string> = {
  accepted: 'Accepted',
  running: 'Running',
  failed: 'Failed',
  unknown: 'Result pending',
  succeeded: 'Succeeded',
};

function Status({ status }: { status: string }) {
  return <span className={`agy-status agy-status-${status}`}>{statusLabels[status] ? t(statusLabels[status]) : status.charAt(0).toUpperCase() + status.slice(1)}</span>;
}

export default function AgyHistory({ admin = false, onOpen, onSubmit }: { admin?: boolean; onOpen: (id: string) => void; onSubmit?: () => void }) {
  useLanguage();
  const { selection: sources } = useMemberScope();
  const [data, setData] = useState<AgySubmissionPage | null>(null);
  const [search, setSearch] = useState('');
  const [query, setQuery] = useState('');
  const [status, setStatus] = useState('');
  const [page, setPage] = useState(1);
  const [reload, setReload] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<DisplayError>('');
  useEffect(() => { const timer = setTimeout(() => { setQuery(search.trim()); setPage(1); }, 300); return () => clearTimeout(timer); }, [search]);
  useEffect(() => {
    const controller = new AbortController(); setLoading(true); setError(''); setData(null);
    const params = new URLSearchParams({ page: String(page), search: query, status });
    if (!admin) params.set('sources', sources);
    request<AgySubmissionPage>(`${admin ? '/admin' : ''}/agy/submissions?${params}`, { signal: controller.signal }).then(value => {
      if (!Array.isArray(value?.items) || !Number.isFinite(value.total) || !Number.isFinite(value.page_size)) throw new Error('The submission history could not be loaded.');
      if (!controller.signal.aborted) setData(value);
    }).catch(cause => { if (!controller.signal.aborted) setError(displayError(cause)); }).finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [admin, page, query, status, reload, sources]);
  return <div className='history-page agy-history'>
    <div className='title-row'>
      <div>
        {admin && <p className='eyebrow'>{t('Account pool')}</p>}
        <h1>{t('Submission history')}</h1>
        <p className='subtitle'>{t(admin ? 'AGY submissions across all users.' : 'Your AGY submissions and their results.')}</p>
      </div>
      {onSubmit && <button type='button' className='button secondary' onClick={onSubmit}><Plus aria-hidden='true' />{t('Submit account')}</button>}
    </div>
    <div className={`history-toolbar ${admin ? '' : 'agy-member-history-toolbar'}`}>
      <div className='search-field'>
        <Search aria-hidden='true' />
        <input aria-label={t('Search AGY submissions')} type='search' placeholder={t('Search account, alias or Return ID')} value={search} onChange={event => setSearch(event.target.value)} maxLength={254} />
      </div>
      {!admin && <SourceFilter id='agy-history-source' onChange={() => setPage(1)} />}
      <Select id={`agy-history-${admin ? 'admin' : 'member'}-status`} label={t('Submission status')} hiddenLabel value={status} onChange={value => { setStatus(value); setPage(1); }} options={[
        { value: '', label: t('All submission states') },
        { value: 'accepted', label: t('Accepted') },
        { value: 'running', label: t('Running') },
        { value: 'failed', label: t('Failed') },
        { value: 'unknown', label: t('Result pending') },
      ]} />
      <button type='button' className='button secondary icon-button' aria-label={t('Refresh AGY submission history')} disabled={loading} onClick={() => setReload(value => value + 1)}><RefreshCw className={loading ? 'spin' : ''} aria-hidden='true' /></button>
    </div>
    <ErrorNotice>{error}</ErrorNotice>
    {loading ? <Loading label={t('Loading AGY submissions…')} /> : data ? <div className='panel history-panel'>
      <div className='agy-history-table'>
        <table className='history-table'>
          <thead><tr><th>{t('Account / plan')}</th><th>{t(admin ? 'Submitted by' : 'Source')}</th><th>{t('Return ID / alias')}</th><th>{t('Submission')}</th><th>{t('Submitted')}</th></tr></thead>
          <tbody>{data.items.map(item => <tr key={item.id}>
            <td className='history-account'><button type='button' className='account-open' onClick={() => onOpen(item.id)}>{item.account}<ArrowRight aria-hidden='true' /></button><span className='row-meta'>{item.plan}</span></td>
            <td data-label={t(admin ? 'Submitted by' : 'Source')}>{admin ? item.user_email || item.user?.email || '—' : item.account_source?.label === 'myself' ? t('myself') : item.account_source?.label || item.user_email || '—'}</td>
            <td data-label={t('Return ID / alias')}>{item.remote_id || t('Not returned')}<span className='row-meta'>{item.remote_alias || '—'}</span></td>
            <td data-label={t('Submission')}><Status status={item.status} /></td>
            <td className='date-cell' data-label={t('Submitted')}>{timestamp(item.created_at)}</td>
          </tr>)}</tbody>
        </table>
      </div>
      {!data.items.length && <div className='empty-state'><h2>{t(query || status ? 'No matching submissions' : 'No AGY submissions yet')}</h2><p className='muted'>{t('Submitted AGY accounts will appear here.')}</p></div>}
      <div className='pagination'>
        <span className='muted small'>{t(data.total === 1 ? '{{count}} submission · Page {{page}}' : '{{count}} submissions · Page {{page}}', { count: data.total.toLocaleString(currentLanguage()), page: data.page })}</span>
        <div>
          <button type='button' className='button secondary' aria-label={t('Previous page')} disabled={page <= 1} onClick={() => setPage(value => value - 1)}><ChevronLeft aria-hidden='true' /></button>
          <button type='button' className='button secondary' aria-label={t('Next page')} disabled={data.page * data.page_size >= data.total} onClick={() => setPage(value => value + 1)}><ChevronRight aria-hidden='true' /></button>
        </div>
      </div>
    </div> : error ? <button type='button' className='button secondary' onClick={() => setReload(value => value + 1)}>{t('Try again')}</button> : null}
  </div>;
}

export function AgySubmissionDetails({ id, admin = false, onBack, backLabel }: { id: string; admin?: boolean; onBack: () => void; backLabel?: string }) {
  useLanguage();
  const [data, setData] = useState<AgySubmissionDetail | null>(null);
  const [error, setError] = useState<DisplayError>('');
  const [loading, setLoading] = useState(true);
  const [reload, setReload] = useState(0);
  useEffect(() => {
    const controller = new AbortController(); setData(null); setLoading(true); setError('');
    request<AgySubmissionDetail>(`${admin ? '/admin' : ''}/agy/submissions/${encodeURIComponent(id)}`, { signal: controller.signal }).then(value => {
      if (!value?.submission?.id || !Array.isArray(value.executions)) throw new Error('The submission could not be loaded.');
      if (!controller.signal.aborted) setData(value);
    }).catch(cause => { if (!controller.signal.aborted) setError(displayError(cause)); }).finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [id, admin, reload]);
  const item = data?.submission;
  return <div className='agy-submission-detail'>
    <button type='button' className='back-link' onClick={onBack}><ArrowLeft aria-hidden='true' />{backLabel === undefined ? t('AGY submission history') : translateMessage(backLabel)}</button>
    <ErrorNotice>{error}</ErrorNotice>
    {loading ? <Loading label={t('Loading AGY submission…')} /> : item ? <>
      <div className='title-row'>
        <div><h1>{item.account}</h1><p className='subtitle'>{item.plan} · {item.vendor_name || 'AGY'} · {t('Submission #{{id}}', { id: item.id })}</p></div>
        <Status status={item.status} />
      </div>
      {item.status === 'accepted' ? <p className='notice'>{t('The upstream accepted this submission. This does not confirm that the account is active.')}</p> : ['unknown', 'running'].includes(item.status) ? <p className='notice'>{t('The submission result is pending. Do not submit this account again before checking the result.')}</p> : null}
      <section className='panel'>
        <dl className='agy-detail-grid'>
          <div><dt>{t('Organization')}</dt><dd>AGY</dd></div>
          <div><dt>{t('Credential source')}</dt><dd>{item.credential_source === 'refresh_token' ? t('Refresh token import') : item.credential_source === 'oauth' ? t('OAuth authorization') : item.credential_source === 'json' ? 'Auth JSON' : t('Not returned')}</dd></div>
          <div><dt>{t('Return ID')}</dt><dd>{item.remote_id || t('Not returned')}</dd></div>
          <div><dt>{t('Alias')}</dt><dd>{item.remote_alias || t('Not returned')}</dd></div>
          {(['register_time', 'plan_start_time', 'plan_end_time'] as const).map(key => {
            const value = item.parameters?.[key];
            return <div key={key}><dt>{t(key === 'register_time' ? 'Registration date' : key === 'plan_start_time' ? 'Plan start date' : 'Plan end date')}</dt><dd>{typeof value === 'string' && validAgyDate(value) ? value : '—'}</dd></div>;
          })}
          <div><dt>{t('Submitted')}</dt><dd>{timestamp(item.created_at)}</dd></div>
          <div><dt>{t('Last updated')}</dt><dd>{timestamp(item.updated_at)}</dd></div>
          {admin && <div><dt>{t('Submitted by')}</dt><dd>{item.user_email || item.user?.email || '—'}</dd></div>}
        </dl>
      </section>
      <section className='panel agy-executions'>
        <div className='section-heading'><h2>{t('Submission attempts')}</h2><button type='button' className='button secondary compact' disabled={loading} onClick={() => setReload(value => value + 1)}><RefreshCw aria-hidden='true' />{t('Refresh saved result')}</button></div>
        {data!.executions.length ? data!.executions.map(execution => <article key={execution.id}>
          <Status status={execution.status} />
          <p className='muted small'>{timestamp(execution.created_at)}{execution.http_status != null && ` · HTTP ${execution.http_status}`}{execution.error_code && ` · ${execution.error_code}`}</p>
          {execution.message && <p>{translateMessage(execution.message)}</p>}
          {execution.error_body && <div className='execution-error-body'><strong>{t('Upstream error')}</strong><pre>{execution.error_body}</pre></div>}
          {(execution.error_body_truncated || execution.error_body_incomplete) && <p className='muted small'>{t('The error response was truncated or incomplete.')}</p>}
          {execution.error_body_omitted_reason && !execution.error_body && <p className='muted small'>{t('No safe error details are available for display.')}</p>}
          {execution.request_id && <p className='muted small'>{t('Request ID')}: {execution.request_id}</p>}
        </article>) : <p className='muted'>{t('No completed attempt details are available yet.')}</p>}
      </section>
    </> : error ? <button type='button' className='button secondary' onClick={() => setReload(value => value + 1)}>{t('Try again')}</button> : null}
  </div>;
}
