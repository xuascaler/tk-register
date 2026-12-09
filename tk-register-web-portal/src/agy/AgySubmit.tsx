import { useEffect, useRef, useState } from 'react';
import { ArrowRight, Check, ChevronDown, Copy, ExternalLink, FileJson, LoaderCircle, PlugZap, RefreshCw, Upload } from 'lucide-react';
import { request } from '../api';
import { ErrorNotice, Loading, PasswordField } from '../ui';
import Select from '../submissions/Select';
import { confirmedAgyFlow, confirmedAgySubmission, loadAgyVendors, uncertainAgySubmission } from './api';
import { AGY_AUTH_LIMIT, agyLocations, agyParameters, agyPlans, emptyAgyDraft, parseAgyAuthJSON, sameAgyEmail, validateAgyDraft, validateAgyProxy, type AgyDraft, type AgyErrors } from './validation';
import type { AgyFlow, AgyProxyCheck, AgySubmissionDetail, AgyVendor } from './types';
import './agy.css';

type Props = { mode: 'authorize' | 'upload'; onDirty: (dirty: boolean) => void; onBusy: (busy: boolean) => void; onCreated: (id: string) => void; onHistory: () => void };
type Stage = 'setup' | 'link' | 'mismatch' | 'accepted' | 'failed' | 'pending';
const message = (cause: unknown) => cause instanceof Error ? cause.message : 'The request could not be completed.';

