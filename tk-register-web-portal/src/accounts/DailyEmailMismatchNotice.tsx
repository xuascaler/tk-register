import { t } from '../i18n';
import { dailyDate, type DailyDay } from './daily-usage';

export function DailyEmailMismatchNotice({ days }: { days: DailyDay[] }) {
  const flagged = days.filter(day => day.email_mismatch);
  if (!flagged.length) return null;
  return <details className='daily-data-notice'>
    <summary>{t('The platform account ID matches, but the email differs. Usage and amount are included.')}</summary>
    {flagged.map(day => <time key={day.date} dateTime={day.date}>{dailyDate(day.date, true)}</time>)}
  </details>;
}
