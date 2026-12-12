import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Exercise the built application with synthetic APIs only; no Go server or real credentials.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist'), output = resolve(project, 'test-results/agy-i18n');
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
const savedSyncMessage = 'Supplier account queries are temporarily rate limited. Try again in 17 seconds. Previously collected data is retained.';
const syncFailureMessage = 'The supplier website timed out. Previously collected data is retained.';
const rawUpstreamError = '{"detail":"opaque upstream diagnostic","code":"AGY_TEST_DIAGNOSTIC"}';
const proxyURL = 'http://fixture:password@proxy.example.test:8080';
const callbackURL = 'http://localhost:8085/callback?code=fixture-code&state=fixture-state';
const auth = { auth_method: 'consumer', id_token_email: 'agy@example.test', token: { access_token: 'fixture-access', refresh_token: 'fixture-refresh', expiry: '2027-12-10T00:00:00Z' } };
const vendor = { id: '1', name: 'TK Register 0', enabled: true, configured: true, timezone: 'Asia/Shanghai', protocols: [{ id: '1', version_id: '1', code: 'submit_account', name: 'Submit account', operation: 'push', version: 1 }] };
const snapshot = { id: '1', account_id: '8', snapshot_date: '2026-12-10', collected_at: timestamp, account_status: 'active', input_tokens_total: 1200000, output_tokens_total: 450000, cost_total: 72, currency: 'CNY', cost_total_usd: 10, usage_5h_percent: 26, usage_7d_percent: 42, data_source: 'website' };
const own = { can_manage: true, id: '8', user_id: '2', user_email: 'member@example.test', account: auth.id_token_email, plan: 'agy/pro', vendor_id: '1', vendor_name: vendor.name, current_submission_id: '12', latest_submission_id: '12', latest_submitted_at: timestamp, submission_status: 'accepted', remote_id: '860077', platform_account_id: '41169', last_success_at: timestamp, last_attempt_at: timestamp, last_error: savedSyncMessage, account_source: { id: 'myself', label: 'myself' }, snapshot };
const submission = { id: '12', account: own.account, plan: own.plan, vendor_id: '1', vendor_name: vendor.name, remote_id: own.remote_id, remote_alias: 'agy-xxxx-20261210001', status: 'accepted', credential_source: 'refresh_token', created_at: timestamp, updated_at: timestamp, user_email: own.user_email, account_source: own.account_source };
const detail = { submission, executions: [{ id: '20', status: 'succeeded', http_status: 200, request_id: 'fixture-request-id', created_at: timestamp }, { id: '21', status: 'failed', http_status: 400, error_code: 'AGY_TEST_DIAGNOSTIC', error_body: rawUpstreamError, created_at: timestamp }] };
let browser;
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  // Both scopes at desktop/mobile widths, with both languages exercised in each context.
  for (const admin of [false, true]) for (const width of [1280, 393]) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: 'en-US' });
    const page = await context.newPage(), errors = [], unexpected = [], calls = [];
    let finishProxy, finishSubmit;
    const endpoint = admin ? '/admin/agy/accounts' : '/agy/accounts';
    const historyEndpoint = admin ? '/admin/agy/submissions' : '/agy/submissions';
    const historyHash = admin ? '#/account-pool/submissions' : '#/submissions';
    const accountsHash = admin ? '#/account-pool/accounts' : '#/accounts';
    page.on('pageerror', error => errors.push(error.message));
    page.on('dialog', dialog => dialog.accept());
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
      const path = url.pathname.slice('/tk-register/api'.length), method = req.method();
      calls.push({ path, method, query: url.searchParams.toString(), body: method === 'POST' ? req.postDataJSON() : undefined });
      const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
      if (path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
      if (path === '/auth/me') return ok({ user: { id: 2, email: own.user_email, role: admin ? 'admin' : 'member', status: 'active', created_at: timestamp }, csrf_token: 'mock-csrf' });
      if (path === '/members/sources' || path === '/admin/accounts/overview/sources' || path === '/admin/agy/accounts/overview/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }, { id: '3', label: 'child@example.test' }] });
      if (['/vendors', '/agy/vendors'].includes(path)) return ok({ vendors: [vendor] });
      if (path === '/agy/proxy-test') {
        await new Promise(done => { finishProxy = done; }); finishProxy = null;
        return ok({ proxy_check: { ok: true, ip: '203.0.113.10', checked_at: timestamp, elapsed_ms: 5 } });
      }
      const flow = { flow_id: 'agy-mock-flow', status: 'awaiting_code', auth_url: 'https://accounts.example.test/authorize?state=fixture', expires_at: new Date(Date.now() + 1800000).toISOString() };
      if (path === '/agy/credential-flows') return ok(flow);
      if (path === '/agy/credential-flows/agy-mock-flow/exchange') return ok({ ...flow, status: 'ready', account_email: own.account });
      if (path === '/agy/submissions' && method === 'POST') {
        await new Promise(done => { finishSubmit = done; }); finishSubmit = null;
        return ok(detail);
      }
      if (path === historyEndpoint) return ok({ items: [submission], total: 45, page: Number(url.searchParams.get('page') || 1), page_size: 20 });
      if (path === `${historyEndpoint}/12`) return ok(detail);
      if (path === `${endpoint}/overview`) return ok({ summary_available: false, model_costs_enabled: admin, start_date: '', end_date: '', earliest_date: null, timezone: 'Asia/Shanghai', collection_time: '03:30', exchange_rate_cny_per_usd: 7.2, latest_account_data: null, sources: [], rows: [], model_costs: [], daily_totals: [], days: [] });
      if (path === endpoint) return ok({ items: [own], total: 45, page: Number(url.searchParams.get('page') || 1), page_size: 20 });
      if (path === `${endpoint}/8/sync` && method === 'POST') return route.fulfill({ status: 502, contentType: 'application/json', body: JSON.stringify({ success: false, code: 'ACCOUNT_SYNC_FAILED', message: syncFailureMessage }) });
      if (path === `${endpoint}/8`) return ok({ account: own, snapshots: [snapshot], snapshot_count: 1, snapshot_page: 1, snapshot_page_size: 50, trend: Object.fromEntries(['cost_total_usd', 'input_tokens_total', 'output_tokens_total'].map(metric => [metric, [[{ snapshot_id: '1', collected_at: '2026-12-10T01:00:00Z', value: snapshot[metric] / 2 }, { snapshot_id: '2', collected_at: timestamp, value: snapshot[metric] }]]])), trend_reduced: false, interval_seconds: 300, timezone: 'Asia/Shanghai' });
      if (method === 'GET' && /^\/(?:admin\/)?agy\/accounts\/8\/daily-usage$/.test(path)) return ok({ start_date: url.searchParams.get('start_date'), end_date: url.searchParams.get('end_date'), timezone: 'Asia/Shanghai', collection_time: '03:30', currency: 'CNY', exchange_rate_cny_per_usd: 7.2, rows: [], days: [] });
      unexpected.push(`${method} ${path}`);
      return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ success: false, message: 'Unexpected mock request' }) });
    });
    const posts = path => calls.filter(call => call.method === 'POST' && call.path === path);
    const lastQuery = path => new URLSearchParams(calls.filter(call => call.method === 'GET' && call.path === path).at(-1)?.query);
    const choose = async (id, text) => { await page.locator(`#${id}`).click(); await page.getByRole('option', { name: text, exact: true }).click(); };
    const language = async code => {
      await page.locator('#site-language').click();
      await page.getByRole('option', { name: code === 'zh-CN' ? '简体中文' : 'English', exact: true }).click();
      await expect(page.locator('html')).toHaveAttribute('lang', code);
    };
    const roundTripLanguage = async (chinese, english) => {
      const requests = calls.length, url = page.url();
      await language('zh-CN'); await chinese();
      await language('en-US'); await english();
      await page.waitForTimeout(60);
      assert.equal(page.url(), url, 'Changing language must not navigate');
      assert.equal(calls.length, requests, 'Changing language must not refetch or repeat API operations');
    };
    const expectFits = async () => assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2), `AGY ${admin ? 'admin' : 'member'} ${width}px horizontal overflow`);

    if (!admin) {
      await page.goto(`${origin}/tk-register/#/submit`);
      await expect(page.locator('#submit-organization')).toHaveText('Claude');
      await expect(page.locator('.submission-page .organization-select')).toHaveCount(1);
      await expect(page.locator('.authorize-page-tabs [role=tab]')).toHaveCount(2);
      await expect(page.locator('#rt-submit-tab')).toHaveCount(0);
      await roundTripLanguage(async () => {
        await expect(page.getByRole('combobox', { name: '厂商', exact: true })).toHaveText('Claude');
        await expect(page.locator('.authorize-page-tabs [role=tab]')).toHaveCount(2);
      }, async () => { await expect(page.locator('#submit-organization')).toHaveText('Claude'); });
      await choose('submit-organization', 'AGY');
      await expect(page.locator('.authorize-page-tabs [role=tab]')).toHaveCount(3);
      await expect(page.locator('#rt-submit-tab')).toHaveText('Import RT');
      const authorize = page.locator('#authorize-submit-panel');
      await choose('agy-authorize-plan', 'Pro'); await choose('agy-authorize-register_location', 'Japan');
      await page.locator('#agy-authorize-account').fill('entered@example.test');
      await page.locator('#agy-authorize-register_time').fill('2026-12-01');
      await page.locator('#agy-authorize-plan_start_time').fill('2026-12-10');
      await page.locator('#agy-authorize-plan_end_time').fill('2027-01-10');
      await page.locator('#agy-authorize-remark').fill('Keep this draft');
      await authorize.getByLabel('Proxy URL (optional)', { exact: true }).fill(proxyURL);
      await authorize.getByRole('button', { name: 'Test connection', exact: true }).click();
      await expect.poll(() => typeof finishProxy).toBe('function');
      await expect(page.locator('#submit-organization')).toBeDisabled();
      for (const id of ['authorize-submit-tab', 'manual-submit-tab', 'rt-submit-tab']) await expect(page.locator(`#${id}`)).toBeDisabled();
      await language('zh-CN');
      await expect(authorize.getByText('正在测试代理…', { exact: true })).toBeVisible();
      await expect(page.locator('#submit-organization')).toBeDisabled();
      finishProxy();
      await expect(authorize.getByText(/已连接 · 出口 IP 203\.0\.113\.10/)).toBeVisible();
      await expect(page.locator('#submit-organization')).toBeEnabled();
      await language('en-US');
      await expect(authorize.getByText(/Connected · Exit IP 203\.0\.113\.10/)).toBeVisible();
      await expect(authorize.getByLabel('Proxy URL (optional)', { exact: true })).toHaveValue(proxyURL);
      await expect(page.locator('#agy-authorize-remark')).toHaveValue('Keep this draft');
      assert.equal(posts('/agy/proxy-test').length, 1, 'Language change repeated the proxy check');
      await authorize.getByRole('button', { name: 'Generate authorization link', exact: true }).click();
      await expect(page.locator('#agy-callback')).toBeVisible();
      await page.locator('#agy-callback').fill(callbackURL);
      await roundTripLanguage(async () => {
        await expect(authorize.getByRole('button', { name: '授权并提交', exact: true })).toBeVisible();
        await expect(page.locator('#submit-organization')).toHaveText('AGY');
        await expect(page.locator('#rt-submit-tab')).toHaveText('导入 RT');
        await expect(page.locator('#agy-callback')).toHaveValue(callbackURL);
        await expect(authorize.locator('.authorize-link-display')).toHaveText('https://accounts.example.test/authorize?state=fixture');
        await expect(page.locator('#agy-authorize-register_location')).toHaveText('日本');
        await expectFits();
        await page.screenshot({ path: resolve(output, `member-${width}-zh-authorize.png`), fullPage: true });
      }, async () => {
        await expect(page.locator('#agy-authorize-plan')).toHaveText('Pro');
        await expect(page.locator('#agy-authorize-plan_start_time')).toHaveValue('2026-12-10');
        await expect(page.locator('#agy-authorize-register_location')).toHaveText('Japan');
      });
      await authorize.getByRole('button', { name: 'Authorize & submit', exact: true }).click();
      await expect(authorize.getByRole('heading', { name: 'Confirm the authorized account', exact: true })).toBeVisible();
      await roundTripLanguage(async () => {
        await expect(authorize.getByRole('heading', { name: '确认授权账号', exact: true })).toBeVisible();
        await expect(authorize.getByText(own.account, { exact: true })).toBeVisible();
      }, async () => { await expect(authorize.getByRole('button', { name: 'Submit authorized account', exact: true })).toBeVisible(); });
      assert.equal(posts('/agy/credential-flows').length, 1);
      assert.equal(posts('/agy/credential-flows/agy-mock-flow/exchange').length, 1);
      assert.equal(posts('/agy/submissions').length, 0);
      await authorize.getByRole('button', { name: 'Submit authorized account', exact: true }).click();
      await expect.poll(() => typeof finishSubmit).toBe('function');
      await expect(page.locator('#submit-organization')).toBeDisabled();
      for (const id of ['authorize-submit-tab', 'manual-submit-tab', 'rt-submit-tab']) await expect(page.locator(`#${id}`)).toBeDisabled();
      await language('zh-CN');
      await expect(authorize.getByText('正在提交账号…', { exact: true })).toBeVisible();
      finishSubmit();
      await expect(authorize.getByRole('heading', { name: '账号已提交', exact: true })).toBeVisible();
      await language('en-US');
      await expect(authorize.getByRole('heading', { name: 'Account submitted', exact: true })).toBeVisible();
      await expect(page.locator('#submit-organization')).toBeEnabled();
      assert.equal(posts('/agy/submissions').length, 1);
      assert.equal(posts('/agy/submissions')[0].body.credential_flow_id, 'agy-mock-flow');
      assert.equal(posts('/agy/submissions')[0].body.parameters.proxy_url, proxyURL);

      await page.locator('#manual-submit-tab').click();
      await expect(page.locator('#submit-organization')).toHaveText('AGY');
      const upload = page.locator('#manual-submit-panel');
      await upload.getByRole('button', { name: 'Submit account', exact: true }).click();
      await expect(page.locator('#agy-upload-plan-error')).toHaveText('Choose Pro, Ultra 5x, or Ultra 20x.');
      await roundTripLanguage(async () => {
        await expect(page.locator('#agy-upload-plan-error')).toHaveText('请选择 Pro、Ultra 5x 或 Ultra 20x 套餐。');
      }, async () => { await expect(page.locator('#agy-upload-plan-error')).toHaveText('Choose Pro, Ultra 5x, or Ultra 20x.'); });
      await choose('agy-upload-plan', 'Ultra 5x'); await choose('agy-upload-register_location', 'Japan');
      await page.locator('#agy-upload-register_time').fill('2026-12-01');
      await page.locator('#agy-upload-plan_start_time').fill('2026-12-10');
      await page.locator('#agy-upload-plan_end_time').fill('2027-01-10');
      await page.locator('#agy-upload-remark').fill('Independent upload draft');
      await upload.locator('input[type=file]').setInputFiles({ name: 'agy-auth.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(auth)) });
      await roundTripLanguage(async () => {
        await expect(upload.getByRole('button', { name: '上传 JSON', exact: true })).toBeVisible();
        await expect(page.locator('#agy-upload-account')).toHaveValue(auth.id_token_email);
        await expect(page.locator('#agy-upload-auth_json')).toHaveValue(JSON.stringify(auth));
        await expect(upload.getByText('agy-auth.json', { exact: true })).toBeVisible();
        await expectFits();
        await page.screenshot({ path: resolve(output, `member-${width}-zh-upload.png`), fullPage: true });
      }, async () => {
        await expect(page.locator('#agy-upload-plan')).toHaveText('Ultra 5x');
        await expect(page.locator('#agy-upload-register_location')).toHaveText('Japan');
        await expect(page.locator('#agy-upload-remark')).toHaveValue('Independent upload draft');
      });
      await upload.getByRole('button', { name: 'Submit account', exact: true }).click();
      await expect.poll(() => typeof finishSubmit).toBe('function'); finishSubmit();
      await expect(upload.getByRole('heading', { name: 'Account submitted', exact: true })).toBeVisible();
      await roundTripLanguage(async () => { await expect(upload.getByRole('heading', { name: '账号已提交', exact: true })).toBeVisible(); }, async () => { await expect(upload.getByText(submission.remote_alias, { exact: true })).toBeVisible(); });
      assert.equal(posts('/agy/submissions').length, 2, 'Language changes must not repeat either submit method');
      assert.equal(posts('/agy/submissions')[1].body.parameters.auth_json, JSON.stringify(auth));
    }

    await page.goto(`${origin}/tk-register/${historyHash}?organization=agy`);
    await expect(page.locator('.agy-history .account-open')).toBeVisible();
    await page.locator('.agy-history input[type=search]').fill('agy');
    await expect.poll(() => lastQuery(historyEndpoint).get('search')).toBe('agy');
    await choose(`agy-history-${admin ? 'admin' : 'member'}-status`, 'Accepted');
    await expect.poll(() => lastQuery(historyEndpoint).get('status')).toBe('accepted');
    await page.getByRole('button', { name: 'Next page', exact: true }).click();
    await expect(page.locator('.agy-history .pagination')).toContainText('Page 2');
    const historyQuery = lastQuery(historyEndpoint).toString();
    await roundTripLanguage(async () => {
      await expect(page.locator('.agy-history h1')).toHaveText('提交记录');
      await expect(page.locator('.agy-history input[type=search]')).toHaveValue('agy');
      await expect(page.locator(`#agy-history-${admin ? 'admin' : 'member'}-status`)).toHaveText('已受理');
      await expect(page.locator('.agy-history .pagination')).toContainText('2');
      await expect(page.locator('.agy-history th').nth(1)).toHaveText(admin ? '提交人' : '来源');
      await expectFits();
      await page.screenshot({ path: resolve(output, `${admin ? 'admin' : 'member'}-${width}-zh-history.png`), fullPage: true });
    }, async () => { await expect(page.locator('.agy-history .pagination')).toContainText('Page 2'); });
    assert.equal(lastQuery(historyEndpoint).toString(), historyQuery);
    await page.locator('.agy-history .account-open').click();
    await expect(page.locator('.agy-submission-detail')).toBeVisible();
    await roundTripLanguage(async () => {
      await expect(page.locator('.agy-submission-detail')).toContainText('提交请求记录');
      await expect(page.locator('.agy-submission-detail')).toContainText('已完成');
      await expect(page.locator('.agy-submission-detail')).toContainText(submission.remote_alias);
      await expect(page.locator('.agy-submission-detail pre')).toHaveText(rawUpstreamError);
      await expect(page.locator('.agy-submission-detail')).toContainText('AGY_TEST_DIAGNOSTIC');
      await expect(page.locator('.agy-submission-detail')).toContainText('刷新令牌导入');
      await expect(page.locator('.agy-submission-detail')).not.toContainText('Submission attempts');
    }, async () => {
      await expect(page.getByRole('heading', { name: 'Submission attempts', exact: true })).toBeVisible();
      await expect(page.locator('.agy-submission-detail')).toContainText('Refresh token import');
    });

    await page.goto(`${origin}/tk-register/${accountsHash}?organization=agy`);
    await expect(page.getByRole('heading', { name: 'Account summary', exact: true })).toBeAttached();
    await roundTripLanguage(async () => {
      await expect(page.getByRole('heading', { name: '账号汇总', exact: true })).toBeAttached();
      await expect(page.getByRole('combobox', { name: '厂商', exact: true })).toHaveText('AGY');
    }, async () => { await expect(page.getByRole('heading', { name: 'Account summary', exact: true })).toBeAttached(); });
    assert.equal(calls.some(call => call.path === `${endpoint}/overview`), true, 'Overview must use the independent AGY endpoint');
    assert.equal(calls.some(call => call.path === endpoint), false, 'Overview must not fetch the account list');
    await page.getByRole('tab', { name: 'Account list', exact: true }).click();
    await expect(page.getByRole('button', { name: own.account, exact: true })).toBeVisible();
    await page.getByRole('searchbox', { name: 'Search accounts', exact: true }).fill('agy');
    await expect.poll(() => lastQuery(endpoint).get('search')).toBe('agy');
    await choose('agy-account-status', 'Active');
    await expect.poll(() => lastQuery(endpoint).get('status')).toBe('active');
    if (!admin) {
      await page.locator('#agy-account-source').click();
      await page.getByRole('checkbox', { name: 'Select all', exact: true }).uncheck();
      await page.getByRole('checkbox', { name: 'child@example.test', exact: true }).check();
      await page.getByRole('button', { name: 'Done', exact: true }).click();
      await expect.poll(() => lastQuery(endpoint).get('sources')).toBe('3');
    }
    await page.getByRole('navigation', { name: 'Account list pagination', exact: true }).getByRole('button', { name: 'Next', exact: true }).click();
    await expect(page.locator('.usage-pagination-summary')).toContainText('Page 2 of 3');
    const accountQuery = lastQuery(endpoint).toString();
    await roundTripLanguage(async () => {
      await expect(page.getByRole('searchbox', { name: '搜索账号', exact: true })).toHaveValue('agy');
      await expect(page.locator('#agy-account-status')).toHaveText('使用中');
      await expect(page.getByText('账号 ID 41169', { exact: true })).toBeVisible();
      await expect(page.locator('.usage-pagination-summary')).toContainText('2');
      if (!admin) await expect(page.locator('#agy-account-source')).toHaveText('child@example.test');
      await expectFits();
      await page.screenshot({ path: resolve(output, `${admin ? 'admin' : 'member'}-${width}-zh-accounts.png`), fullPage: true });
    }, async () => { await expect(page.locator('.usage-pagination-summary')).toContainText('Page 2 of 3'); });
    assert.equal(lastQuery(endpoint).toString(), accountQuery);
    await page.getByRole('button', { name: own.account, exact: true }).click();
    await expect(page.getByRole('heading', { name: own.account, exact: true })).toBeVisible();
    await choose('agy-date-range', 'Last 30 days');
    await page.locator('.usage-trend-panel').getByRole('button', { name: 'Input tokens', exact: true }).click();
    await page.getByRole('button', { name: 'View data', exact: true }).click();
    await expect(page.getByRole('table', { name: /Original collected usage values/ })).toBeVisible();
    await roundTripLanguage(async () => {
      await expect(page.getByRole('button', { name: '更新 Auth JSON', exact: true })).toBeEnabled();
      for (const name of ['更新 Proxy URL', '下线']) await expect(page.getByRole('button', { name, exact: true })).toBeDisabled();
      await expect(page.getByRole('tab', { name: '每日用量', exact: true })).toBeEnabled();
      await expect(page.locator('#agy-date-range')).toHaveText('最近 30 天');
      await expect(page.locator('.usage-trend-panel').getByRole('button', { name: '输入 Token', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await expect(page.locator('.usage-trend-panel table')).toBeVisible();
      await page.locator('.usage-stale-notice .account-detail-trigger').click();
      await expect(page.locator('.account-error-message')).toHaveText('供应商暂时限制了账号查询。请在 17 秒后重试。已保留上次采集的数据。');
      await page.keyboard.press('Escape');
      await expectFits();
      await page.screenshot({ path: resolve(output, `${admin ? 'admin' : 'member'}-${width}-zh-detail.png`), fullPage: true });
    }, async () => {
      await expect(page.getByRole('button', { name: 'Update Auth JSON', exact: true })).toBeEnabled();
      for (const name of ['Update Proxy URL', 'Take offline']) await expect(page.getByRole('button', { name, exact: true })).toBeDisabled();
      await expect(page.getByRole('tab', { name: 'Daily usage', exact: true })).toBeEnabled();
      await expect(page.locator('#agy-date-range')).toHaveText('Last 30 days');
      await expect(page.locator('.usage-trend-panel').getByRole('button', { name: 'Input tokens', exact: true })).toHaveAttribute('aria-pressed', 'true');
      await expect(page.getByRole('table', { name: /Original collected usage values/ })).toBeVisible();
      await page.locator('.usage-stale-notice .account-detail-trigger').click();
      await expect(page.locator('.account-error-message')).toHaveText(savedSyncMessage);
      await page.keyboard.press('Escape');
    });
    await page.getByRole('button', { name: 'Sync now', exact: true }).click();
    await expect(page.locator('.agy-account-detail').getByText(syncFailureMessage, { exact: true })).toBeVisible();
    await roundTripLanguage(async () => {
      await expect(page.getByText('供应商网站请求超时，已保留此前采集的数据。', { exact: true })).toBeVisible();
    }, async () => { await expect(page.locator('.agy-account-detail').getByText(syncFailureMessage, { exact: true })).toBeVisible(); });
    assert.equal(posts(`${endpoint}/8/sync`).length, 1, 'Changing language must not repeat a failed synchronization');
    await expect(page.locator('.usage-metrics > div').first().locator('strong')).toHaveText('10.00 $');
    assert.equal(calls.some(call => /auth-json|proxy-url|deactivate/.test(call.path)), false, 'Disabled actions issued API requests');
    assert.deepEqual(errors, []); assert.deepEqual(unexpected, []);
    console.log(`AGY i18n passed: ${admin ? 'administrator' : 'member + both submit methods'} ${width}px, English/Chinese, preserved drafts and page state`);
    await context.close();
  }
} finally { await browser?.close(); server.closeAllConnections(); await new Promise(done => server.close(done)); }
