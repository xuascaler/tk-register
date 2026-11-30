import { Check, ChevronDown, GitBranch, Info, Search, UserRound, X } from 'lucide-react';
import { useEffect, useRef, useState, type FormEvent } from 'react';
import { APIError, displayError, request, type DisplayError, type User } from '../api';
import { t } from '../i18n';
import { ErrorNotice, Loading } from '../ui';
import type { AdminUser, Page } from './types';

type PickerKind = 'parent' | 'child';
function UserPicker({ kind, value, other, open, disabled, onOpen, onChange }: {
  kind: PickerKind; value: AdminUser | null; other: AdminUser | null; open: boolean; disabled: boolean;
  onOpen: (open: boolean) => void; onChange: (user: AdminUser | null) => void;
}) {
  const root = useRef<HTMLDivElement>(null), trigger = useRef<HTMLButtonElement>(null), searchInput = useRef<HTMLInputElement>(null);
  const [search, setSearch] = useState(''), [query, setQuery] = useState(''), [page, setPage] = useState(1), [attempt, setAttempt] = useState(0);
  const [items, setItems] = useState<AdminUser[]>([]), [total, setTotal] = useState(0), [loading, setLoading] = useState(false);
  const [error, setError] = useState<DisplayError>('');
  const prefix = `admin-link-${kind}`;
  useEffect(() => { const timer = window.setTimeout(() => { setQuery(search.trim()); setPage(1); }, 250); return () => window.clearTimeout(timer); }, [search]);
  useEffect(() => {
    if (!open) return;
    const abort = new AbortController();
    setLoading(true); setError('');
    if (page === 1) setItems([]);
    const timer = window.setTimeout(() => {
      request<Page<AdminUser>>(`/admin/users?${new URLSearchParams({ page: String(page), search: query })}`, { signal: abort.signal })
        .then(data => { if (!abort.signal.aborted) { setItems(old => page === 1 ? data.items : [...old, ...data.items.filter(item => !old.some(prior => prior.id === item.id))]); setTotal(data.total); } })
        .catch(cause => { if (!abort.signal.aborted) setError(displayError(cause)); })
        .finally(() => { if (!abort.signal.aborted) setLoading(false); });
    }, 0);
    return () => { window.clearTimeout(timer); abort.abort(); };
  }, [open, page, query, attempt]);
  useEffect(() => {
    if (!open) return;
    searchInput.current?.focus();
    const outside = (event: MouseEvent) => { if (event.target instanceof Element && !root.current?.contains(event.target) && !event.target.closest('.admin-link-field')) onOpen(false); };
    document.addEventListener('click', outside);
    return () => document.removeEventListener('click', outside);
  }, [open, onOpen]);
  const waiting = loading || search.trim() !== query;
  function toggle() { if (!open) { setSearch(''); setQuery(''); setPage(1); setItems([]); } onOpen(!open); }
  function select(user: AdminUser) { onChange(user); onOpen(false); trigger.current?.focus(); }
  return <div className='admin-link-field' ref={root} onKeyDown={event => { if (event.key === 'Escape' && open) { event.preventDefault(); event.stopPropagation(); onOpen(false); trigger.current?.focus(); } }}>
    <div className='admin-link-label'><label id={`${prefix}-label`}>{t(kind === 'parent' ? 'Parent user' : 'Child user')}</label>{value && <button type='button' className='admin-link-clear' disabled={disabled} onClick={() => onChange(null)}>{t('Clear')}</button>}</div>
    <button ref={trigger} id={`${prefix}-trigger`} type='button' className='admin-link-picker' aria-labelledby={`${prefix}-label ${prefix}-value`} aria-expanded={open} aria-controls={`${prefix}-menu`} disabled={disabled} onClick={toggle}>
      <UserRound aria-hidden='true' /><span id={`${prefix}-value`}>{value ? <><strong>{value.email}</strong><small>{t('User #')}{value.id} · {t(value.is_super_admin ? 'Super admin' : value.role === 'admin' ? 'Admin' : 'Member')}</small></> : t('Search and select a user')}<ChevronDown aria-hidden='true' /></span>
    </button>
    {open && <div id={`${prefix}-menu`} className='admin-link-menu'>
      <label className='admin-link-search'><Search aria-hidden='true' /><input ref={searchInput} type='search' autoComplete='off' aria-label={t('Search user email or user ID')} placeholder={t('Search user email or user ID')} onKeyDown={event => { if (event.key === 'Enter') event.preventDefault(); }} maxLength={254} value={search} disabled={disabled} onChange={event => setSearch(event.target.value)} /></label>
      <div className='admin-link-options' aria-busy={waiting}>{items.map(user => <button type='button' className={`admin-link-option${value?.id === user.id ? ' is-selected' : ''}`} key={user.id} disabled={disabled || waiting || user.status !== 'active' || user.membership_version === undefined || user.id === other?.id} onClick={() => select(user)}>
        <span><strong>{user.email}</strong><small>{t('User #')}{user.id} · {user.parent ? t('Direct parent: {{email}}', { email: user.parent.email }) : t('No direct parent')}</small></span>
        <span className='admin-link-option-note'>{user.id === other?.id ? t('Already selected') : user.status !== 'active' ? t('Unavailable') : kind === 'child' && user.parent ? t('Has a parent') : t(user.is_super_admin ? 'Super admin' : user.role === 'admin' ? 'Admin' : 'Member')}</span>{value?.id === user.id && <Check aria-hidden='true' />}
      </button>)}</div>
      {waiting && <Loading label={t('Loading users…')} />}
      <ErrorNotice>{error}</ErrorNotice>
      {error ? <button type='button' className='button secondary' onClick={() => setAttempt(n => n + 1)}>{t('Try again')}</button> : !waiting && !items.length ? <p className='admin-create-help'>{t('No matching users')}</p> : !waiting && items.length < total ? <button type='button' className='button secondary admin-link-more' onClick={() => setPage(n => n + 1)}>{t('Load more users')}</button> : null}
    </div>}
    {kind === 'child' && <p className='admin-create-help'>{t('The child must not have a direct parent.')}</p>}
  </div>;
}

