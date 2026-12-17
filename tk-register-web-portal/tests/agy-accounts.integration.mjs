import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist'), output = resolve(project, 'test-results/agy-accounts');
await mkdir(output, { recursive: true });
const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const server = createServer(async (req, res) => {
  try {
    const pathname = new URL(req.url, 'http://localhost').pathname;
    const path = resolve(dist, pathname === '/tk-register/' ? 'index.html' : pathname.replace(/^\/tk-register\//, ''));
    if (!pathname.startsWith('/tk-register/') || !path.startsWith(dist + sep) || pathname.includes('/api/')) return res.writeHead(404).end();
    res.writeHead(200, { 'Content-Type': mime[extname(path)] || 'application/octet-stream' }); res.end(await readFile(path));
  } catch { res.writeHead(404).end(); }
});
await new Promise((done, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', done); });
const origin = `http://127.0.0.1:${server.address().port}`;
const timestamp = '2026-12-10T01:05:00Z';
const snapshot = { id: '1', account_id: '8', snapshot_date: '2026-12-10', collected_at: timestamp, source_updated_at: null, account_status: 'active', upstream_status_raw: 'using', input_tokens_total: 1200000, output_tokens_total: 450000, cost_total: 72, currency: 'CNY', cost_total_usd: 10, exchange_rate_cny_per_usd: 7.2, usage_5h_percent: 26, reset_5h_at: '2026-12-10T05:00:00Z', usage_7d_percent: 42, reset_7d_at: '2026-12-14T01:00:00Z', data_source: 'website' };
const own = { can_manage: true, id: '8', user_id: '2', user_email: 'owner@example.test', account: 'alex.morgan@example.test', plan: 'agy/pro', vendor_id: '1', vendor_name: 'TK Register 0', current_submission_id: '12', latest_submission_id: '12', latest_submitted_at: timestamp, submission_status: 'accepted', remote_id: '860077', platform_account_id: '41169', last_success_at: timestamp, last_attempt_at: timestamp, last_error: '', account_source: { id: 'myself', label: 'myself' }, snapshot };
const submission = { id: '12', account: own.account, plan: 'agy/pro', vendor_id: '1', vendor_name: own.vendor_name, remote_id: '860077', remote_alias: 'agy-xxxx-20261210001', status: 'accepted', created_at: timestamp };
function dailyFixture(params, mode, modelDetails = true) {
  const start = params.get('start_date'), end = params.get('end_date'), days = [], rows = [];
  const count = Math.round((Date.parse(end) - Date.parse(start)) / 86400000) + 1;
  for (let index = 0; index < count; index++) {
    const date = new Date(Date.parse(start) + index * 86400000).toISOString().slice(0, 10);
    const collected = mode !== 'pending' && !(count > 1 && index === 0);
    days.push({ date, email_mismatch: mode === 'full' && index === 2, status: collected ? 'complete' : 'pending', collected_at: collected ? timestamp : null });
    if (collected && mode !== 'zero' && !(count > 1 && index === 1)) rows.push(
      { date, model: 'gemini-example', input_tokens: '9007199254740993', output_tokens: '10', cache_read_tokens: '0', cache_write_tokens: '0', cost_cny: '9.00000000', cost_usd: 1.25 },
      { date, model: 'claude-example', input_tokens: '7', output_tokens: '20', cache_read_tokens: '30', cache_write_tokens: '40', cost_cny: '18.00000000', cost_usd: 2.5 },
    );
  }
  const daily_totals = days.filter(day => day.collected_at).map(day => {
    const items = rows.filter(row => row.date === day.date);
    return { date: day.date, cost_usd: items.reduce((sum, row) => sum + row.cost_usd, 0), ...Object.fromEntries(['input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_write_tokens'].map(key => [key, items.reduce((sum, row) => sum + BigInt(row[key]), 0n).toString()])) };
  });
  return { start_date: start, end_date: end, timezone: 'Asia/Shanghai', collection_time: '03:30', currency: 'CNY', exchange_rate_cny_per_usd: 7.2, model_costs_enabled: modelDetails, ...(modelDetails ? { rows } : {}), daily_totals, days };

}
let browser;
const passed = [];
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  for (const admin of [false, true]) for (const width of [1280, 393]) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: 'en-US' });
    const page = await context.newPage(), errors = [], unexpected = [], calls = [];
    const endpoint = admin ? '/admin/agy/accounts' : '/agy/accounts';
    const hash = admin ? '#/account-pool/accounts' : '#/accounts';
    let syncCalls = 0, successes = 0, syncFailure = false, finishSync = null, dailyMode = 'full', dailyModelsEnabled = true;
    const syncFailureMessage = 'The supplier website timed out. Previously collected data is retained.';
    const reasonWarning = width < 600 ? 'Account data updated, but the supplier reason could not be retrieved.' : '';
    const initialReason = reasonWarning ? 'Previously saved reason' : admin ? '' : null;
    const currentReason = () => successes && !reasonWarning ? `Latest supplier reason ${successes}` : initialReason;
    const readAccount = () => ({
      ...own,
      snapshot: {
        ...snapshot, account_status: 'login_failed', upstream_status_raw: 'login_failed', upstream_error_message: currentReason(),
        ...(successes ? { id: String(1 + successes), cost_total: 72 * (1 + successes), cost_total_usd: 10 * (1 + successes), collected_at: '2026-12-10T01:10:00Z' } : {}),
      },
      ...(successes ? { last_success_at: '2026-12-10T01:10:00Z' } : {}),
      ...(syncFailure ? { last_error: syncFailureMessage } : {}),
    });
    async function checkReason() {
      const reason = currentReason();
      await page.getByRole('button', { name: 'Login failed details', exact: true }).click();
      const popup = page.getByRole('dialog');
      await expect(popup.locator('.account-error-message')).toHaveText(reason || (reason == null ? 'No supplier error details have been collected yet.' : 'The supplier did not provide an additional reason.'));
      if (reason) await expect(popup).toContainText('Manual Sync checks for an updated reason');
      await page.keyboard.press('Escape');
    }
    const completeSync = async () => { await expect.poll(() => typeof finishSync).toBe('function'); finishSync(); };
    page.on('pageerror', error => errors.push(error.message));
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
      const path = url.pathname.slice('/tk-register/api'.length), method = req.method(); calls.push({ path, method, query: url.searchParams.toString() });
      const ok = (data, status = 200) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
      if (path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
      if (path === '/auth/me') return ok({ user: { id: 2, email: 'owner@example.test', role: admin ? 'admin' : 'member', status: 'active', created_at: timestamp }, csrf_token: 'mock-csrf' });
      if (path === '/members/sources' || path === '/admin/accounts/overview/sources' || path === '/admin/agy/accounts/overview/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }, { id: '3', label: 'child@example.test' }] });
      if (path === `${endpoint}/overview`) return ok({ summary_available: false, model_costs_enabled: !admin, start_date: '', end_date: '', earliest_date: null, timezone: 'Asia/Shanghai', collection_time: '03:30', exchange_rate_cny_per_usd: 7.2, latest_account_data: null, sources: [], rows: [], model_costs: [], daily_totals: [], days: [] });
      const account = readAccount();
      if (path === endpoint && method === 'GET') return ok({ items: [account, { ...own, id: '9', account: 'pending@example.test', platform_account_id: null, snapshot: null, last_success_at: null }, { ...own, id: '10', account: 'zero@example.test', platform_account_id: '41170', snapshot: { ...snapshot, cost_total: 0, cost_total_usd: 0 } }], total: 3, page: 1, page_size: 20 });
      if (path === `${endpoint}/8` && method === 'GET') return ok({ account, snapshots: [account.snapshot], snapshot_count: 1, snapshot_page: 1, snapshot_page_size: 50, trend: Object.fromEntries(['cost_total_usd', 'input_tokens_total', 'output_tokens_total'].map(metric => [metric, [[{ snapshot_id: '1', collected_at: '2026-12-10T01:00:00Z', value: snapshot[metric] / 2 }, { snapshot_id: '2', collected_at: timestamp, value: account.snapshot[metric] }]]])), trend_reduced: false, interval_seconds: 300, timezone: 'Asia/Shanghai' });
      if (path === `${endpoint}/8/sync` && method === 'POST') {
        syncCalls++;
        await new Promise(done => { finishSync = done; }); finishSync = null;
        if (syncCalls === 3) {
          syncFailure = true;
          return route.fulfill({ status: 502, contentType: 'application/json', body: JSON.stringify({ success: false, code: 'ACCOUNT_SYNC_FAILED', message: syncFailureMessage }) });
        }
        if (syncCalls === 4) return route.fulfill({ status: 429, headers: { 'Retry-After': '60' }, contentType: 'application/json', body: JSON.stringify({ success: false, code: 'RATE_LIMITED', message: 'Please wait before syncing again.' }) });
        successes++; syncFailure = false;
        return ok({ account: readAccount(), ...(reasonWarning ? { message: reasonWarning } : {}) });
      }
      if (path === `${admin ? '/admin' : ''}/agy/submissions/12`) return ok({ submission, executions: [] });
      if (path === (admin ? '/admin/synced-accounts' : '/accounts')) return ok({ items: [], total: 0, page: 1, page_size: 20 });
      if (method === 'GET' && path === `${endpoint}/8/daily-usage`) return ok(dailyFixture(url.searchParams, dailyMode, admin || dailyModelsEnabled));
      unexpected.push(`${method} ${path}`); return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ success: false, message: 'Unexpected mock request' }) });
    });
    await page.goto(`${origin}/tk-register/${hash}?organization=agy`);
    await expect(page.getByRole('heading', { name: 'Account summary', exact: true })).toBeAttached();
    assert.equal(calls.some(call => call.path === `${endpoint}/overview`), true, 'AGY overview must read its independent aggregate route');
    assert.equal(calls.some(call => call.path === endpoint), false, 'Overview must not load the account list');
    await page.getByRole('tab', { name: 'Account list', exact: true }).click();
    await expect(page.getByRole('button', { name: own.account, exact: true })).toBeVisible();
    await expect(page.getByText('Account ID 41169', { exact: true })).toBeVisible();
    await expect(page.getByText('Account ID 860077', { exact: true })).toHaveCount(0);
    await expect(page.getByText('Account ID —', { exact: true })).toBeVisible();
    await expect(page.locator('.usage-money').nth(0)).toHaveText('10.00 $');
    await expect(page.locator('.usage-money').nth(1)).toHaveText('—');
    await expect(page.locator('.usage-money').nth(2)).toHaveText('0.00 $');
    if (admin) {
      await page.getByRole('searchbox', { name: 'Search accounts' }).fill('parent@example.test');
      await expect.poll(() => calls.filter(call => call.path === endpoint).at(-1)?.query).toContain('search=parent%40example.test');
    }
    if (width >= 1280) {
      const shell = await page.locator('.usage-table-scroll').boundingBox();
      const headers = await page.locator('.usage-accounts-table th').all();
      for (const header of headers) {
        const box = await header.boundingBox();
        assert.ok(box.x >= shell.x - 1 && box.x + box.width <= shell.x + shell.width + 1, 'All eight columns must be visible without a pinned button covering dates');
      }
    }
    await page.screenshot({ path: resolve(output, `${admin ? 'admin' : 'member'}-${width}-list.png`), fullPage: true });
    const firstRow = page.locator('.usage-accounts-table tbody tr').first();
    await checkReason();
    const rowSync = page.getByRole('button', { name: `Sync ${own.account}`, exact: true });
    await rowSync.click();
    await expect(rowSync).toBeDisabled();
    await expect(rowSync).toHaveText('Updating…');
    await expect(firstRow.getByText('Updating account…', { exact: true })).toBeVisible();
    await expect(page.getByText('Sync queued', { exact: true })).toHaveCount(0);
    await expect(firstRow.locator('.usage-money')).toHaveText('10.00 $');
    await completeSync();
    if (reasonWarning) {
      await firstRow.getByText('Details unavailable', { exact: true }).click();
      await expect(page.getByRole('dialog')).toContainText(reasonWarning);
      await page.keyboard.press('Escape');
      await expect(firstRow.getByText('Last known total', { exact: true })).toHaveCount(0);
    } else await expect(firstRow.getByText('Updated', { exact: true })).toBeVisible();
    await checkReason();
    await expect(firstRow.locator('.usage-money')).toHaveText('20.00 $');
    assert.equal(calls.filter(call => call.path === `${endpoint}/8`).length, 0, 'List sync must merge the POST response without loading account detail or polling');
    await page.getByRole('button', { name: own.account, exact: true }).click();
    await expect(page.getByRole('heading', { name: own.account, exact: true })).toBeVisible();
    assert.match(page.url(), /organization=agy/);
    await expect(page.getByRole('button', { name: 'Update Auth JSON', exact: true })).toBeEnabled();
    assert.equal(calls.some(call => call.path.endsWith('/auth-json')), false, 'Opening account details must not start an auth check');
    for (const name of ['Update Proxy URL', 'Take offline']) await expect(page.getByRole('button', { name, exact: true })).toBeDisabled();
    await expect(page.getByRole('tab', { name: 'Daily usage', exact: true })).toBeEnabled();
    await expect(page.getByRole('button', { name: 'View daily details', exact: true })).toBeEnabled();
    await expect(page.getByRole('img', { name: /Total spent over time/ })).toBeVisible();
    await page.locator('.usage-trend-panel').getByRole('button', { name: 'Input tokens', exact: true }).click();
    await expect(page.getByRole('img', { name: /Input tokens over time/ })).toBeVisible();
    await page.getByRole('button', { name: 'Total spent', exact: true }).click();
    await page.getByRole('button', { name: 'View data', exact: true }).click();
    await expect(page.getByRole('table', { name: /Original collected usage values/ })).toBeVisible();
    if (width < 600) {
      const copy = await page.locator('.agy-authentication .account-auth-copy').boundingBox();
      const controls = await page.locator('.agy-authentication .account-auth-actions').boundingBox();
      assert.ok(controls.y - copy.y - copy.height < 24, 'Mobile authentication controls must not have an empty fixed-height gap');
    }
    await page.screenshot({ path: resolve(output, `${admin ? 'admin' : 'member'}-${width}-detail.png`), fullPage: true });
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2), 'Account detail must fit the mobile viewport');
    await page.getByRole('button', { name: 'Sync now', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Updating…', exact: true })).toBeDisabled();
    await expect(page.getByText('Updating account…', { exact: true })).toBeVisible();
    await expect(page.getByText('Account data updated.', { exact: true })).toHaveCount(0);
    await completeSync();
    await expect(page.getByText(reasonWarning || 'Account data updated.', { exact: true })).toBeVisible();
    await checkReason();
    await expect(page.locator('.usage-metrics > div').first().locator('strong')).toHaveText('30.00 $');
    assert.equal(syncCalls, 2);
    const detailReads = calls.filter(call => call.path === `${endpoint}/8`).length;
    await page.getByRole('button', { name: 'Sync now', exact: true }).click();
    await expect(page.getByRole('button', { name: 'Updating…', exact: true })).toBeDisabled();
    await completeSync();
    await expect(page.getByText(syncFailureMessage, { exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Sync now', exact: true })).toBeEnabled();
    await expect(page.locator('.usage-metrics > div').first().locator('strong')).toHaveText('30.00 $');
    assert.equal(calls.filter(call => call.path === `${endpoint}/8`).length, detailReads, 'Failed POST must preserve existing data without a follow-up fetch');
    await page.getByRole('button', { name: 'View submission', exact: true }).click();
    await expect(page.getByText('agy-xxxx-20261210001', { exact: true })).toBeVisible();
    await page.getByRole('button', { name: 'Account details', exact: true }).click();
    await expect(page.getByRole('heading', { name: own.account, exact: true })).toBeVisible();
    const daily = page.locator('.agy-daily-usage');
    await expect(daily.getByRole('button', { name: 'Yesterday', exact: true })).toBeVisible();
    const beforeTabReads = calls.filter(call => call.path.endsWith('/daily-usage')).length;
    await page.getByRole('tab', { name: 'Daily usage', exact: true }).click();
    await expect(daily.getByRole('heading', { name: 'Daily breakdown', exact: true })).toBeVisible();
    assert.equal(calls.filter(call => call.path.endsWith('/daily-usage')).length, beforeTabReads, 'Switching from the compact view must reuse the same loaded daily data');
    await expect(daily.locator('.daily-summary strong').first()).toHaveText('18.75 $');
    const mismatchNotice = daily.locator('details.daily-data-notice');
    await expect(mismatchNotice).toContainText('Usage and amount are included.');
    await mismatchNotice.locator('summary').click();
    await expect(mismatchNotice.locator('time')).toBeVisible();
    await daily.getByRole('button', { name: 'Yesterday', exact: true }).click();
    await expect(daily.locator('.daily-summary strong').first()).toHaveText('3.75 $');
    await expect(mismatchNotice).toHaveCount(0);
    await expect(daily.locator('.daily-summary strong').nth(1)).toHaveText('9,007,199,254,741,000');
    const yesterdayQuery = new URLSearchParams(calls.filter(call => call.path.endsWith('/daily-usage')).at(-1).query);
    assert.equal(yesterdayQuery.get('start_date'), yesterdayQuery.get('end_date'));
    await daily.locator('#daily-model-trigger').click();
    await page.getByRole('checkbox', { name: 'gemini-example', exact: true }).uncheck();
    await page.getByRole('button', { name: 'Done', exact: true }).click();
    await expect(daily.locator('.daily-summary strong').first()).toHaveText('2.50 $');
    await expect(daily.locator('.daily-summary strong').nth(1)).toHaveText('7');
    await daily.locator('#daily-model-trigger').click();
    await page.getByRole('checkbox', { name: 'Select all', exact: true }).check();
    await page.getByRole('button', { name: 'Done', exact: true }).click();
    await daily.getByRole('button', { name: 'Last 30 days', exact: true }).click();
    await expect(daily.locator('.usage-pagination')).toContainText('Page 1 of 3');
    await daily.getByRole('button', { name: 'Next', exact: true }).click();
    await expect(daily.locator('.usage-pagination')).toContainText('Page 2 of 3');
    dailyMode = 'pending';
    await daily.getByRole('button', { name: 'Yesterday', exact: true }).click();
    await expect(daily.locator('.daily-summary strong').first()).toHaveText('—');
    dailyMode = 'zero';
    await daily.getByRole('button', { name: 'Last 7 days', exact: true }).click();
    await expect(daily.locator('.daily-summary strong').first()).toHaveText('0.00 $');
    dailyMode = 'full'; dailyModelsEnabled = false;
    await daily.getByRole('button', { name: 'Yesterday', exact: true }).click();
    await expect(daily.locator('.daily-summary strong').first()).toHaveText('3.75 $');
    await expect(daily.locator('.daily-summary strong').nth(1)).toHaveText('9,007,199,254,741,000');
    if (admin) {
      await expect(daily.locator('#daily-model-trigger')).toBeVisible();
      await expect(daily.getByRole('columnheader', { name: 'Model', exact: true })).toBeVisible();
    } else {
      await expect(daily.locator('#daily-model-trigger')).toHaveCount(0);
      await expect(daily.getByRole('columnheader', { name: 'Model', exact: true })).toHaveCount(0);
      await expect(daily.locator('.overview-daily-chart')).toBeVisible();
      await expect(daily.locator('.daily-table tbody tr')).toHaveCount(1);
    }
    await expect(daily.locator('.daily-footnote')).toContainText('03:30');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2), 'AGY daily details must fit the mobile viewport');
    assert.ok(calls.filter(call => call.path.endsWith('/daily-usage')).every(call => call.method === 'GET'), 'Daily filters only read local data');
    await page.screenshot({ path: resolve(output, `${admin ? 'admin' : 'member'}-${width}-daily.png`), fullPage: true });
    await page.locator('.usage-back').click();
    await expect(page.getByRole('combobox', { name: 'Organization', exact: true })).toHaveText('AGY');
    if (admin) await expect(page.getByRole('searchbox', { name: 'Search accounts' })).toHaveValue('parent@example.test');
    await page.getByRole('button', { name: `Sync ${own.account}`, exact: true }).click();
    await expect(page.getByRole('button', { name: `Sync ${own.account}`, exact: true })).toHaveText('Updating…');
    await completeSync();
    await expect(page.getByText(/Try again in \d+s/)).toBeVisible();
    await expect(page.getByRole('button', { name: `Sync ${own.account}`, exact: true })).toBeDisabled();
    await expect(page.locator('.usage-money').first()).toHaveText('30.00 $');
    assert.equal(syncCalls, 4);
    assert.equal(calls.some(call => /\/sync\//.test(call.path)), false, 'Manual sync must never poll a queued job');
    await page.getByRole('combobox', { name: 'Organization', exact: true }).click();
    await page.getByRole('option', { name: 'Claude', exact: true }).click();
    await expect(page.getByRole('combobox', { name: 'Organization', exact: true })).toHaveText('Claude');
    await expect(page.getByRole('heading', { name: 'No accounts yet', exact: true })).toBeVisible();
    assert.equal(new URL(page.url()).hash.includes('organization=agy'), false);
    assert.equal(calls.some(call => /auth-json|proxy-url|deactivate/.test(call.path)), false, 'Disabled controls must not issue API requests');
    assert.deepEqual(errors, []); assert.deepEqual(unexpected, []);
    passed.push(`${admin ? 'admin' : 'member'} ${width}px: overview, list, details, direct list/detail sync, failure/cooldown, daily ranges/models/zero/missing/visibility, disabled controls, organization routing`);
    await context.close();
  }
  console.log(passed.join('\n'));
} finally {
  await browser?.close();
  await new Promise(done => server.close(done));
}
