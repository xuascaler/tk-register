import { t } from '../i18n';
import { useCallback, useEffect, useState } from 'react';
import type { User } from '../api';
import ManualSubmitAccount from './ManualSubmitAccount';
import AuthorizeSubmit from './AuthorizeSubmit';
import './authorize-submit.css';
import AgySubmit from '../agy/AgySubmit';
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
  const [tab, setTab] = useState<'manual' | 'authorize'>('authorize');
  const [manualDirty, setManualDirty] = useState(false);
  const [authorizeDirty, setAuthorizeDirty] = useState(false);
  const [manualOrganization, setManualOrganization] = useState<Organization>('claude');
  const [authorizeOrganization, setAuthorizeOrganization] = useState<Organization>('claude');
  const [manualBusy, setManualBusy] = useState(false);
  const [authorizeBusy, setAuthorizeBusy] = useState(false);
  const manualChanged = useCallback((dirty: boolean) => setManualDirty(dirty), []);
  const authorizeChanged = useCallback((dirty: boolean) => setAuthorizeDirty(dirty), []);
  useEffect(() => {
    props.onDirty(manualDirty || authorizeDirty);
    return () => props.onDirty(false);
  }, [manualDirty, authorizeDirty, props.onDirty]);
  function changeOrganization(mode: 'manual' | 'authorize', value: Organization) {
    if (manualBusy || authorizeBusy) return;
    const current = mode === 'manual' ? manualOrganization : authorizeOrganization;
    if (value === current) return;
    if ((mode === 'manual' ? manualDirty : authorizeDirty) && !window.confirm(t('Change organization? The current draft and authorization will be discarded.'))) return;
    if (mode === 'manual') { setManualDirty(false); setManualOrganization(value); }
    else { setAuthorizeDirty(false); setAuthorizeOrganization(value); }
  }
  return <div className='submission-page'>
    <div className='title-row'><div><h1>{t('Submit account')}</h1><p className='subtitle'>{(tab === 'manual' ? manualOrganization : authorizeOrganization) === 'claude' ? t('Authorize your Claude account, or upload your existing Auth JSON.') : t('Authorize your account, or upload your existing Auth JSON.')}</p></div></div>
    <div className='authorize-page-tabs' role='tablist' aria-label={t('Submission method')}>
      <button type='button' role='tab' id='authorize-submit-tab' aria-controls='authorize-submit-panel' aria-selected={tab === 'authorize'} disabled={manualBusy || authorizeBusy} onClick={() => setTab('authorize')}>{t('Authorize & submit')}</button>
      <button type='button' role='tab' id='manual-submit-tab' aria-controls='manual-submit-panel' aria-selected={tab === 'manual'} disabled={manualBusy || authorizeBusy} onClick={() => setTab('manual')}>{t('Upload Auth JSON')}</button>
    </div>
    <div id='authorize-submit-panel' role='tabpanel' aria-labelledby='authorize-submit-tab' hidden={tab !== 'authorize'}><OrganizationSelect id='authorize-organization' value={authorizeOrganization} disabled={manualBusy || authorizeBusy} onChange={value => changeOrganization('authorize', value)} />{authorizeOrganization === 'claude' ? <AuthorizeSubmit {...props} onDirty={authorizeChanged} onBusy={setAuthorizeBusy} /> : <AgySubmit mode='authorize' onDirty={authorizeChanged} onBusy={setAuthorizeBusy} onCreated={id => props.onCreated(id, 'agy')} onHistory={() => props.onHistory('agy')} />}</div>
    <div id='manual-submit-panel' role='tabpanel' aria-labelledby='manual-submit-tab' hidden={tab !== 'manual'}><OrganizationSelect id='upload-organization' value={manualOrganization} disabled={manualBusy || authorizeBusy} onChange={value => changeOrganization('manual', value)} />{manualOrganization === 'claude' ? <ManualSubmitAccount {...props} onDirty={manualChanged} onBusy={setManualBusy} /> : <AgySubmit mode='upload' onDirty={manualChanged} onBusy={setManualBusy} onCreated={id => props.onCreated(id, 'agy')} onHistory={() => props.onHistory('agy')} />}</div>
  </div>;
}
