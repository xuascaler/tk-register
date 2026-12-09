import { useEffect, useState } from 'react';
import { ArrowLeft, ArrowRight, ChevronLeft, ChevronRight, Plus, RefreshCw, Search } from 'lucide-react';
import { request } from '../api';
import { ErrorNotice, Loading } from '../ui';
import Select from '../submissions/Select';
import SourceFilter from '../members/SourceFilter';
import { useMemberScope } from '../members/MemberScope';
import type { AgySubmissionDetail, AgySubmissionPage } from './types';
import './agy.css';

function timestamp(value?: string | null) { return value && Number.isFinite(Date.parse(value)) ? new Date(value).toLocaleString('en-US', { timeZone: 'Asia/Shanghai', year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' }) : '—'; }
function errorText(cause: unknown) { return cause instanceof Error ? cause.message : 'The request could not be completed.'; }
function Status({ status }: { status: string }) { return <span className={`agy-status agy-status-${status}`}>{status === 'unknown' ? 'Result pending' : status.charAt(0).toUpperCase() + status.slice(1)}</span>; }

export default function AgyHistory({ admin = false, onOpen, onSubmit }: { admin?: boolean; onOpen: (id: string) => void; onSubmit?: () => void }) {
  const { selection: sources } = useMemberScope();
  const [data, setData] = useState<AgySubmissionPage | null>(null);
  const [search, setSearch] = useState('');
  const [query, setQuery] = useState('');
  const [status, setStatus] = useState('');
  const [page, setPage] = useState(1);
  const [reload, setReload] = useState(0);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  useEffect(() => { const timer = setTimeout(() => { setQuery(search.trim()); setPage(1); }, 300); return () => clearTimeout(timer); }, [search]);
  useEffect(() => {
    const controller = new AbortController(); setLoading(true); setError(''); setData(null);
    const params = new URLSearchParams({ page: String(page), search: query, status });
    if (!admin) params.set('sources', sources);
    request<AgySubmissionPage>(`${admin ? '/admin' : ''}/agy/submissions?${params}`, { signal: controller.signal }).then(value => {
      if (!Array.isArray(value?.items) || !Number.isFinite(value.total) || !Number.isFinite(value.page_size)) throw new Error('The submission history could not be loaded.');
      if (!controller.signal.aborted) setData(value);
    }).catch(cause => { if (!controller.signal.aborted) setError(errorText(cause)); }).finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [admin, page, query, status, reload, sources]);
  return <div className='history-page agy-history'>
    <div className='title-row'><div>{admin && <p className='eyebrow'>Account pool</p>}<h1>Submission history</h1><p className='subtitle'>{admin ? 'AGY submissions across all users.' : 'Your AGY submissions and their results.'}</p></div>{onSubmit && <button type='button' className='button secondary' onClick={onSubmit}><Plus aria-hidden='true' />Submit account</button>}</div>
    <div className={`history-toolbar ${admin ? '' : 'agy-member-history-toolbar'}`}><div className='search-field'><Search aria-hidden='true' /><input aria-label='Search AGY submissions' type='search' placeholder='Search account, alias or Return ID' value={search} onChange={event => setSearch(event.target.value)} maxLength={254} /></div>{!admin && <SourceFilter id='agy-history-source' onChange={() => setPage(1)} />}<Select id={`agy-history-${admin ? 'admin' : 'member'}-status`} label='Submission status' hiddenLabel value={status} onChange={value => { setStatus(value); setPage(1); }} options={[{ value: '', label: 'All submission states' }, { value: 'accepted', label: 'Accepted' }, { value: 'running', label: 'Running' }, { value: 'failed', label: 'Failed' }, { value: 'unknown', label: 'Result pending' }]} /><button type='button' className='button secondary icon-button' aria-label='Refresh AGY submission history' disabled={loading} onClick={() => setReload(value => value + 1)}><RefreshCw className={loading ? 'spin' : ''} aria-hidden='true' /></button></div>
    <ErrorNotice>{error}</ErrorNotice>{loading ? <Loading label='Loading AGY submissions…' /> : data ? <div className='panel history-panel'><div className='agy-history-table'><table className='history-table'><thead><tr><th>Account / plan</th><th>{admin ? 'Submitted by' : 'Source'}</th><th>Return ID / alias</th><th>Submission</th><th>Submitted</th></tr></thead><tbody>{data.items.map(item => <tr key={item.id}><td className='history-account'><button type='button' className='account-open' onClick={() => onOpen(item.id)}>{item.account}<ArrowRight aria-hidden='true' /></button><span className='row-meta'>{item.plan}</span></td><td data-label={admin ? 'Submitted by' : 'Source'}>{admin ? item.user_email || item.user?.email || '—' : item.account_source?.label === 'myself' ? 'myself' : item.account_source?.label || item.user_email || '—'}</td><td data-label='Return ID / alias'>{item.remote_id || 'Not returned'}<span className='row-meta'>{item.remote_alias || '—'}</span></td><td data-label='Submission'><Status status={item.status} /></td><td className='date-cell' data-label='Submitted'>{timestamp(item.created_at)}</td></tr>)}</tbody></table></div>{!data.items.length && <div className='empty-state'><h2>{query || status ? 'No matching submissions' : 'No AGY submissions yet'}</h2><p className='muted'>Submitted AGY accounts will appear here.</p></div>}<div className='pagination'><span className='muted small'>{data.total} submissions · Page {data.page}</span><div><button type='button' className='button secondary' aria-label='Previous page' disabled={page <= 1} onClick={() => setPage(value => value - 1)}><ChevronLeft aria-hidden='true' /></button><button type='button' className='button secondary' aria-label='Next page' disabled={data.page * data.page_size >= data.total} onClick={() => setPage(value => value + 1)}><ChevronRight aria-hidden='true' /></button></div></div></div> : error ? <button type='button' className='button secondary' onClick={() => setReload(value => value + 1)}>Try again</button> : null}
  </div>;
}

export function AgySubmissionDetails({ id, admin = false, onBack }: { id: string; admin?: boolean; onBack: () => void }) {
  const [data, setData] = useState<AgySubmissionDetail | null>(null);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  const [reload, setReload] = useState(0);
  useEffect(() => {
    const controller = new AbortController(); setData(null); setLoading(true); setError('');
    request<AgySubmissionDetail>(`${admin ? '/admin' : ''}/agy/submissions/${encodeURIComponent(id)}`, { signal: controller.signal }).then(value => {
      if (!value?.submission?.id || !Array.isArray(value.executions)) throw new Error('The submission could not be loaded.');
      if (!controller.signal.aborted) setData(value);
    }).catch(cause => { if (!controller.signal.aborted) setError(errorText(cause)); }).finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [id, admin, reload]);
  const item = data?.submission;
  return <div className='agy-submission-detail'><button type='button' className='back-link' onClick={onBack}><ArrowLeft aria-hidden='true' />AGY submission history</button><ErrorNotice>{error}</ErrorNotice>{loading ? <Loading label='Loading AGY submission…' /> : item ? <><div className='title-row'><div><h1>{item.account}</h1><p className='subtitle'>{item.plan} · {item.vendor_name || 'AGY'} · Submission #{item.id}</p></div><Status status={item.status} /></div>{item.status === 'accepted' ? <p className='notice'>The upstream accepted this submission. This does not confirm that the account is active.</p> : ['unknown', 'running'].includes(item.status) ? <p className='notice'>The submission result is pending. Do not submit this account again before checking the result.</p> : null}<section className='panel'><dl className='agy-detail-grid'><div><dt>Organization</dt><dd>AGY</dd></div><div><dt>Return ID</dt><dd>{item.remote_id || 'Not returned'}</dd></div><div><dt>Alias</dt><dd>{item.remote_alias || 'Not returned'}</dd></div><div><dt>Submitted</dt><dd>{timestamp(item.created_at)}</dd></div><div><dt>Last updated</dt><dd>{timestamp(item.updated_at)}</dd></div>{admin && <div><dt>Submitted by</dt><dd>{item.user_email || item.user?.email || '—'}</dd></div>}</dl></section><section className='panel agy-executions'><div className='section-heading'><h2>Submission attempts</h2><button className='button secondary compact' disabled={loading} onClick={() => setReload(value => value + 1)}><RefreshCw aria-hidden='true' />Refresh saved result</button></div>{data!.executions.length ? data!.executions.map(execution => <article key={execution.id}><Status status={execution.status} /><p className='muted small'>{timestamp(execution.created_at)}{execution.http_status != null && ` · HTTP ${execution.http_status}`}{execution.error_code && ` · ${execution.error_code}`}</p>{execution.message && <p>{execution.message}</p>}{execution.error_body && <div className='execution-error-body'><strong>Upstream error</strong><pre>{execution.error_body}</pre></div>}{(execution.error_body_truncated || execution.error_body_incomplete) && <p className='muted small'>The error response was truncated or incomplete.</p>}{execution.error_body_omitted_reason && !execution.error_body && <p className='muted small'>No safe error details are available for display.</p>}{execution.request_id && <p className='muted small'>Request ID: {execution.request_id}</p>}</article>) : <p className='muted'>No completed attempt details are available yet.</p>}</section></> : error ? <button className='button secondary' onClick={() => setReload(value => value + 1)}>Try again</button> : null}</div>;
}
