import { APIError, localizedError, request, type DisplayError } from '../api';
import { t } from '../i18n';
import type { SyncedAccount } from '../accounts/types';

export type AgySyncResult = { account: SyncedAccount; message?: string };

// Saved failures have no APIError envelope. Recognize only the server's fixed
// retry templates; keep arbitrary upstream detail intact, as Claude does.
export function localizedAgySyncMessage(value: DisplayError): string {
  if (typeof value === 'string') {
    const wait = /^(Supplier sign-in is temporarily rate limited\.|Supplier account queries are temporarily rate limited\.|A supplier sign-in is in progress\.|The supplier website is limiting requests\.) Try again in (\d+) seconds\. Previously collected data is retained\.$/.exec(value);
    if (wait) return t('{{reason}} Try again in {{seconds}} seconds. Previously collected data is retained.', { reason: t(wait[1]), seconds: wait[2] });
  }
  return localizedError(value);
}

// Manual synchronization completes in this request. Do not enqueue another job,
// poll for completion, or repeat a POST after a network or supplier failure.
export async function syncAgyAccount(endpoint: string, accountID: string, signal: AbortSignal, transport: typeof request = request): Promise<AgySyncResult> {
  signal.throwIfAborted();
  const result = await transport<AgySyncResult>(`${endpoint}/${encodeURIComponent(accountID)}/sync`, { method: 'POST', body: {}, signal });
  signal.throwIfAborted();
  if (!result?.account || result.account.id !== accountID) {
    throw new APIError('The sync response could not be verified. Refresh the account to check its latest status.', 502);
  }
  return result;
}