export default function AgySubmit({ mode, onDirty, onBusy, onCreated, onHistory }: Props) {
  const [draft, setDraft] = useState<AgyDraft>(emptyAgyDraft);
  const [vendors, setVendors] = useState<AgyVendor[] | null>(null);
  const [vendorID, setVendorID] = useState('');
  const [metadataError, setMetadataError] = useState('');
  const [reload, setReload] = useState(0);
  const [errors, setErrors] = useState<AgyErrors>({});
  const [error, setError] = useState('');
  const [busy, setBusy] = useState('');
  const [stage, setStage] = useState<Stage>('setup');
  const [flow, setFlow] = useState<AgyFlow | null>(null);
  const [callback, setCallback] = useState('');
  const [settingsOpen, setSettingsOpen] = useState(true);
  const [fileName, setFileName] = useState('');
  const [proxyCheck, setProxyCheck] = useState<AgyProxyCheck | null>(null);
  const [proxyMessage, setProxyMessage] = useState('');
  const [result, setResult] = useState<AgySubmissionDetail | null>(null);
  const [announcement, setAnnouncement] = useState('');
  const active = useRef(false);
  const alive = useRef(true);
  const fileRevision = useRef(0);
  const clientKey = useRef('');
  const form = useRef<HTMLDivElement>(null);
  const upload = useRef<HTMLInputElement>(null);
  const vendor = vendors?.find(item => item.id === vendorID);
  const ready = Boolean(vendor?.enabled && vendor.configured);
  const terminal = stage === 'accepted' || stage === 'pending';
  const locked = Boolean(busy) || terminal;
  const dirty = JSON.stringify(draft) !== JSON.stringify(emptyAgyDraft()) || Boolean(flow) || Boolean(busy);
  useEffect(() => { alive.current = true; return () => { alive.current = false; fileRevision.current++; }; }, []);
  useEffect(() => { onDirty(dirty && stage !== 'accepted'); return () => onDirty(false); }, [dirty, stage, onDirty]);
  useEffect(() => { onBusy(Boolean(busy)); return () => onBusy(false); }, [busy, onBusy]);
  useEffect(() => {
    const controller = new AbortController();
    setMetadataError(''); setVendors(null);
    loadAgyVendors(controller.signal).then(items => {
      if (controller.signal.aborted) return;
      setVendors(items); setVendorID(current => items.some(item => item.id === current) ? current : items[0]?.id || '');
    }).catch(cause => { if (!controller.signal.aborted) setMetadataError(message(cause)); });
    return () => controller.abort();
  }, [reload]);
  function update(key: keyof AgyDraft, value: string) {
    setDraft(current => ({ ...current, [key]: value }));
    setErrors(current => ({ ...current, [key]: undefined })); setError('');
    if (key === 'auth_json') { fileRevision.current++; setFileName(''); }
    if (key === 'proxy_url') { setProxyCheck(null); setProxyMessage(''); }
  }
  function validate() {
    const invalid = validateAgyDraft(draft, mode); setErrors(invalid);
    if (!Object.keys(invalid).length) return true;
    setSettingsOpen(true);
    requestAnimationFrame(() => form.current?.querySelector<HTMLElement>(`[name="${Object.keys(invalid)[0]}"]`)?.focus());
    return false;
  }
  async function run(label: string, action: () => Promise<void>) {
    if (active.current || terminal) return;
    active.current = true; setBusy(label); setError(''); setAnnouncement('');
    try { await action(); } catch (cause) { if (alive.current) setError(message(cause)); }
    finally { active.current = false; if (alive.current) setBusy(''); }
  }
  async function testProxy() {
    const issue = validateAgyProxy(draft.proxy_url);
    if (issue || !draft.proxy_url.trim()) { setErrors(current => ({ ...current, proxy_url: issue || 'Enter a proxy URL to test.' })); return; }
    await run('Testing proxy…', async () => {
      setProxyCheck(null); setProxyMessage('');
      const response = await request<{ proxy_check: AgyProxyCheck }>('/agy/proxy-test', { method: 'POST', body: { proxy_url: draft.proxy_url.trim() } });
      const check = response?.proxy_check;
      if (!check?.ok || typeof check.ip !== 'string' || !Number.isFinite(check.elapsed_ms)) throw new Error('The proxy test result could not be confirmed.');
      if (alive.current) { setProxyCheck(check); setProxyMessage(`Connected · Exit IP ${check.ip} · ${Math.round(check.elapsed_ms)} ms`); }
    });
  }
  async function generateLink() {
    if (!ready || !validate()) return;
    await run('Generating authorization link…', async () => {
      const value = confirmedAgyFlow(await request<AgyFlow>('/agy/credential-flows', { method: 'POST', body: { vendor_id: vendorID, ...(draft.proxy_url.trim() ? { proxy_url: draft.proxy_url.trim() } : {}) } }));
      if (!alive.current) return;
      clientKey.current = crypto.randomUUID(); setFlow(value); setCallback(''); setStage('link');
      if (value.proxy_check) setProxyCheck(value.proxy_check);
    });
  }
  async function sendSubmission(authorized?: AgyFlow) {
    if (authorized && Date.parse(authorized.expires_at) <= Date.now()) throw new Error('This authorization has expired. Start a new authorization.');
    if (!clientKey.current) clientKey.current = crypto.randomUUID();
    setBusy('Submitting account…');
    try {
      const value = confirmedAgySubmission(await request<AgySubmissionDetail>('/agy/submissions', { method: 'POST', body: { vendor_id: vendorID, client_request_key: clientKey.current, parameters: agyParameters(draft, mode, authorized?.account_email), ...(authorized ? { credential_flow_id: authorized.flow_id } : {}) } }));
      if (!alive.current) return;
      setResult(value);
      setStage(value.submission.status === 'accepted' ? 'accepted' : value.submission.status === 'failed' ? 'failed' : 'pending');
      if (value.submission.status === 'failed') setError('The account was not accepted. Open the submission for details before making a new attempt.');
    } catch (cause) {
      if (!alive.current) return;
      if (uncertainAgySubmission(cause)) {
        setStage('pending'); setError('The submission result could not be confirmed. Check Submission history before making another attempt.');
      } else { setStage('failed'); setError(message(cause)); }
    }
  }
  async function exchange() {
    if (!ready || !flow || !validate()) return;
    let callbackURL: URL;
    try { callbackURL = new URL(callback.trim()); if (!['http:', 'https:'].includes(callbackURL.protocol) || !callbackURL.searchParams.get('code') || !callbackURL.searchParams.get('state')) throw new Error(); }
    catch { setError('Paste the complete callback URL, including code and state.'); return; }
    await run('Exchanging authorization and reading account information…', async () => {
      if (Date.parse(flow.expires_at) <= Date.now()) throw new Error('This authorization has expired. Start a new authorization.');
      const value = confirmedAgyFlow(await request<AgyFlow>(`/agy/credential-flows/${encodeURIComponent(flow.flow_id)}/exchange`, { method: 'POST', body: { callback_url: callbackURL.href } }), true);
      if (!alive.current) return;
      setFlow(value); setCallback('');
      if (draft.account.trim() && !sameAgyEmail(draft.account, value.account_email!)) { setStage('mismatch'); return; }
      await sendSubmission(value);
    });
  }
  async function submitUpload() {
    if (!ready || !validate()) return;
    await run('Submitting account…', () => sendSubmission());
  }
  async function readFile(file?: File) {
    if (!file) return;
    const revision = ++fileRevision.current;
    if (upload.current) upload.current.value = '';
    if (file.size > AGY_AUTH_LIMIT) { setErrors(current => ({ ...current, auth_json: 'Choose a JSON file no larger than 1 MiB.' })); return; }
    try {
      const text = await file.text(); const auth = parseAgyAuthJSON(text);
      if (!alive.current || revision !== fileRevision.current) return;
      setDraft(current => ({ ...current, auth_json: text, account: current.account || String(auth.id_token_email) })); setFileName(file.name); setErrors(current => ({ ...current, auth_json: undefined, account: undefined }));
    } catch (cause) { if (alive.current && revision === fileRevision.current) setErrors(current => ({ ...current, auth_json: message(cause) })); }
  }
  function restart() {
    setFlow(null); setCallback(''); setResult(null); setError(''); setStage('setup'); clientKey.current = ''; setProxyCheck(null); setProxyMessage('');
  }
  function nextAccount() { restart(); setDraft(current => ({ ...current, account: '', auth_json: '', proxy_url: '', remark: '' })); setFileName(''); }
  const fieldError = (key: keyof AgyDraft) => errors[key] ? <p className='field-error' id={`agy-${mode}-${key}-error`}>{errors[key]}</p> : null;
  const attrs = (key: keyof AgyDraft) => ({ id: `agy-${mode}-${key}`, name: key, value: draft[key], disabled: locked, 'aria-invalid': Boolean(errors[key]), 'aria-describedby': errors[key] ? `agy-${mode}-${key}-error` : undefined, onChange: (event: React.ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => update(key, event.target.value) });
  const select = (key: 'plan' | 'register_location', label: string, options: { value: string; label: string }[]) => <div className='field'><Select id={`agy-${mode}-${key}`} name={key} label={label} required value={draft[key]} placeholder={key === 'plan' ? 'Select a plan' : 'Select a location'} disabled={locked} invalid={Boolean(errors[key])} describedBy={errors[key] ? `agy-${mode}-${key}-error` : undefined} options={options} onChange={value => update(key, value)} />{fieldError(key)}</div>;
  const metadata = <><div className='form-grid'>{select('plan', 'Plan', agyPlans)}{select('register_location', 'Registration location', agyLocations)}</div><p className='field-help'>Select the plan that matches your account’s current subscription.</p><div className='form-grid'>{(['plan_start_time', 'plan_end_time'] as const).map(key => <div className='field' key={key}><label htmlFor={`agy-${mode}-${key}`}>{key === 'plan_start_time' ? 'Plan start date' : 'Plan end date'}</label><input {...attrs(key)} type='date' />{fieldError(key)}</div>)}</div><div className='field'><label htmlFor={`agy-${mode}-remark`}>Remark <span className='muted small'>Optional</span></label><textarea {...attrs('remark')} rows={2} placeholder='Optional notes about this account' />{fieldError('remark')}</div></>;
  const email = <div className='field'><label htmlFor={`agy-${mode}-account`}>Account email {mode === 'authorize' && <span className='muted small'>Optional</span>}</label><input {...attrs('account')} type='email' autoComplete='off' spellCheck={false} placeholder={mode === 'authorize' ? 'Read from authorization if left blank' : 'Account email'} />{fieldError('account')}<p className='field-help'>{mode === 'authorize' ? 'We’ll confirm if the authorized email differs.' : 'Must match id_token_email in Auth JSON.'}</p></div>;
  const proxy = <div className='field'><div className='authorize-proxy-row'><PasswordField {...attrs('proxy_url')} disabled={locked || Boolean(flow)} label='Proxy URL (optional)' placeholder='http://user:password@host:port' autoComplete='off' /><button type='button' className='button secondary authorize-proxy-test' disabled={locked || Boolean(flow) || !draft.proxy_url.trim()} onClick={() => void testProxy()}><PlugZap aria-hidden='true' />Test connection</button></div>{fieldError('proxy_url')}<p className={`field-help ${proxyCheck ? 'agy-positive' : ''}`} role='status'>{proxyMessage || (flow?.proxy_check ? `Connected · Exit IP ${flow.proxy_check.ip}` : 'Leave blank to connect directly.')}</p></div>;

  if (metadataError) return <div><ErrorNotice>{metadataError}</ErrorNotice><button className='button secondary' onClick={() => setReload(value => value + 1)}><RefreshCw aria-hidden='true' />Reload AGY settings</button></div>;
  if (!vendors) return <Loading label='Loading AGY settings…' />;
  return <div ref={form} className='agy-submit authorize-submit' aria-busy={Boolean(busy)}>
    {!ready && <p className='notice'>AGY submissions are not available. Ask an administrator to configure and enable the platform.</p>}
    {mode === 'authorize' && <ol className='authorize-progress agy-progress' aria-label='Account submission progress'>{[...(draft.proxy_url.trim() ? ['Check proxy'] : []), 'Authorize', 'Submit account', 'Result'].map((label, index, labels) => <li key={label} className={terminal && index === labels.length - 1 || !terminal && label === (busy === 'Submitting account…' ? 'Submit account' : flow ? 'Authorize' : draft.proxy_url.trim() ? 'Check proxy' : 'Authorize') ? 'active' : ''}><span>{index + 1}</span>{label}</li>)}</ol>}
    <div className='panel authorize-panel'>
      <section className='authorize-section'>
        <div className='section-heading'><h2>{mode === 'authorize' ? 'Account setup' : 'Account details'}</h2><span className='muted small'>{vendor?.name || 'AGY'}</span></div>
        {vendors.length > 1 && <Select id={`agy-${mode}-vendor`} label='Vendor' value={vendorID} options={vendors.map(item => ({ value: item.id, label: item.name }))} disabled={locked || Boolean(flow)} onChange={setVendorID} />}
        {mode === 'authorize' ? <>{proxy}{email}<details className='authorize-settings' open={settingsOpen} onToggle={event => setSettingsOpen(event.currentTarget.open)}><summary><div><span className='authorize-settings-label'>Account settings</span><div className='authorize-default-summary'><span>{draft.plan.replace('agy/', '') || 'Choose a plan'}{draft.register_location && ` · ${draft.register_location}`}</span><span>{draft.plan_start_time || 'Start date'} → {draft.plan_end_time || 'End date'}</span></div></div><span className='authorize-settings-edit'>Edit<ChevronDown aria-hidden='true' /></span></summary><div className='authorize-settings-body'>{metadata}</div></details></> : <>{email}{metadata}{proxy}<div className='field auth-json-field'><div className='field-heading'><label htmlFor='agy-upload-auth_json'>Auth JSON</label><button className='button secondary compact' type='button' disabled={locked} onClick={() => upload.current?.click()}><Upload aria-hidden='true' />Upload JSON</button></div><input ref={upload} type='file' hidden accept='.json,application/json' onChange={event => void readFile(event.target.files?.[0])} /><textarea {...attrs('auth_json')} className='authorize-mono' rows={8} placeholder='Paste your AGY authentication JSON here' autoComplete='off' spellCheck={false} />{fieldError('auth_json')}{fileName ? <p className='file-feedback'><Check aria-hidden='true' /><span>{fileName}</span><button type='button' className='text-link' disabled={locked} onClick={() => update('auth_json', '')}>Remove</button></p> : <p className='field-help'>Paste an object or upload a JSON file up to 1 MiB. Credentials are hidden from submission history.</p>}</div></>}
      </section>
      {mode === 'authorize' && !terminal && stage !== 'mismatch' && stage !== 'failed' && <section className='authorize-section'><div className='section-heading'><div><h2>Authorization</h2><p className='field-help'>After authorization, your account is submitted automatically.</p></div></div>{flow ? <><div className='field'><label>Authorization link</label><div className='authorize-link-row'><div className='authorize-link-display'>{flow.auth_url}</div><button type='button' className='button secondary compact' onClick={() => void navigator.clipboard.writeText(flow.auth_url || '').then(() => setAnnouncement('Authorization link copied.')).catch(() => setError('Unable to copy. Select and copy the authorization link.'))}><Copy aria-hidden='true' />Copy</button><a className='button secondary compact' href={flow.auth_url} target='_blank' rel='noreferrer'>Open<ExternalLink aria-hidden='true' /></a></div><p className='field-help'>Expires {new Date(flow.expires_at).toLocaleTimeString('en-US')}</p></div><div className='field'><label htmlFor='agy-callback'>Complete callback URL</label><textarea id='agy-callback' value={callback} onChange={event => setCallback(event.target.value)} rows={3} className='authorize-mono' disabled={locked} placeholder='Paste the full callback URL, including code and state' autoComplete='off' spellCheck={false} /></div></> : <p className='field-help'>Choose a plan and enter the required account settings before generating a link.</p>}<div className='authorize-actions'>{flow ? <button type='button' className='text-link' disabled={locked} onClick={restart}>Generate a new link</button> : <span /> }<button type='button' className='button primary' disabled={locked || !ready} onClick={() => void (flow ? exchange() : generateLink())}>{flow ? 'Authorize & submit' : 'Generate authorization link'}<ArrowRight aria-hidden='true' /></button></div></section>}
      {stage === 'mismatch' && flow && <section className='authorize-result'><h2>Confirm the authorized account</h2><p className='field-help'>The authorized email is different from the one you entered.</p><div className='authorize-result-grid'><div><span>Entered email</span><strong>{draft.account}</strong></div><div><span>Authorized email</span><strong>{flow.account_email}</strong></div></div><div className='authorize-actions'><button type='button' className='text-link' disabled={locked} onClick={restart}>Start over</button><button type='button' className='button primary' disabled={locked || !ready} onClick={() => { if (validate()) void run('Submitting account…', () => sendSubmission(flow)); }}>Submit authorized account<ArrowRight aria-hidden='true' /></button></div></section>}
      {busy && <section className='authorize-result'><Loading label={busy} /><p className='field-help'>Please keep this page open.</p></section>}
      {(terminal || stage === 'failed') && <section className='authorize-result'><h2>{stage === 'accepted' ? 'Account submitted' : stage === 'pending' ? 'Submission result pending' : 'Submission failed'}</h2><p className='field-help'>{stage === 'accepted' ? 'The upstream accepted this submission. This does not confirm that the account is active.' : stage === 'pending' ? 'Check Submission history before making another attempt. This request will not be submitted again automatically.' : 'Review the submission details before starting a new attempt.'}</p>{result && <div className='authorize-result-grid'><div><span>Account</span><strong>{result.submission.account}</strong></div><div><span>Return ID</span><strong>{result.submission.remote_id || 'Not returned'}</strong></div><div><span>Alias</span><strong>{result.submission.remote_alias || 'Not returned'}</strong></div></div>}<div className='authorize-actions'><button type='button' className='text-link' onClick={() => result ? onCreated(result.submission.id) : onHistory()}>{result ? 'View submission' : 'View submission history'}<ExternalLink aria-hidden='true' /></button>{stage === 'accepted' ? <button type='button' className='button primary' onClick={nextAccount}>Process next account<ArrowRight aria-hidden='true' /></button> : stage === 'failed' ? <button type='button' className='button secondary' onClick={restart}>Start a new attempt</button> : null}</div></section>}
      {mode === 'upload' && !terminal && stage !== 'failed' && <footer className='form-footer agy-upload-footer'><button type='button' className='text-link' onClick={onHistory}>View submission history</button><button type='button' className='button primary' disabled={locked || !ready} onClick={() => void submitUpload()}>{busy ? <LoaderCircle className='spin' aria-hidden='true' /> : <FileJson aria-hidden='true' />}{busy ? 'Submitting…' : 'Submit account'}</button></footer>}
    </div>
    <ErrorNotice>{error}</ErrorNotice><p className='authorize-announcement' role='status'>{announcement}</p>
  </div>;
}