export default function LinkUserParentDialog({ currentUser, onClose, onSaved }: {
  currentUser: User; onClose: () => void; onSaved: (user: AdminUser) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null), mounted = useRef(true), inFlight = useRef(false);
  const [parent, setParent] = useState<AdminUser | null>(null), [child, setChild] = useState<AdminUser | null>(null);
  const [picker, setPicker] = useState<PickerKind | null>(null), [saving, setSaving] = useState(false), [changed, setChanged] = useState(false);
  const [error, setError] = useState<DisplayError>('');
  useEffect(() => {
    mounted.current = true;
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const overflow = document.body.style.overflow, element = dialog.current;
    document.body.style.overflow = 'hidden'; element?.showModal();
    element?.querySelector<HTMLButtonElement>('#admin-link-parent-trigger')?.focus();
    return () => { mounted.current = false; element?.close(); document.body.style.overflow = overflow; previous?.focus(); };
  }, []);
  const close = () => { if (!inFlight.current) onClose(); };
  const validation = parent && child && parent.id === child.id ? t('The parent and child must be different users.')
    : child?.parent ? t('This user already has a direct parent: {{email}}. Unlink the existing relationship before creating a new one.', { email: child.parent.email })
    : child && (child.role === 'admin' || child.is_super_admin) && !currentUser.is_super_admin ? t('Only super admins can assign a parent to an administrator.') : '';
  function reset() { setParent(null); setChild(null); setChanged(false); setError(''); setPicker('parent'); }
  async function save(event: FormEvent) {
    event.preventDefault();
    if (inFlight.current) return;
    if (changed) { reset(); return; }
    if (!parent || !child || validation || parent.membership_version === undefined || child.membership_version === undefined) return;
    inFlight.current = true; setSaving(true); setError(''); setPicker(null);
    try {
      const result = await request<{ user: AdminUser }>('/admin/users/link-parent', { method: 'POST', body: {
        user_id: child.id, parent_id: parent.id, membership_version: child.membership_version, parent_membership_version: parent.membership_version,
      } });
      if (mounted.current) onSaved(result.user);
    } catch (cause) {
      if (mounted.current) { setError(displayError(cause)); setChanged(cause instanceof APIError && ['USER_RELATION_CHANGED', 'USER_PARENT_EXISTS', 'USER_PARENT_ALREADY_LINKED'].includes(cause.code)); }
    } finally { inFlight.current = false; if (mounted.current) setSaving(false); }
  }
  return <dialog ref={dialog} className='admin-create-dialog admin-link-dialog' aria-labelledby='admin-link-title' aria-describedby='admin-link-description' onCancel={event => { event.preventDefault(); if (picker) setPicker(null); else close(); }}>
    <header className='admin-create-heading'><div><h2 id='admin-link-title'><GitBranch aria-hidden='true' />{t('Link parent and child')}</h2><p id='admin-link-description'>{t('Connect two existing users as direct parent and child.')}</p></div><button type='button' className='admin-dialog-close' aria-label={t('Close dialog')} disabled={saving} onClick={close}><X aria-hidden='true' /></button></header>
    <form onSubmit={save} aria-busy={saving}>
      <div className='admin-create-fields'>
        <UserPicker kind='parent' value={parent} other={child} open={picker === 'parent'} disabled={saving || changed} onOpen={open => setPicker(open ? 'parent' : null)} onChange={user => { setParent(user); setError(''); }} />
        <UserPicker kind='child' value={child} other={parent} open={picker === 'child'} disabled={saving || changed} onOpen={open => setPicker(open ? 'child' : null)} onChange={user => { setChild(user); setError(''); }} />
        <ErrorNotice>{validation || error}</ErrorNotice>
        <div className='admin-create-note admin-link-impact'><Info aria-hidden='true' /><div><p>{t('The parent and its ancestors will be able to view accounts, usage and related bills for this child and all its descendants.')}</p><p>{t('Sign-in details, account ownership and existing relationships within the child’s subtree stay unchanged.')}</p></div></div>
      </div>
      <footer className='admin-create-actions'><button type='button' className='button secondary' disabled={saving} onClick={close}>{t('Cancel')}</button><button type='submit' className='button primary' disabled={saving || (!changed && (!parent || !child || !!validation || parent.membership_version === undefined || child.membership_version === undefined))}><GitBranch aria-hidden='true' />{saving ? t('Linking…') : changed ? t('Select users again') : t('Confirm link')}</button></footer>
    </form>
  </dialog>;
}
