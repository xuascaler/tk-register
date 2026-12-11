import { Check, ChevronDown, LockKeyhole, Network, ShieldCheck, Unplug, Upload, X } from 'lucide-react';
import { useEffect, useId, useRef, useState, type ChangeEvent, type FormEvent } from 'react';
import { errorMessage, request } from '../api';
import type { SyncedAccount } from '../accounts/types';
import { t, translateMessage, useLanguage } from '../i18n';
import { ErrorNotice, Loading, PasswordField } from '../ui';
import { AuthFieldError } from '../submissions/validation';
import { agyAuthDocument } from './auth-json';
import { AGY_AUTH_LIMIT, agyLocations, agyPlans } from './validation';
import { agyAccountEditChanges, agyAccountEditDraft, agyAccountEditErrorMessage, agyAccountEditInput, agyAccountEditProblem, confirmedAgyAccountEdit, readAgyAccountEditForm, type AgyAccountEditDraft, type AgyAccountEditForm, type AgyAccountEditResult } from './edit-account';
import './agy-account-edit.css';

export default function AgyAccountEditor({ account, endpoint, onClose, onSaved }: {
  account: SyncedAccount; endpoint: string; onClose: () => void; onSaved: (result: AgyAccountEditResult) => void;
}) {
  useLanguage();
  const id = useId();
  const dialog = useRef<HTMLDialogElement>(null);
  const fileInput = useRef<HTMLInputElement>(null);
  const mounted = useRef(false);
  const pending = useRef<AbortController | null>(null);
  const reading = useRef(0);
  const [form, setForm] = useState<AgyAccountEditForm | null>(null);
  const [draft, setDraft] = useState<AgyAccountEditDraft | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  const [attempt, setAttempt] = useState(0);
  const [busy, setBusy] = useState(false);
  const [readingFile, setReadingFile] = useState(false);
  const [expanded, setExpanded] = useState(true);
  const [discard, setDiscard] = useState(false);
  const [error, setError] = useState<string | AuthFieldError>('');
  const [uncertain, setUncertain] = useState(false);
  const [conflict, setConflict] = useState(false);
  const path = `${endpoint}/${encodeURIComponent(account.id)}/edit`;
  const changed = form && draft ? agyAccountEditChanges(form, draft) : [];
  const blocked = busy || readingFile || uncertain || conflict;
  const credentialsAllowed = form?.credentials_editable === true;

  useEffect(() => {
    mounted.current = true;
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const overflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden'; dialog.current?.showModal();
    return () => {
      mounted.current = false; reading.current++; pending.current?.abort();
      if (fileInput.current) fileInput.current.value = '';
      dialog.current?.close(); document.body.style.overflow = overflow; previous?.focus();
    };
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    setLoading(true); setLoadError('');
    request(path, { signal: controller.signal }).then(value => {
      if (!mounted.current || controller.signal.aborted) return;
      const next = readAgyAccountEditForm(value, account.account);
      setForm(next); setDraft(agyAccountEditDraft(next)); setError(''); setConflict(false); setDiscard(false);
    }).catch(cause => { if (mounted.current && !controller.signal.aborted) setLoadError(agyAccountEditErrorMessage(cause)); })
      .finally(() => { if (mounted.current && !controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [path, account.account, attempt]);
  useEffect(() => {
    if (!changed.length && !busy) return;
    const preventLeave = (event: BeforeUnloadEvent) => { event.preventDefault(); event.returnValue = ''; };
    window.addEventListener('beforeunload', preventLeave);
    return () => window.removeEventListener('beforeunload', preventLeave);
  }, [changed.length, busy]);

  function close() {
    if (busy || readingFile) return;
    if (changed.length && !uncertain) { setDiscard(true); return; }
    onClose();
  }
  function update<K extends keyof AgyAccountEditDraft>(key: K, value: AgyAccountEditDraft[K]) {
    setDraft(current => current && { ...current, [key]: value }); setError(''); setDiscard(false);
  }
  async function upload(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0]; event.target.value = '';
    if (!file || !credentialsAllowed || blocked) return;
    if (file.size > AGY_AUTH_LIMIT) { setError('Auth JSON must be 1 MiB or smaller.'); return; }
    const version = ++reading.current; setReadingFile(true);
    try {
      const raw = await file.text();
      if (!mounted.current || version !== reading.current) return;
      update('auth_json', raw); agyAuthDocument(raw, account.account);
    } catch (cause) { if (mounted.current && version === reading.current) setError(cause instanceof AuthFieldError ? cause : errorMessage(cause)); }
    finally { if (mounted.current && version === reading.current) setReadingFile(false); }
  }
  async function save(event: FormEvent) {
    event.preventDefault();
    if (!form || !draft || blocked || loading || pending.current || !changed.length) return;
    let body;
    try { body = agyAccountEditInput(form, draft); }
    catch (cause) { setError(cause instanceof AuthFieldError ? cause : errorMessage(cause)); return; }
    const controller = new AbortController(); pending.current = controller; setBusy(true); setError('');
    try {
      const result = confirmedAgyAccountEdit(await request(path, { method: 'POST', body, signal: controller.signal }), account.id, account.account);
      if (mounted.current && !controller.signal.aborted) { setDraft(null); onSaved(result); }
    } catch (cause) {
      if (!mounted.current || controller.signal.aborted) return;
      const problem = agyAccountEditProblem(cause);
      setUncertain(problem.uncertain); setConflict(problem.conflict); setError(problem.message);
    } finally {
      if (pending.current === controller) { pending.current = null; if (mounted.current) setBusy(false); }
    }
  }
  function reload() {
    if (busy || readingFile || uncertain) return;
    if (changed.length && !window.confirm(t('Discard your changes and reload the saved account information?'))) return;
    setAttempt(value => value + 1);
  }

  const region = agyLocations.find(location => location.value === form?.register_location);
  const planSupported = agyPlans.some(plan => plan.value === draft?.plan);
  return <dialog ref={dialog} className='account-auth-dialog agy-account-edit-dialog' aria-labelledby={`${id}-title`} onCancel={event => { event.preventDefault(); close(); }}>
    <div className='account-auth-dialog-heading'><div><div className='agy-edit-title'><h2 id={`${id}-title`}>{t('Edit account')}</h2><span>AGY</span></div><p>{t('Update this account’s details, credentials, and proxy.')}</p></div><button type='button' className='account-auth-close' aria-label={t('Close dialog')} disabled={busy || readingFile} onClick={close}><X aria-hidden='true' /></button></div>
    {loading ? <div className='account-auth-dialog-body'><Loading label='Loading saved account information…' /></div> : loadError || !form || !draft ? <div className='account-auth-dialog-body'><ErrorNotice>{loadError}</ErrorNotice><button type='button' className='button pale' onClick={() => setAttempt(value => value + 1)}>{t('Try again')}</button></div> : <form onSubmit={event => void save(event)} noValidate>
      <div className='account-auth-dialog-body'>
        <div className='agy-edit-identity'><div className='field'><label htmlFor={`${id}-email`}>{t('Account email')}<LockKeyhole aria-hidden='true' /></label><input id={`${id}-email`} value={form.account} readOnly /><p className='field-help'>{t('Account email cannot be changed.')}</p></div><div className='field'><label htmlFor={`${id}-region`}>{t('Registration location')}<LockKeyhole aria-hidden='true' /></label><input id={`${id}-region`} value={region ? `${t(region.label)} · ${region.value}` : form.register_location || '—'} readOnly /><p className='field-help'>{t('Registration location cannot be changed.')}</p></div></div>
        <section className='agy-edit-section' aria-labelledby={`${id}-details`}><h3 id={`${id}-details`}>{t('Account profile')}</h3><div className='agy-edit-fields'>
          <div className='field agy-edit-full'><label htmlFor={`${id}-plan`}>{t('Plan')} <span aria-hidden='true'>*</span></label><div className='agy-edit-select'><select id={`${id}-plan`} value={draft.plan} required disabled={blocked} onChange={event => update('plan', event.target.value)}>{!planSupported && <option value={draft.plan}>{draft.plan || t('Choose a plan')}</option>}{agyPlans.map(plan => <option key={plan.value} value={plan.value}>{plan.label} · {plan.value}</option>)}</select><ChevronDown aria-hidden='true' /></div>{!planSupported && <p className='field-help'>{t('This saved plan is no longer available. Choose a supported plan before saving.')}</p>}</div>
          <div className='field agy-edit-full'><label htmlFor={`${id}-registration`}>{t('Registration date')} {form.register_time ? <LockKeyhole aria-hidden='true' /> : <span aria-hidden='true'>*</span>}</label><input id={`${id}-registration`} type='date' required value={draft.register_time} readOnly={Boolean(form.register_time)} disabled={blocked} max={draft.plan_start_time || undefined} onChange={event => update('register_time', event.target.value)} /><p className='field-help'>{t(form.register_time ? 'Registration date cannot be changed.' : 'Registration date is required for this existing account. Please enter its actual registration date.')}</p></div>
          <div className='field'><label htmlFor={`${id}-start`}>{t('Plan start date')} <span aria-hidden='true'>*</span></label><input id={`${id}-start`} type='date' required value={draft.plan_start_time} disabled={blocked} onChange={event => update('plan_start_time', event.target.value)} /></div>
          <div className='field'><label htmlFor={`${id}-end`}>{t('Plan end date')} <span aria-hidden='true'>*</span></label><input id={`${id}-end`} type='date' required value={draft.plan_end_time} disabled={blocked} onChange={event => update('plan_end_time', event.target.value)} /></div>
          <div className='field agy-edit-full'><label htmlFor={`${id}-remark`}>{t('Remark')}<span className='agy-edit-optional'>{t('Optional')}</span></label><textarea id={`${id}-remark`} className='agy-edit-remark' rows={2} value={draft.remark} disabled={blocked} onChange={event => update('remark', event.target.value)} /></div>
        </div></section>
        <section className='agy-edit-section agy-edit-credentials' aria-labelledby={`${id}-credentials-title`}><button type='button' className='agy-edit-toggle' aria-expanded={expanded} aria-controls={`${id}-credentials`} disabled={busy} onClick={() => setExpanded(value => !value)}><span><strong id={`${id}-credentials-title`}>{t('Credentials and proxy')}</strong><span>{t('Existing credentials and proxy are kept unless you change them.')}</span></span><ChevronDown aria-hidden='true' /></button>
          <div id={`${id}-credentials`} hidden={!expanded}>
            {!credentialsAllowed && <p className='agy-edit-restricted' role='status'><LockKeyhole aria-hidden='true' /><span>{t('Credentials and proxy cannot be changed in this account’s current state.')} {t('Plan, dates, and remark can still be edited.')}</span></p>}
            <fieldset disabled={blocked || !credentialsAllowed} className='agy-edit-secret-fields'>
              <div className='field'><div className='agy-edit-auth-label'><label htmlFor={`${id}-auth`}>Auth JSON <span className='agy-edit-optional'>{t('Optional')}</span></label><button type='button' className='button pale account-auth-upload' onClick={() => fileInput.current?.click()}><Upload aria-hidden='true' />{t('Upload JSON')}</button><input ref={fileInput} type='file' hidden accept='.json,application/json' aria-label={t('Upload Auth JSON file')} onChange={event => void upload(event)} /></div><textarea id={`${id}-auth`} rows={3} className='agy-edit-auth' value={draft.auth_json} autoComplete='off' spellCheck={false} placeholder={t('Paste new Auth JSON. Leave blank to keep the existing credentials.')} onChange={event => update('auth_json', event.target.value)} /><div className='agy-edit-secret-help'><span><ShieldCheck aria-hidden='true' />{t(form.has_auth_json ? 'Credentials saved · original content is hidden' : 'No saved credentials available')}</span><span>{t('Maximum 1 MiB')}</span></div></div>
              <div className='field'><span className='agy-edit-field-label'>Proxy URL <span className='agy-edit-optional'>{t('Optional')}</span></span><div className='agy-edit-proxy-modes' role='group' aria-label={t('Proxy action')}>{(['keep', 'replace', 'remove'] as const).map(mode => <label key={mode}><input type='radio' name={`${id}-proxy-mode`} value={mode} checked={draft.proxy_mode === mode} onChange={() => update('proxy_mode', mode)} /><span>{t(mode === 'keep' ? 'Keep existing' : mode === 'replace' ? 'Replace proxy' : 'Remove proxy')}</span></label>)}</div>
                {draft.proxy_mode === 'keep' && <p className='agy-edit-current-proxy'><Network aria-hidden='true' /><span>{form.has_proxy ? form.proxy_url_masked || t('Saved proxy · original content is hidden') : t('No proxy · direct connection')}</span>{form.has_proxy && <small>{t('Masked')}</small>}</p>}
                {draft.proxy_mode === 'replace' && <PasswordField label='New complete proxy URL' autoComplete='off' spellCheck={false} value={draft.proxy_url} placeholder='http://user:password@host:port' disabled={blocked || !credentialsAllowed} onChange={event => update('proxy_url', event.target.value)} />}
                {draft.proxy_mode === 'remove' && <p className='agy-edit-remove-proxy'><Unplug aria-hidden='true' />{t('Saving removes the existing proxy and uses a direct connection.')}</p>}
              </div>
            </fieldset>
          </div>
        </section>
        <ErrorNotice>{error instanceof AuthFieldError ? t(error.key, error.params) : translateMessage(error)}</ErrorNotice>
        {conflict && <button type='button' className='button pale agy-edit-reload' onClick={reload}>{t('Reload saved information')}</button>}
        {uncertain && <p className='field-help agy-edit-uncertain'>{t('Close this editor and check the account before making another edit.')}</p>}
        {discard && <div className='agy-edit-discard' role='alert'><p>{t('Discard unsaved changes?')}</p><div><button type='button' className='button pale' onClick={() => setDiscard(false)}>{t('Continue editing')}</button><button type='button' className='button secondary' onClick={onClose}>{t('Discard changes')}</button></div></div>}
      </div>
      <div className='account-auth-dialog-footer agy-edit-footer'><span role='status'>{t(busy ? 'Saving account…' : readingFile ? 'Reading…' : changed.length ? 'Changed: {{fields}}' : 'No changes yet', { fields: changed.map(name => t(name)).join(', ') })}</span><div><button type='button' className='button secondary' disabled={busy || readingFile} onClick={close}>{t('Cancel')}</button><button type='submit' className='button primary' disabled={blocked || !changed.length}><Check aria-hidden='true' />{t(busy ? 'Saving…' : 'Save changes')}</button></div></div>
    </form>}
  </dialog>;
}
