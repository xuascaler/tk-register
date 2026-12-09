import Select from '../submissions/Select';
import { t, useLanguage } from '../i18n';
import type { Organization } from './types';
import './agy.css';

export default function OrganizationSelect({ id, value, onChange, disabled = false }: { id: string; value: Organization; onChange: (value: Organization) => void; disabled?: boolean }) {
  useLanguage();
  return <div className='organization-select'><Select id={id} label={t('Organization')} value={value} disabled={disabled} onChange={value => onChange(value === 'agy' ? 'agy' : 'claude')} options={[{ value: 'claude', label: 'Claude' }, { value: 'agy', label: 'AGY' }]} /></div>;
}
