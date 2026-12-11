import { useEffect, useRef, useState, type ChangeEvent } from 'react';
import { ArrowLeft, ArrowRight, Check, Eye, EyeOff, LoaderCircle, PlugZap, RefreshCw } from 'lucide-react';
import { displayError, localizedError, request, type DisplayError } from '../api';
import { t, translateMessage, useLanguage } from '../i18n';
import { ErrorNotice, Loading, PasswordField } from '../ui';
import Select from '../submissions/Select';
import { importAgyRefreshToken, loadAgyVendors, submitAgyCredentialFlow, uncertainAgySubmission } from './api';
import { agyImportParameters, agyImportPlans, emptyAgyImportDraft, validateRefreshToken, validAgyImportPlan, validateAgyImportDraft, type AgyImportDraft, type AgyImportErrors } from './import-rt';
import { agyLocations, validateAgyProxy } from './validation';
import type { AgyPlan, AgyRTFlow, AgyProxyCheck, AgySubmissionDetail, AgyVendor } from './types';
import './agy-import-rt.css';

type Props = { onDirty: (dirty: boolean) => void; onBusy: (busy: boolean) => void; onCreated: (id: string) => void; onHistory: () => void };
type RowStatus = 'ready' | 'invalid' | 'submitting' | 'accepted' | 'failed' | 'pending';
type ImportRow = { email?: string; plan?: AgyPlan; status: RowStatus; error?: DisplayError; flow?: AgyRTFlow; clientKey?: string; result?: AgySubmissionDetail };
type Stage = 'form' | 'review' | 'result';
const labels: Record<RowStatus, string> = { ready: 'Ready to submit', invalid: 'Validation failed', submitting: 'Submitting…', accepted: 'Accepted', failed: 'Submission failed', pending: 'Submission result pending' };
const stepLabels = { form: 'Token & details', review: 'Review & submit', result: 'Result' };

