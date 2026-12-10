import { t, useLanguage } from '../i18n';
import { useCallback, useEffect, useState } from 'react';
import type { User } from '../api';
import ManualSubmitAccount from './ManualSubmitAccount';
import AuthorizeSubmit from './AuthorizeSubmit';
import './authorize-submit.css';
import AgySubmit from '../agy/AgySubmit';
import AgyImportRT from '../agy/AgyImportRT';
import OrganizationSelect from '../agy/OrganizationSelect';
import type { Organization } from '../agy/types';

type Props = {
  user: User;
  onDirty: (dirty: boolean) => void;
  onCreated: (id: string, organization?: Organization) => void;
  onHistory: (organization?: Organization) => void;
  onConfig: () => void;
};

export default function SubmitAccount(props: Props) {
  useLanguage();
  const [tab, setTab] = useState<'manual' | 'authorize' | 'rt'>('authorize');
  const [manualDirty, setManualDirty] = useState(false);
  const [authorizeDirty, setAuthorizeDirty] = useState(false);
  const [organization, setOrganization] = useState<Organization>('claude');
  const [rtDirty, setRTDirty] = useState(false);
  const [manualBusy, setManualBusy] = useState(false);
  const [authorizeBusy, setAuthorizeBusy] = useState(false);
  const [rtBusy, setRTBusy] = useState(false);
  const busy = manualBusy || authorizeBusy || rtBusy;
  const manualChanged = useCallback((dirty: boolean) => setManualDirty(dirty), []);
  const authorizeChanged = useCallback((dirty: boolean) => setAuthorizeDirty(dirty), []);
  const rtChanged = useCallback((dirty: boolean) => setRTDirty(dirty), []);
  useEffect(() => {
    props.onDirty(manualDirty || authorizeDirty || rtDirty);
    return () => props.onDirty(false);
  }, [manualDirty, authorizeDirty, rtDirty, props.onDirty]);
  function changeOrganization(value: Organization) {
    if (busy || value === organization) return;
    if ((manualDirty || authorizeDirty || rtDirty) && !window.confirm(t('Change organization? The current draft and authorization will be discarded.'))) return;
    setManualDirty(false); setAuthorizeDirty(false); setRTDirty(false); setOrganization(value);
    if (value === 'claude' && tab === 'rt') setTab('authorize');
  }
  return <div className='submission-page'>
    <div className='title-row submission-title-row'><div className='submission-title-heading'><h1>{t('Submit account')}</h1><OrganizationSelect id='submit-organization' value={organization} disabled={busy} onChange={changeOrganization} /></div><p className='subtitle'>{organization === 'claude' ? t('Authorize your Claude account, or upload your existing Auth JSON.') : t('Authorize your account, upload Auth JSON, or import a refresh token.')}</p></div>
    <div className='authorize-page-tabs' role='tablist' aria-label={t('Submission method')}>
      <button type='button' role='tab' id='authorize-submit-tab' aria-controls='authorize-submit-panel' aria-selected={tab === 'authorize'} disabled={busy} onClick={() => setTab('authorize')}>{t('Authorize & submit')}</button>
      <button type='button' role='tab' id='manual-submit-tab' aria-controls='manual-submit-panel' aria-selected={tab === 'manual'} disabled={busy} onClick={() => setTab('manual')}>{t('Upload Auth JSON')}</button>
      {organization === 'agy' && <button type='button' role='tab' id='rt-submit-tab' aria-controls='rt-submit-panel' aria-selected={tab === 'rt'} disabled={busy} onClick={() => setTab('rt')}>{t('Import RT')}</button>}
    </div>
    <div id='authorize-submit-panel' role='tabpanel' aria-labelledby='authorize-submit-tab' hidden={tab !== 'authorize'}>{organization === 'claude' ? <AuthorizeSubmit {...props} onDirty={authorizeChanged} onBusy={setAuthorizeBusy} /> : <AgySubmit mode='authorize' onDirty={authorizeChanged} onBusy={setAuthorizeBusy} onCreated={id => props.onCreated(id, 'agy')} onHistory={() => props.onHistory('agy')} />}</div>
    <div id='manual-submit-panel' role='tabpanel' aria-labelledby='manual-submit-tab' hidden={tab !== 'manual'}>{organization === 'claude' ? <ManualSubmitAccount {...props} onDirty={manualChanged} onBusy={setManualBusy} /> : <AgySubmit mode='upload' onDirty={manualChanged} onBusy={setManualBusy} onCreated={id => props.onCreated(id, 'agy')} onHistory={() => props.onHistory('agy')} />}</div>
    {organization === 'agy' && tab === 'rt' && <div id='rt-submit-panel' role='tabpanel' aria-labelledby='rt-submit-tab'><AgyImportRT onDirty={rtChanged} onBusy={setRTBusy} onCreated={id => props.onCreated(id, 'agy')} onHistory={() => props.onHistory('agy')} /></div>}
  </div>;
}
