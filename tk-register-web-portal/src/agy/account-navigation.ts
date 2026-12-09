import { useCallback, useEffect, useState } from 'react';
import { normalizeListFilters, readListFilters, type AccountListFilters } from '../accounts/list-navigation';

const prefix = 'tk-register:agy-account-list:';

export function agyAccountListHash(admin: boolean, filters: AccountListFilters): string {
  const value = normalizeListFilters(filters);
  const query = new URLSearchParams({ organization: 'agy', tab: 'list' });
  if (value.page > 1) query.set('page', String(value.page));
  if (value.search) query.set('search', value.search);
  if (value.status) query.set('status', value.status);
  if (!admin && value.sources !== 'all') query.set('sources', value.sources);
  return `#/${admin ? 'account-pool/accounts' : 'accounts'}?${query}`;
}

export function readAgyAccountListReturn(userID: number, admin: boolean): { hash: string; scrollY: number } | null {
  try {
    const result = JSON.parse(sessionStorage.getItem(`${prefix}${userID}:${admin ? 'admin' : 'member'}`) || 'null');
    if (!result || result.hash !== agyAccountListHash(admin, readListFilters(result.hash)) || !Number.isFinite(result.scrollY) || result.scrollY < 0) return null;
    return result;
  } catch { return null; }
}

export function clearAgyAccountListReturns() {
  try { for (const key of Object.keys(sessionStorage)) if (key.startsWith(prefix)) sessionStorage.removeItem(key); } catch { /* Storage may be disabled. */ }
}

export function useAgyAccountListNavigation(userID: number, admin: boolean, sourceSelection: string) {
  const [filters, setFilters] = useState(() => readListFilters(window.location.hash, admin ? 'all' : sourceSelection));
  useEffect(() => {
    const follow = () => setFilters(readListFilters(window.location.hash));
    window.addEventListener('hashchange', follow);
    window.addEventListener('popstate', follow);
    return () => { window.removeEventListener('hashchange', follow); window.removeEventListener('popstate', follow); };
  }, []);
  const change = useCallback((patch: Partial<AccountListFilters>, replace = false) => {
    const next = normalizeListFilters({ ...filters, ...patch, ...(admin ? { sources: 'all' } : {}) });
    window.history[replace ? 'replaceState' : 'pushState'](null, '', agyAccountListHash(admin, next));
    setFilters(next);
  }, [filters, admin]);
  const remember = useCallback(() => {
    try { sessionStorage.setItem(`${prefix}${userID}:${admin ? 'admin' : 'member'}`, JSON.stringify({ hash: agyAccountListHash(admin, filters), scrollY: Math.max(0, window.scrollY) })); } catch { /* Navigation works without storage. */ }
  }, [userID, admin, filters]);
  return { filters, change, remember };
}