export default function AgyImportRT({ onDirty, onBusy, onCreated, onHistory }: Props) {
  const language = useLanguage();
  const [draft, setDraft] = useState(emptyAgyImportDraft);
  const initialDraft = useRef(draft);
  const [tokenText, setTokenText] = useState('');
  const [tokenError, setTokenError] = useState('');
  const [visible, setVisible] = useState(false);
  const [resetKey, setResetKey] = useState(0);
  const [vendors, setVendors] = useState<AgyVendor[] | null>(null);
  const [vendorID, setVendorID] = useState('');
  const [metadataError, setMetadataError] = useState<DisplayError>('');
  const [reload, setReload] = useState(0);
  const [errors, setErrors] = useState<AgyImportErrors>({});
  const [error, setError] = useState<DisplayError>('');
  const [stage, setStage] = useState<Stage>('form');
  const [row, setRow] = useState<ImportRow | null>(null);
  const [busy, setBusy] = useState<'' | 'verifying' | 'submitting' | 'proxy'>('');
  const [proxyCheck, setProxyCheck] = useState<AgyProxyCheck | null>(null);
  const active = useRef(false);
  const alive = useRef(true);
  const operation = useRef<AbortController | null>(null);
  const form = useRef<HTMLDivElement>(null);
  const tokensField = useRef<HTMLInputElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const vendor = vendors?.find(item => item.id === vendorID);
  const available = Boolean(vendor?.enabled && vendor.configured);
  const dirty = stage !== 'result' && (Boolean(tokenText) || JSON.stringify(draft) !== JSON.stringify(initialDraft.current) || Boolean(row) || Boolean(busy));

  useEffect(() => { alive.current = true; return () => { alive.current = false; operation.current?.abort(); }; }, []);
  useEffect(() => { onDirty(dirty); return () => onDirty(false); }, [dirty, onDirty]);
  useEffect(() => { onBusy(Boolean(busy)); return () => onBusy(false); }, [busy, onBusy]);
  useEffect(() => { if (stage !== 'form') heading.current?.focus(); }, [stage]);
  useEffect(() => {
    const controller = new AbortController();
    setMetadataError(''); setVendors(null);
    loadAgyVendors(controller.signal).then(items => {
      if (controller.signal.aborted) return;
      setVendors(items); setVendorID(items.find(item => item.enabled && item.configured)?.id || items[0]?.id || '');
    }).catch(cause => { if (!controller.signal.aborted) setMetadataError(displayError(cause)); });
    return () => controller.abort();
  }, [reload]);

  function update(key: keyof AgyImportDraft, value: string) {
    setDraft(current => ({ ...current, [key]: value }));
    setErrors(current => ({ ...current, [key]: undefined })); setError('');
    if (key === 'proxy_url') setProxyCheck(null);
  }
  async function run(kind: Exclude<typeof busy, ''>, action: (signal: AbortSignal) => Promise<void>) {
    if (active.current) return;
    const controller = new AbortController(); operation.current = controller;
    active.current = true; setBusy(kind); setError('');
    try { await action(controller.signal); }
    catch (cause) { if (alive.current && !controller.signal.aborted) setError(displayError(cause)); }
    finally { active.current = false; if (alive.current) setBusy(''); }
  }
  async function testProxy() {
    const issue = validateAgyProxy(draft.proxy_url);
    if (issue || !draft.proxy_url.trim()) { setErrors(current => ({ ...current, proxy_url: issue || 'Enter a proxy URL to test.' })); return; }
    await run('proxy', async signal => {
      setProxyCheck(null);
      const response = await request<{ proxy_check: AgyProxyCheck }>('/agy/proxy-test', { method: 'POST', body: { proxy_url: draft.proxy_url.trim() }, signal });
      const check = response?.proxy_check;
      if (!check?.ok || typeof check.ip !== 'string' || !Number.isFinite(check.elapsed_ms)) throw new Error('The proxy test result could not be confirmed.');
      if (alive.current) setProxyCheck(check);
    });
  }
  async function verify() {
    if (!available || active.current) return;
    const token = tokenText.trim();
    const invalid = validateAgyImportDraft(draft); setErrors(invalid); setError('');
    const issue = validateRefreshToken(token); setTokenError(issue || '');
    if (issue) {
      tokensField.current?.focus(); return;
    }
    if (Object.keys(invalid).length) {
      requestAnimationFrame(() => form.current?.querySelector<HTMLElement>(`[name="${Object.keys(invalid)[0]}"]`)?.focus()); return;
    }
    await run('verifying', async signal => {
      setRow(null);
      let verified: ImportRow;
      try {
        const flow = await importAgyRefreshToken({ vendor_id: vendorID, refresh_token: token, plan: draft.plan, ...(draft.proxy_url.trim() ? { proxy_url: draft.proxy_url.trim() } : {}) }, signal);
        verified = { email: flow.account_email.trim(), plan: flow.plan, status: 'ready', flow, clientKey: crypto.randomUUID() };
      } catch (cause) { verified = { status: 'invalid', error: displayError(cause) }; }
      if (!alive.current || signal.aborted) return;
      setRow(verified); setStage('review');
    });
  }
  async function submit() {
    if (row?.status !== 'ready' || !row.flow || !row.clientKey || active.current || stage !== 'review') return;
    const { flow, clientKey } = row;
    await run('submitting', async signal => {
      setRow({ ...row, status: 'submitting' });
      let updated: ImportRow;
      if (!validAgyImportPlan(flow.plan)) updated = { ...row, flow: undefined, status: 'failed', error: 'A supported AGY plan could not be detected. Validate the refresh token again.' };
      else if (Date.parse(flow.expires_at) <= Date.now()) updated = { ...row, flow: undefined, status: 'failed', error: 'This token verification has expired. Validate the refresh token again.' };
      else {
        try {
          const result = await submitAgyCredentialFlow({ vendor_id: vendorID, credential_flow_id: flow.flow_id, client_request_key: clientKey, parameters: agyImportParameters(draft, flow.account_email) }, signal);
          const status = result.submission.status;
          updated = { ...row, flow: undefined, result, status: status === 'accepted' ? 'accepted' : status === 'failed' ? 'failed' : 'pending', ...(status === 'failed' ? { error: 'The account was not accepted. Open the submission for details before making a new attempt.' } : {}) };
        } catch (cause) {
          const uncertain = uncertainAgySubmission(cause);
          updated = { ...row, flow: undefined, status: uncertain ? 'pending' : 'failed', error: uncertain ? 'The submission result could not be confirmed. Check Submission history before making another attempt.' : displayError(cause) };
        }
      }
      if (!alive.current || signal.aborted) return;
      setRow(updated);
      // Keep only non-secret result data after the one-shot submission.
      setTokenText(''); setVisible(false); setDraft(current => ({ ...current, proxy_url: '', remark: '' })); setProxyCheck(null); setStage('result');
    });
  }
  function reset() {
    if (active.current) return;
    const fresh = emptyAgyImportDraft(); initialDraft.current = fresh;
    setDraft(fresh); setTokenText(''); setTokenError(''); setVisible(false); setRow(null); setErrors({}); setError(''); setProxyCheck(null); setStage('form'); setResetKey(value => value + 1);
    requestAnimationFrame(() => tokensField.current?.focus());
  }
  function insertToken(text: string, field: HTMLInputElement) {
    if (active.current) return;
    // Inspect clipboard/drop data before a single-line input can strip newlines.
    const issue = validateRefreshToken(text);
    if (issue) { setTokenError(issue); return; }
    const value = tokenText.slice(0, field.selectionStart ?? tokenText.length) + text.trim() + tokenText.slice(field.selectionEnd ?? tokenText.length);
    const combinedIssue = validateRefreshToken(value);
    if (combinedIssue) { setTokenError(combinedIssue); return; }
    setTokenText(value); setTokenError(''); setError('');
  }
  const fieldError = (key: keyof AgyImportDraft) => {
    const issue = errors[key]; return issue ? <p className='field-error' id={`agy-rt-${key}-error`}>{translateMessage(issue)}</p> : null;
  };
  const attrs = (key: keyof AgyImportDraft) => ({ id: `agy-rt-${key}`, name: key, value: draft[key], disabled: Boolean(busy), 'aria-invalid': Boolean(errors[key]), 'aria-describedby': errors[key] ? `agy-rt-${key}-error` : undefined, onChange: (event: ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => update(key, event.target.value) });
  const progressText = busy === 'proxy' ? t('Testing proxy…') : busy === 'verifying' ? t('Validating RT…') : busy === 'submitting' ? t('Submitting account…') : '';

  if (metadataError) return <div><ErrorNotice>{metadataError}</ErrorNotice><button type='button' className='button secondary' onClick={() => setReload(value => value + 1)}><RefreshCw aria-hidden='true' />{t('Reload AGY settings')}</button></div>;
  if (!vendors) return <Loading label='Loading AGY settings…' />;
  return <div className='agy-submit authorize-submit agy-import-rt' ref={form} aria-busy={Boolean(busy)}>
    {!available && <p className='notice'>{t('AGY submissions are not available. Ask an administrator to configure and enable the platform.')}</p>}
    <div className='panel authorize-panel'>
      <div className='agy-rt-platform'><span>{t('Vendor')}</span><strong>{vendor?.name || 'AGY'}</strong>{vendors.length > 1 && <Select id='agy-rt-vendor' hiddenLabel label={t('Vendor')} value={vendorID} disabled={Boolean(busy) || stage !== 'form'} options={vendors.map(item => ({ value: item.id, label: item.name }))} onChange={setVendorID} />}</div>
      <ol className='authorize-progress agy-rt-steps' aria-label={t('Import steps')}>{(['form', 'review', 'result'] as const).map((step, index) => <li key={step} className={stage === step ? 'active' : ''} aria-current={stage === step ? 'step' : undefined}><span>{index + 1}</span>{t(stepLabels[step])}</li>)}</ol>
      {stage === 'form' ? <>
        <section className='authorize-section' key={resetKey}>
          <div className='field'>
            <div className='field-heading'><label htmlFor='agy-rt-tokens'>{t('Refresh token')}</label><button type='button' className='text-link' aria-pressed={visible} disabled={Boolean(busy)} onClick={() => setVisible(value => !value)}>{visible ? <EyeOff aria-hidden='true' /> : <Eye aria-hidden='true' />}{t(visible ? 'Hide' : 'Show')}</button></div>
            <input ref={tokensField} id='agy-rt-tokens' type={visible ? 'text' : 'password'} className='authorize-mono' value={tokenText} disabled={Boolean(busy)}
              onChange={event => { setTokenText(event.target.value); setTokenError(''); setError(''); }}
              onPaste={event => { event.preventDefault(); insertToken(event.clipboardData.getData('text/plain'), event.currentTarget); }}
              onDrop={event => { event.preventDefault(); insertToken(event.dataTransfer.getData('text/plain'), event.currentTarget); }}
              autoComplete='off' autoCapitalize='none' spellCheck={false} required aria-invalid={Boolean(tokenError)} aria-describedby={`agy-rt-token-help${tokenError ? ' agy-rt-token-error' : ''}`} placeholder={t('Paste a refresh token')} />
            <p id='agy-rt-token-help' className='field-help'>{t('Enter one RT at a time. Account email is detected automatically.')}</p>
            {tokenError && <p id='agy-rt-token-error' className='field-error' role='alert'>{translateMessage(tokenError)}</p>}
          </div>
          <div className='section-heading'><h2>{t('Account details')}</h2></div>
          <div className='form-grid'>
          <div className='field'><Select id='agy-rt-plan' name='plan' label={t('Plan')} required value={draft.plan} disabled={Boolean(busy)} invalid={Boolean(errors.plan)} describedBy={errors.plan ? 'agy-rt-plan-error' : 'agy-rt-plan-help'} options={agyImportPlans.map(option => ({ ...option, label: option.value === 'auto' ? t('Auto') : option.label }))} onChange={value => update('plan', value)} />{fieldError('plan')}</div>
          <div className='field'><Select id='agy-rt-register_location' name='register_location' label={t('Registration location')} required value={draft.register_location} disabled={Boolean(busy)} invalid={Boolean(errors.register_location)} describedBy={errors.register_location ? 'agy-rt-register_location-error' : undefined} placeholder={t('Select a location')} options={agyLocations.map(option => ({ ...option, label: t(option.label) }))} onChange={value => update('register_location', value)} />{fieldError('register_location')}</div>
          </div>
          <p id='agy-rt-plan-help' className='field-help'>{t('Auto detects the account plan. Choose Pro, Ultra 5x, or Ultra 20x to use your selection instead.')}</p>
          <div className='field'><label htmlFor='agy-rt-register_time'>{t('Registration date')}</label><input {...attrs('register_time')} type='date' required max={draft.plan_start_time || undefined} />{fieldError('register_time')}</div>
          <div className='form-grid'>{(['plan_start_time', 'plan_end_time'] as const).map(key => <div className='field' key={key}><label htmlFor={`agy-rt-${key}`}>{t(key === 'plan_start_time' ? 'Plan start date' : 'Plan end date')}</label><input {...attrs(key)} type='date' required />{fieldError(key)}</div>)}</div>
          <div className='field'><div className='authorize-proxy-row'><PasswordField {...attrs('proxy_url')} label={t('Proxy URL (optional)')} autoComplete='off' placeholder='http://user:password@host:port' /><button type='button' className='button secondary authorize-proxy-test' disabled={Boolean(busy) || !draft.proxy_url.trim()} onClick={() => void testProxy()}><PlugZap aria-hidden='true' />{t('Test connection')}</button></div>{fieldError('proxy_url')}<p className='field-help' role='status'>{proxyCheck ? t('Connected · Exit IP {{ip}} · {{elapsed}} ms', { ip: proxyCheck.ip, elapsed: Math.round(proxyCheck.elapsed_ms).toLocaleString(language) }) : t('Leave blank to connect directly.')}</p></div>
          <details className='agy-rt-remark'><summary>{t('Remark')} <span className='muted small'>{t('Optional')}</span></summary><label className='sr-only' htmlFor='agy-rt-remark'>{t('Remark')}</label><textarea {...attrs('remark')} rows={2} maxLength={2000} placeholder={t('Optional notes about this account')} />{fieldError('remark')}</details>
          <ErrorNotice>{error}</ErrorNotice>
        </section>
        <footer className='agy-rt-footer'><span className='field-help'>{t('Review the account before submitting.')}</span><div className='authorize-small-actions'><button type='button' className='button secondary' disabled={Boolean(busy) || !tokenText} onClick={() => { setTokenText(''); setTokenError(''); setError(''); tokensField.current?.focus(); }}>{t('Clear token')}</button><button type='button' className='button primary' disabled={Boolean(busy) || !available} onClick={() => void verify()}>{t('Validate RT')}<ArrowRight aria-hidden='true' /></button></div></footer>
      </> : <>
        <section className='authorize-section'>
          <div className='section-heading'><h2 ref={heading} tabIndex={-1}>{t(stage === 'review' ? 'Review account' : 'Import result')}</h2></div>
          <div className='agy-rt-summary'><span>{t('Registration date')}: {draft.register_time}</span><span>{t(agyLocations.find(item => item.value === draft.register_location)?.label || draft.register_location)}</span><span>{draft.plan_start_time} → {draft.plan_end_time}</span>{stage === 'review' && <span>{t(draft.proxy_url.trim() ? 'Custom proxy' : 'Direct connection')}</span>}</div>
          {stage === 'result' && row?.status === 'pending' && <p className='notice'>{t('Check Submission history before making another attempt. This request will not be submitted again automatically.')}</p>}
          {row && <div className='agy-rt-rows'><article className='agy-rt-row'><div className='agy-rt-row-body'><strong>{row.email || t('Refresh token')}</strong>{row.plan && <p className='agy-rt-detected-plan'>{t(draft.plan === 'auto' ? 'Detected plan' : 'Selected plan')}: <span>{row.plan}</span></p>}{row.error && <p className='field-help'>{localizedError(row.error)}</p>}{row.status === 'accepted' && <><p className='field-help'>{t('The accepted account is waiting for its first sync. Submission does not confirm account availability.')}</p><dl className='agy-rt-result-meta'><div><dt>{t('Return ID')}</dt><dd>{row.result?.submission.remote_id}</dd></div><div><dt>{t('Alias')}</dt><dd>{row.result?.submission.remote_alias}</dd></div></dl></>}{row.result && <button type='button' className='text-link' disabled={Boolean(busy)} onClick={() => onCreated(row.result!.submission.id)}>{t('View submission')}</button>}</div><span className={`agy-status agy-status-${row.status === 'accepted' || row.status === 'ready' ? 'accepted' : row.status === 'pending' || row.status === 'submitting' ? 'unknown' : 'failed'}`}>{row.status === 'ready' && <Check aria-hidden='true' />}{t(labels[row.status])}</span></article></div>}
          {stage === 'review' && row?.status !== 'ready' && <p className='field-help'>{t('Go back to correct the refresh token and validate it again.')}</p>}
          <ErrorNotice>{error}</ErrorNotice>
        </section>
        <footer className='agy-rt-footer'>{stage === 'review' ? <><button type='button' className='text-link' disabled={Boolean(busy)} onClick={() => { setRow(null); setStage('form'); requestAnimationFrame(() => tokensField.current?.focus()); }}><ArrowLeft aria-hidden='true' />{t('Back')}</button><button type='button' className='button primary' disabled={Boolean(busy) || row?.status !== 'ready'} onClick={() => void submit()}>{t('Submit account')}<ArrowRight aria-hidden='true' /></button></> : <><button type='button' className='text-link' onClick={onHistory}>{t('View submission history')}</button><button type='button' className='button primary' onClick={reset}>{t('Process next account')}<ArrowRight aria-hidden='true' /></button></>}</footer>
      </>}
    </div>
    <div className='agy-rt-progress' role='status' aria-live='polite'>{busy && <><LoaderCircle className='spin' aria-hidden='true' />{progressText}</>}</div>
  </div>;
}
