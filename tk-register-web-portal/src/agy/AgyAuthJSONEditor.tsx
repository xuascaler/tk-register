import { Check, Copy, Globe, ExternalLink, LoaderCircle, LockKeyhole, PlugZap, RefreshCw, Upload, UserRound, X } from 'lucide-react';
import { useEffect, useId, useRef, useState, type ChangeEvent } from 'react';
import { errorMessage, request } from '../api';
import { ErrorNotice, Loading, PasswordField } from '../ui';
import { t, translateMessage, useLanguage } from '../i18n';
import { AuthFieldError } from '../submissions/validation';
import { authJSONUpdateError, localizeAuthJSONMessage, type AuthJSONEligibility } from '../accounts/auth-json';
import { formatTime, statusLabel, statusTone } from '../accounts/helpers';
import type { SyncedAccount } from '../accounts/types';
import { AGY_AUTH_LIMIT, validateAgyProxy } from './validation';
import type { AgyProxyCheck } from './types';
import { agyAuthProxyInput, agyRTAuthInput, readAgyAuthSavedProxy, type AgyAuthProxyMode, type AgyAuthSavedProxy, agyAuthDocument, agyAuthFlowStorageKey, agyAuthUnknownMessage, confirmedAgyAuthResult, readAgyAuthFlow, readAgyAuthReference, type AgyAuthJSONFlow, type AgyAuthJSONResult } from './auth-json';
import './agy-auth-json.css';

