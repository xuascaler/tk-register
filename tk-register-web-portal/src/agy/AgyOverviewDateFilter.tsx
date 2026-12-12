import { CalendarDays } from 'lucide-react';
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { dailyDate, recentDailyRange } from '../accounts/daily-usage';
import { validOverviewRange, type OverviewRangeSelection } from '../accounts/overview';
import { t } from '../i18n';

const presets = [
  { period: 'day', days: 1, label: 'Past day' },
  { period: 'week', days: 7, label: 'Past 7 days' },
  { period: 'month', days: 30, label: 'Past month' },
] as const;

type Props = {
  period: OverviewRangeSelection;
  range: { start: string; end: string };
  onDays: (days: number) => void;
  onAllTime: () => void;
  onDate: (date: string) => void;
};

// Personal AGY summaries support a single saved billing date alongside the presets.
export default function AgyOverviewDateFilter({ period, range, onDays, onAllTime, onDate }: Props) {
  const trigger = useRef<HTMLButtonElement>(null), menu = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  const [draft, setDraft] = useState('');
  const [position, setPosition] = useState<{ top: number; left: number; width: number; maxHeight: number } | null>(null);
  const yesterday = recentDailyRange(1).end;
  const preset = presets.find(option => option.period === period);
  const expected = preset && recentDailyRange(preset.days);
  const savedRangeDiffers = expected && (expected.start !== range.start || expected.end !== range.end);
  const title = period === 'custom' ? dailyDate(range.start, true) : t(preset?.label ?? 'All time');
  const valid = validOverviewRange(draft, draft);

  function show() {
    setDraft(period === 'custom' ? range.start : yesterday);
    setPosition(null);
    setOpen(true);
  }
  function close(restoreFocus = false) {
    setOpen(false);
    if (restoreFocus) trigger.current?.focus({ preventScroll: true });
  }
  useLayoutEffect(() => {
    if (!open) return;
    const viewport = window.visualViewport;
    function place(event?: Event) {
      if (event?.target instanceof Node && menu.current?.contains(event.target)) return;
      const rect = trigger.current?.getBoundingClientRect();
      if (!rect) return;
      const width = viewport?.width || window.innerWidth, height = viewport?.height || window.innerHeight;
      const x = viewport?.offsetLeft || 0, y = viewport?.offsetTop || 0;
      if (rect.bottom < y || rect.top > y + height) { close(); return; }
      const menuWidth = Math.min(380, width - 24);
      const below = y + height - rect.bottom - 18, above = rect.top - y - 18;
      const up = below < (width <= 400 ? 340 : 290) && above > below;
      const maxHeight = Math.max(100, up ? above : below);
      const left = Math.max(x + 12, Math.min(rect.left + (rect.width - menuWidth) / 2, x + width - menuWidth - 12));
      const top = up ? rect.top - Math.min(menu.current?.offsetHeight || maxHeight, maxHeight) - 6 : rect.bottom + 6;
      setPosition({ top, left, width: menuWidth, maxHeight });
    }
    place();
    const observer = new ResizeObserver(() => place());
    if (menu.current) observer.observe(menu.current);
    window.addEventListener('scroll', place, true);
    window.addEventListener('resize', place);
    viewport?.addEventListener('resize', place);
    viewport?.addEventListener('scroll', place);
    return () => {
      observer.disconnect();
      window.removeEventListener('scroll', place, true);
      window.removeEventListener('resize', place);
      viewport?.removeEventListener('resize', place);
      viewport?.removeEventListener('scroll', place);
    };
  }, [open]);
  useEffect(() => {
    if (!open) return;
    menu.current?.querySelector<HTMLElement>(period === 'custom' ? 'input' : '[aria-pressed=true]')?.focus({ preventScroll: true });
    const outside = (event: Event) => {
      if (event.target instanceof Node && !menu.current?.contains(event.target) && !trigger.current?.contains(event.target)) close();
    };
    const escape = (event: KeyboardEvent) => { if (event.key === 'Escape') { event.preventDefault(); close(true); } };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('focusin', outside);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('focusin', outside);
      document.removeEventListener('keydown', escape);
    };
  }, [open, period]);

  return <div className='overview-period tk-select'>
    <label htmlFor='overview-period-trigger'>{t('Usage period')}</label>
    <button ref={trigger} id='overview-period-trigger' type='button' className='tk-select-trigger'
      aria-label={t('Usage date range: {{range}}', { range: title })} aria-haspopup='dialog'
      aria-expanded={open} aria-controls={open ? 'overview-date-menu' : undefined}
      onClick={() => open ? close() : show()}
      onKeyDown={event => { if (event.key === 'ArrowDown') { event.preventDefault(); show(); } }}>
      <span>{title}</span><CalendarDays aria-hidden='true' />
    </button>
    {savedRangeDiffers && <span className='overview-period-range'>{dailyDate(range.start, true)} – {dailyDate(range.end, true)}</span>}
    {open && createPortal(<div ref={menu} id='overview-date-menu' className='overview-date-menu agy-overview-date-menu'
      style={position ?? { visibility: 'hidden' }} role='dialog' aria-label={t('Usage dates')}>
      <div className='overview-presets' role='group' aria-label={t('Usage period')}>
        {presets.map(option => <button key={option.period} type='button' aria-pressed={period === option.period}
          onClick={() => { onDays(option.days); close(true); }}>{t(option.label)}</button>)}
        <button type='button' aria-pressed={period === 'all_time'} onClick={() => { onAllTime(); close(true); }}>{t('All time')}</button>
      </div>
      <form onSubmit={event => { event.preventDefault(); if (valid) { onDate(draft); close(true); } }}>
        <div className='overview-dates'>
          <label>{t('Specific date')}<input type='date' value={draft} min='1970-01-01' max={yesterday}
            onChange={event => setDraft(event.target.value)} required aria-describedby='agy-date-note' /></label>
        </div>
        <p className='overview-date-note' id='agy-date-note'>{t('Daily data through {{date}}', { date: dailyDate(yesterday, true) })} · Asia/Shanghai</p>
        <div className='overview-date-actions'>
          <button type='button' className='button secondary' onClick={() => close(true)}>{t('Cancel')}</button>
          <button className='button primary' type='submit' disabled={!valid}>{t('Apply')}</button>
        </div>
      </form>
    </div>, document.body)}
  </div>;
}
