import { CircleAlert } from 'lucide-react';
import { t } from '../i18n';
import './PlanSelectionNotice.css';

export default function PlanSelectionNotice({ id }: { id: string }) {
  return <div id={id} className='plan-selection-notice' role='note'>
    <CircleAlert aria-hidden='true' />
    <p><strong>{t('Note:')}</strong>{' '}{t('Select the plan that matches your Claude account’s current subscription. Check it before submitting.')}</p>
  </div>;
}