export default function AgyAuthJSONEditor({ account, userID, endpoint, onClose, onSaved }: {
  account: SyncedAccount; userID: number; endpoint: string; onClose: () => void; onSaved: (result: AgyAuthJSONResult) => void;
}) {
  useLanguage();
  const path = `${endpoint}/${encodeURIComponent(account.id)}/auth-json`;
  const storageKey = agyAuthFlowStorageKey(userID, path);
  const dialog = useRef<HTMLDialogElement>(null);
  const textarea = useRef<HTMLTextAreaElement>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const pending = useRef<AbortController | null>(null);
  const mounted = useRef(false);
  const reading = useRef(0);
  const [mode, setMode] = useState<'authorize' | 'upload' | 'rt'>('authorize');
  const [checking, setChecking] = useState(true);
  const [eligibility, setEligibility] = useState<AuthJSONEligibility | null>(null);
  const [checkError, setCheckError] = useState('');
  const [checkAttempt, setCheckAttempt] = useState(0);
  const [busy, setBusy] = useState('');
  const [restoring, setRestoring] = useState(false);
  const [raw, setRaw] = useState('');
  const [fileName, setFileName] = useState('');
  const [validFormat, setValidFormat] = useState(false);
  const [error, setError] = useState<string | AuthFieldError>('');
  const [uncertain, setUncertain] = useState(false);
  const [proxy, setProxy] = useState('');
  const [refreshToken, setRefreshToken] = useState('');
  const [rtProxyMode, setRTProxyMode] = useState<AgyAuthProxyMode>('saved');
  const [rtProxy, setRTProxy] = useState('');
  const [rtSavedProxy, setRTSavedProxy] = useState<AgyAuthSavedProxy | null>(null);
  const [rtProxyLoading, setRTProxyLoading] = useState(false);
  const [rtProxyError, setRTProxyError] = useState('');
  const [rtProxyAttempt, setRTProxyAttempt] = useState(0);
  const [rtProxyCheck, setRTProxyCheck] = useState<AgyProxyCheck | null>(null);
  const [proxyCheck, setProxyCheck] = useState<AgyProxyCheck | null>(null);
  const [flow, setFlow] = useState<AgyAuthJSONFlow | null>(null);
  const [callback, setCallback] = useState('');
  const [copied, setCopied] = useState(false);
  const [saved, setSaved] = useState<AgyAuthJSONResult | null>(null);
  const [now, setNow] = useState(Date.now);
  const id = useId();

  function clearReference() { try { sessionStorage.removeItem(storageKey); } catch { /* Optional storage. */ } }
  function remember(value: AgyAuthJSONFlow) {
    try { sessionStorage.setItem(storageKey, JSON.stringify({ flow_id: value.flow_id, expires_at: value.expires_at })); } catch { /* Optional storage. */ }
  }
  function complete(value: unknown) {
    const result = confirmedAgyAuthResult(value);
    clearReference(); setRaw(''); setCallback(''); setProxy(''); setRefreshToken(''); setRTProxy(''); setRTProxyCheck(null); setFileName(''); setError(''); setUncertain(false); setSaved(result);
  }
  function applyFlow(value: unknown) {
    const next = readAgyAuthFlow(value, account.id, account.account);
    setFlow(next); remember(next);
    if (next.status === 'updated') complete(next.result);
    else if (['unknown', 'updating'].includes(next.status)) { setUncertain(true); setError(agyAuthUnknownMessage); }
    else if (next.status === 'exchanging') setError('Google authorization is still being checked. Check its result before continuing.');
    else if (['exchange_failed', 'failed', 'rejected'].includes(next.status)) setError('This authorization has finished an unsuccessful attempt. Start a new authorization to continue.');
    else setError(uncertain ? agyAuthUnknownMessage : '');
    return next;
  }

  useEffect(() => {
    mounted.current = true;
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const overflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden'; dialog.current?.showModal();
    return () => {
      mounted.current = false; reading.current++; pending.current?.abort();
      if (textarea.current) textarea.current.value = '';
      if (fileInput.current) fileInput.current.value = '';
      dialog.current?.close(); document.body.style.overflow = overflow; previous?.focus();
    };
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    setChecking(true); setCheckError(''); setEligibility(null);
    request<AuthJSONEligibility>(path, { signal: controller.signal }).then(value => {
      if (controller.signal.aborted || !mounted.current) return;
      if (!value || typeof value.editable !== 'boolean' || value.account?.trim().toLowerCase() !== account.account.trim().toLowerCase()) throw new Error('Could not check whether this account can be updated. Please try again.');
      setEligibility(value);
    }).catch(cause => { if (!controller.signal.aborted && mounted.current) setCheckError(errorMessage(cause)); })
      .finally(() => { if (!controller.signal.aborted && mounted.current) setChecking(false); });
    return () => controller.abort();
  }, [path, checkAttempt]);
  useEffect(() => {
    let reference = null;
    try { reference = readAgyAuthReference(sessionStorage.getItem(storageKey)); } catch { /* Optional storage. */ }
    if (!reference) { clearReference(); return; }
    const controller = new AbortController(); setRestoring(true);
    request(`${path}/flows/${encodeURIComponent(reference.flow_id)}`, { signal: controller.signal }).then(value => {
      if (!controller.signal.aborted && mounted.current) applyFlow(value);
    }).catch(cause => {
      if (controller.signal.aborted || !mounted.current) return;
      // An unavailable saved result must not silently become a new update.
      setUncertain(true); setError('The saved AGY authorization could not be loaded. Reload the page to check its result before starting again.');
    }).finally(() => { if (!controller.signal.aborted && mounted.current) setRestoring(false); });
    return () => controller.abort();
  }, [path]);
  useEffect(() => {
    if (mode !== 'rt' || saved || checking || !eligibility?.editable) return;
    const controller = new AbortController();
    setRTProxyLoading(true); setRTSavedProxy(null); setRTProxyError('');
    request(`${path}/rt`, { signal: controller.signal }).then(value => {
      if (!controller.signal.aborted && mounted.current) setRTSavedProxy(readAgyAuthSavedProxy(value));
    }).catch(cause => {
      if (!controller.signal.aborted && mounted.current) setRTProxyError(errorMessage(cause));
    }).finally(() => { if (!controller.signal.aborted && mounted.current) setRTProxyLoading(false); });
    return () => controller.abort();
  }, [path, mode, saved, checking, eligibility?.editable, rtProxyAttempt]);
  useEffect(() => {
    if (!flow) return;
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [flow]);
  useEffect(() => {
    if ((!raw && !callback && !refreshToken && !flow && !busy) || saved) return;
    const preventLeave = (event: BeforeUnloadEvent) => { event.preventDefault(); event.returnValue = ''; };
    window.addEventListener('beforeunload', preventLeave);
    return () => window.removeEventListener('beforeunload', preventLeave);
  }, [raw, callback, refreshToken, flow, busy, saved]);

  const expired = !!flow && Date.parse(flow.expires_at) <= now;
  const allowed = !checking && !restoring && eligibility?.editable === true;
  const blocked = !!busy || !!pending.current || uncertain || restoring;
  const rtConnectionReady = rtProxyMode !== 'saved' || (!rtProxyLoading && !rtProxyError && !!rtSavedProxy);
  const unresolved = !!flow && ['exchanging', 'updating', 'unknown'].includes(flow.status);
  function close() {
    if (pending.current || busy || restoring) return;
    if (saved) { onSaved(saved); return; }
    if ((raw.trim() || callback.trim() || refreshToken.trim() || flow) && !window.confirm(t('Discard the entered credentials and close the editor?'))) return;
    // Preserve an uncertain operation reference so reopening can check its result.
    if (!uncertain && !unresolved) clearReference();
    onClose();
  }
  async function run(label: string, action: (signal: AbortSignal) => Promise<void>, mutation = false) {
    if (pending.current || restoring) return;
    const controller = new AbortController(); pending.current = controller; setBusy(label); setError('');
    try { await action(controller.signal); }
    catch (cause) {
      if (controller.signal.aborted || !mounted.current) return;
      if (mutation) {
        const problem = authJSONUpdateError(cause);
        setUncertain(problem.uncertain); setError(problem.uncertain ? agyAuthUnknownMessage : problem.message);
      } else setError(cause instanceof AuthFieldError ? cause : errorMessage(cause));
    } finally { if (pending.current === controller) { pending.current = null; if (mounted.current) setBusy(''); } }
  }
  function checkDocument(value: string) {
    try { agyAuthDocument(value, account.account); setValidFormat(true); if (!uncertain) setError(''); return true; }
    catch (cause) { setValidFormat(false); setError(cause instanceof AuthFieldError ? cause : errorMessage(cause)); return false; }
  }
  async function upload(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0]; event.target.value = '';
    if (!file || !allowed || blocked) return;
    const attempt = ++reading.current;
    if (file.size > AGY_AUTH_LIMIT) { setError('Auth JSON must be 1 MiB or smaller.'); return; }
    setBusy('Reading…');
    try {
      const value = await file.text();
      if (!mounted.current || reading.current !== attempt) return;
      setRaw(value); setFileName(file.name); checkDocument(value);
    } catch { if (mounted.current) setError('The JSON file could not be read. Try again.'); }
    finally { if (mounted.current && reading.current === attempt) setBusy(''); }
  }
  function changeMode(next: 'authorize' | 'upload' | 'rt') {
    if (blocked || unresolved) return;
    if (next === mode) return;
    clearReference(); setFlow(null); setCallback(''); setRaw(''); setFileName(''); setValidFormat(false);
    setRefreshToken(''); setRTProxy(''); setRTProxyMode('saved'); setRTProxyCheck(null);
    setMode(next); setError('');
    if (next === 'upload') requestAnimationFrame(() => textarea.current?.focus());
  }
  async function testProxy() {
    const problem = validateAgyProxy(proxy);
    if (problem || !proxy.trim()) { setError(problem || 'Enter a proxy URL to test.'); return; }
    await run('Testing connection…', async signal => {
      const value = await request<{ proxy_check: AgyProxyCheck }>(`${path}/flows/proxy-test`, { method: 'POST', body: { proxy_url: proxy.trim() }, signal });
      if (!value?.proxy_check?.ok || !value.proxy_check.ip || !Number.isFinite(value.proxy_check.elapsed_ms)) throw new Error('The proxy test result could not be confirmed.');
      if (!signal.aborted) setProxyCheck(value.proxy_check);
    });
  }
  async function testRTProxy() {
    if (!allowed || blocked || !rtConnectionReady || rtProxyMode === 'direct' || (rtProxyMode === 'saved' && !rtSavedProxy?.has_proxy)) return;
    let body;
    try { body = agyAuthProxyInput(rtProxyMode, rtProxy); } catch (cause) { setError(errorMessage(cause)); return; }
    await run('Testing connection…', async signal => {
      const value = await request<{ proxy_check: AgyProxyCheck }>(`${path}/rt/proxy-test`, { method: 'POST', body, signal });
      if (!value?.proxy_check?.ok || !value.proxy_check.ip || !Number.isFinite(value.proxy_check.elapsed_ms)) throw new Error('The proxy test result could not be confirmed.');
      if (!signal.aborted) setRTProxyCheck(value.proxy_check);
    });
  }
  async function start() {
    if (!allowed || blocked) return;
    const problem = validateAgyProxy(proxy); if (problem) { setError(problem); return; }
    await run('Generating authorization link…', async signal => {
      const value = await request(`${path}/flows/start`, { method: 'POST', body: proxy.trim() ? { proxy_url: proxy.trim() } : {}, signal });
      if (!signal.aborted) { applyFlow(value); setCallback(''); }
    });
  }
  async function exchange() {
    if (!allowed || blocked || !flow || expired || flow.status !== 'awaiting_code') return;
    let url: URL;
    try { url = new URL(callback.trim()); if (!['http:', 'https:'].includes(url.protocol) || !url.searchParams.get('code') || !url.searchParams.get('state')) throw new Error(); }
    catch { setError('Paste the complete callback URL, including code and state.'); return; }
    await run('Checking Google authorization…', async signal => {
      setFlow(current => current && { ...current, status: 'exchanging' });
      try {
        const value = await request(`${path}/flows/${encodeURIComponent(flow.flow_id)}/exchange`, { method: 'POST', body: { callback_url: url.href }, signal });
        if (!signal.aborted) { applyFlow(value); setCallback(''); }
      } catch (cause) {
        if (!signal.aborted) {
          try { applyFlow(await request(`${path}/flows/${encodeURIComponent(flow.flow_id)}`, { signal })); } catch { /* Keep exchanging; never resend a possibly consumed code. */ }
        }
        throw cause;
      }
    });
  }
  async function save() {
    if (!allowed || blocked || unresolved || (mode === 'authorize' && (!flow || flow.status !== 'ready' || expired))) return;
    if (mode === 'rt') {
      if (!rtConnectionReady) return;
      let body;
      try { body = agyRTAuthInput(refreshToken, rtProxyMode, rtProxy); }
      catch (cause) { setError(errorMessage(cause)); return; }
      await run('Updating credentials…', async signal => {
        const value = await request(`${path}/rt`, { method: 'POST', body, signal });
        if (!signal.aborted) complete(value);
      }, true);
      return;
    }
    let body: { auth_json: string } | { flow_id: string };
    if (mode === 'upload') {
      try { body = { auth_json: agyAuthDocument(raw, account.account) }; }
      catch (cause) { setError(cause instanceof AuthFieldError ? cause : errorMessage(cause)); textarea.current?.focus(); return; }
    } else body = { flow_id: flow!.flow_id };
    await run('Updating credentials…', async signal => {
      const value = await request(path, { method: 'POST', body, signal });
      if (!signal.aborted) complete(value);
    }, true);
  }
  async function recover() {
    if (!flow) return;
    await run('Checking authorization result…', async signal => {
      const value = await request(`${path}/flows/${encodeURIComponent(flow.flow_id)}`, { signal });
      if (!signal.aborted) applyFlow(value);
    });
  }
  function restart() {
    if (blocked || unresolved) return;
    clearReference(); setFlow(null); setCallback(''); setError(''); setProxyCheck(null);
  }

  return <dialog ref={dialog} className='account-auth-dialog agy-auth-json-dialog' aria-labelledby={`${id}-heading`} onCancel={event => { event.preventDefault(); close(); }}>
    <div className='account-auth-dialog-heading'><div><h2 id={`${id}-heading`}>{t('Update Auth JSON')}</h2><p>{t('Replace the Google credentials for this AGY account.')}</p></div><button type='button' className='account-auth-close' aria-label={t('Close dialog')} disabled={!!busy || restoring} onClick={close}><X aria-hidden='true' /></button></div>
    <div className='account-auth-dialog-body account-auth-common'>
      <div className='account-auth-identity'><span className='account-auth-identity-icon'><UserRound aria-hidden='true' /></span><div><strong>{account.account}<LockKeyhole className='account-auth-email-lock' aria-label={t('Account email is locked')} /></strong><span>{eligibility?.plan || account.plan} · {account.vendor_name}</span><span>{t('Account ID')} {account.platform_account_id || '—'}</span></div>{!saved && <span className={`usage-status ${statusTone(account.snapshot?.account_status)}`}>{statusLabel(account.snapshot?.account_status)}</span>}</div>
      {!saved && <div className='account-auth-tabs' role='tablist' aria-label={t('Update method')}>{(['authorize', 'upload', 'rt'] as const).map(value => <button key={value} type='button' role='tab' id={`${id}-${value}-tab`} aria-selected={mode === value} aria-controls={`${id}-${value}-panel`} disabled={blocked || unresolved} onClick={() => changeMode(value)}>{t(value === 'authorize' ? 'Authorize & update' : value === 'upload' ? 'Upload Auth JSON' : 'Update with RT')}</button>)}</div>}
      {!saved && (checking ? <Loading label='Checking the latest account information…' /> : checkError ? <div className='account-auth-check'><ErrorNotice>{translateMessage(checkError)}</ErrorNotice><button type='button' className='button pale' disabled={blocked} onClick={() => setCheckAttempt(value => value + 1)}><RefreshCw aria-hidden='true' />{t('Try again')}</button></div> : !eligibility?.editable ? <div className='account-auth-unavailable' role='status'><LockKeyhole aria-hidden='true' /><p>{translateMessage(eligibility?.reason || 'The vendor does not allow Auth JSON updates for this account right now.')}</p><button type='button' className='usage-text-button' disabled={blocked} onClick={() => setCheckAttempt(value => value + 1)}>{t('Check again')}</button></div> : null)}
      {restoring && <Loading label='Restoring Google authorization…' />}
    </div>
    {saved ? <><div className='account-auth-dialog-body account-auth-success' role='status'><span className='account-auth-success-icon'><Check aria-hidden='true' /></span><h3>{t('Auth JSON updated')}</h3><p>{account.account}</p><p>{t('Refresh the account page manually later to see its latest status.')}</p></div><div className='account-auth-dialog-footer'><button type='button' className='button primary' onClick={close}>{t('Back to account')}</button></div></> : <>
      <div className='account-auth-authorize' id={`${id}-authorize-panel`} role='tabpanel' aria-labelledby={`${id}-authorize-tab`} hidden={mode !== 'authorize'}>
        <div className='account-auth-authorize-body'>
          <div className='account-auth-proxy'><div className='authorize-proxy-row'><PasswordField label='Proxy URL (optional)' value={proxy} disabled={!allowed || blocked || !!flow} autoComplete='off' placeholder='http://user:password@host:port' onChange={event => { setProxy(event.target.value); setProxyCheck(null); }} /><button type='button' className='button secondary authorize-proxy-test' disabled={!allowed || blocked || !!flow || !proxy.trim()} onClick={() => void testProxy()}><PlugZap aria-hidden='true' />{t('Test connection')}</button></div><p className='field-help'>{t('Used only for this Google authorization. The account’s saved proxy will not change. Leave blank to connect directly.')}</p>{(proxyCheck || flow?.proxy_check) && <p className='field-help agy-positive' role='status'>{t('Connected · Exit IP {{ip}}', { ip: (proxyCheck || flow?.proxy_check)!.ip })}</p>}</div>
          {!flow ? <button type='button' className='button pale' disabled={!allowed || blocked} onClick={() => void start()}><ExternalLink aria-hidden='true' />{t('Generate authorization link')}</button> : <div className='account-auth-authorization'>
            <p className='field-help'>{t('Authorization expires at {{time}}', { time: formatTime(flow.expires_at) })}</p>
            {expired && <p className='notice error'>{t('This Google authorization has expired. Start again.')}</p>}
            {flow.status === 'awaiting_code' && !expired && <><p className='field-help'>{t('Open Google authorization and sign in with {{account}}.', { account: account.account })}</p><div className='agy-auth-link-actions'><a className='button pale' href={flow.auth_url} target='_blank' rel='noopener noreferrer'><ExternalLink aria-hidden='true' />{t('Open Google authorization')}</a><button type='button' className='button secondary' onClick={() => { void navigator.clipboard.writeText(flow.auth_url || '').then(() => setCopied(true)).catch(() => setError('Could not copy the authorization link. Open it directly.')); }}><Copy aria-hidden='true' />{t(copied ? 'Copied' : 'Copy link')}</button></div><div className='field'><label htmlFor={`${id}-callback`}>{t('Complete callback URL')}</label><textarea id={`${id}-callback`} className='authorize-mono' value={callback} disabled={blocked || !allowed} autoComplete='off' spellCheck={false} onChange={event => setCallback(event.target.value)} placeholder={t('Paste the full callback URL, including code and state')} /></div><button type='button' className='button pale' disabled={!allowed || blocked || !callback.trim()} onClick={() => void exchange()}>{t('Verify Google authorization')}</button></>}
            {flow.status === 'ready' && !expired && <div className='agy-auth-ready' role='status'><Check aria-hidden='true' /><div><strong>{t('Google authorization verified')}</strong><p>{flow.account_email}</p><p>{t('Confirm below to update this account’s Auth JSON.')}</p></div></div>}
            {(unresolved || uncertain) && <button type='button' className='button pale' disabled={!!busy || restoring} onClick={() => void recover()}><RefreshCw aria-hidden='true' />{t('Check authorization result')}</button>}
            {!unresolved && !uncertain && <button type='button' className='usage-text-button' disabled={blocked} onClick={restart}>{t('Start a new authorization')}</button>}
          </div>}
        </div>
      </div>
      <div className='account-auth-dialog-body agy-auth-rt-body' id={`${id}-rt-panel`} role='tabpanel' aria-labelledby={`${id}-rt-tab`} hidden={mode !== 'rt'}>
        <PasswordField label='Refresh Token' value={refreshToken} disabled={!allowed || blocked} required autoComplete='off' autoCapitalize='none' spellCheck={false} placeholder={t('Paste this account’s Refresh Token')} onPaste={event => { if (/\s|\u0000/u.test(event.clipboardData.getData('text').trim())) { event.preventDefault(); setError('Provide one refresh token per request.'); } }} onChange={event => { setRefreshToken(event.target.value); if (!uncertain) setError(''); }} />
        <p className='field-help'>{t('Update one account at a time. Enter a single refresh token.')}</p>
        <fieldset className='agy-auth-rt-proxy'><legend>{t('Connection for obtaining credentials')}</legend>
          <div className='agy-auth-proxy-options' role='group' aria-label={t('Connection for this update')}>{(['saved', 'custom', 'direct'] as const).map(value => <button key={value} type='button' disabled={!allowed || blocked} aria-pressed={rtProxyMode === value} onClick={() => { setRTProxyMode(value); setRTProxyCheck(null); if (!uncertain) setError(''); }}>{t(value === 'saved' ? 'Account’s saved proxy' : value === 'custom' ? 'Temporary proxy' : 'Direct connection')}</button>)}</div>
          {rtProxyMode === 'saved' && (rtProxyLoading ? <Loading label='Loading the saved proxy…' /> : rtProxyError ? <div className='agy-auth-proxy-error'><ErrorNotice>{translateMessage(rtProxyError)}</ErrorNotice><button type='button' className='usage-text-button' disabled={blocked} onClick={() => setRTProxyAttempt(value => value + 1)}>{t('Try again')}</button></div> : rtSavedProxy && (rtSavedProxy.has_proxy ? <div className='agy-auth-rt-proxy-row'><input className='agy-auth-saved-proxy' aria-label={t('Account’s saved proxy')} value={rtSavedProxy.proxy_url_masked} readOnly /><button type='button' className='button secondary' disabled={!allowed || blocked} onClick={() => void testRTProxy()}><PlugZap aria-hidden='true' />{t('Test connection')}</button></div> : <p className='agy-auth-direct'><Globe aria-hidden='true' />{t('This account uses a direct connection.')}</p>))}
          {rtProxyMode === 'custom' && <div className='agy-auth-rt-proxy-row'><PasswordField label='Temporary proxy URL' value={rtProxy} disabled={!allowed || blocked} autoComplete='off' placeholder='http://user:password@host:port' onChange={event => { setRTProxy(event.target.value); setRTProxyCheck(null); }} /><button type='button' className='button secondary' disabled={!allowed || blocked || !rtProxy.trim()} onClick={() => void testRTProxy()}><PlugZap aria-hidden='true' />{t('Test connection')}</button></div>}
          {rtProxyMode === 'direct' && <p className='agy-auth-direct'><Globe aria-hidden='true' />{t('Connect directly to Google for this update.')}</p>}
          <p className='field-help'>{t('Used only to obtain credentials for this update. The account’s saved proxy will not change.')}</p>
          {rtProxyCheck && <p className='field-help agy-positive' role='status'><Check aria-hidden='true' />{t('Connected · Exit IP {{ip}}', { ip: rtProxyCheck.ip })}</p>}
        </fieldset>
      </div>
      <div className='account-auth-dialog-body account-auth-manual-body' id={`${id}-upload-panel`} role='tabpanel' aria-labelledby={`${id}-upload-tab`} hidden={mode !== 'upload'}>
        <div className='account-auth-field-heading'><label htmlFor={`${id}-json`}>{t('New Auth JSON')} *</label><button type='button' className='button secondary account-auth-upload' disabled={!allowed || blocked} onClick={() => fileInput.current?.click()}><Upload aria-hidden='true' />{t('Upload JSON')}</button><input ref={fileInput} type='file' accept='.json,application/json' aria-label={t('Upload Auth JSON file')} hidden onChange={event => void upload(event)} /></div>
        <textarea ref={textarea} id={`${id}-json`} value={raw} disabled={!allowed || blocked} spellCheck={false} autoComplete='off' autoCapitalize='none' placeholder={t('Paste the complete authentication JSON here…')} aria-invalid={!!error && !uncertain} onChange={event => { setRaw(event.target.value); setFileName(''); setValidFormat(false); if (!uncertain) setError(''); }} onBlur={() => { if (raw.trim() && !blocked) checkDocument(raw); }} />
        <div className='account-auth-field-help'><span>{fileName || t('Paste a JSON object or upload a .json file, up to 1 MiB.')}</span>{validFormat && <span className='account-auth-valid'><Check aria-hidden='true' />{t('Valid format')}</span>}</div>
      </div>
      <div className='account-auth-dialog-body agy-auth-feedback'>{error && <div className={`notice ${uncertain ? 'account-auth-uncertain' : 'error'}`} role='alert'>{localizeAuthJSONMessage(error)}</div>}{busy && <p className='account-auth-progress' role='status'><LoaderCircle className='spin' aria-hidden='true' />{t(busy)}</p>}<p className='account-auth-private'><LockKeyhole aria-hidden='true' />{t('Existing credentials are never shown. The account’s plan, dates, registration location, notes, and saved proxy stay unchanged.')}</p></div>
      <div className='account-auth-dialog-footer'><button type='button' className='button secondary' disabled={!!busy || restoring} onClick={close}>{t('Cancel')}</button><button type='button' className='button primary' disabled={!allowed || blocked || unresolved || (mode === 'rt' ? !refreshToken.trim() || !rtConnectionReady : mode === 'upload' ? !raw.trim() : !flow || flow.status !== 'ready' || expired)} onClick={() => void save()}>{t(busy === 'Updating credentials…' ? 'Updating…' : 'Update Auth JSON')}</button></div>
    </>}
  </dialog>;
}
