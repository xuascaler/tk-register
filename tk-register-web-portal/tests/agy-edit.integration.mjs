import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Built frontend with synthetic local HTTP responses. No supplier or real edits.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist'), output = resolve(project, 'test-results/agy-edit');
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
const timestamp = '2026-12-11T12:00:00Z';
const snapshot = { id: '1', account_id: '8', snapshot_date: '2026-12-11', collected_at: timestamp, source_updated_at: null, account_status: 'login_failed', upstream_status_raw: 'login_failed', input_tokens_total: 0, output_tokens_total: 0, cost_total: 0, currency: 'CNY', cost_total_usd: 0, exchange_rate_cny_per_usd: 7.2, usage_5h_percent: null, reset_5h_at: null, usage_7d_percent: null, reset_7d_at: null, data_source: 'website' };
const original = { can_manage: true, id: '8', account: 'agy-edit@example.test', plan: 'agy/pro', vendor_id: '1', vendor_name: 'TK Register 0', current_submission_id: '12', latest_submission_id: '12', latest_submitted_at: timestamp, submission_status: 'accepted', remote_id: '860077', platform_account_id: '41169', last_success_at: timestamp, last_attempt_at: timestamp, last_error: '', snapshot };
let browser;
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  for (const language of ['zh-CN', 'en-US']) for (const width of [1280, 393]) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: language });
    const page = await context.newPage();
    await page.clock.install({ time: new Date(timestamp) });
    await page.addInitScript(value => localStorage.setItem('tk-register.language', value), language);
    const errors = [], unexpected = [], writes = [];
    let detailReads = 0;
    const currentAccount = () => ({ ...original, plan: writes.length && detailReads >= 4 ? 'agy/ultra-5x' : 'agy/pro' });
    page.on('pageerror', error => errors.push(error.message));
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
      const path = url.pathname.slice('/tk-register/api'.length), method = req.method();
      const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
      if (method === 'GET' && path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
      if (method === 'GET' && path === '/auth/me') return ok({ user: { id: 2, email: 'owner@example.test', role: 'member', status: 'active', created_at: timestamp }, csrf_token: 'mock-csrf' });
      if (method === 'GET' && path === '/members/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }] });
      if (method === 'GET' && path === '/agy/accounts/8') {
        detailReads++;
        return ok({ account: currentAccount(), snapshots: [], snapshot_count: 0, snapshot_page: 1, snapshot_page_size: 50, trend: { cost_total_usd: [], input_tokens_total: [], output_tokens_total: [] }, trend_reduced: false, interval_seconds: 300, timezone: 'Asia/Shanghai' });
      }
      if (path === '/agy/accounts/8/edit' && method === 'GET') return ok({ account: original.account, revision: `revision-${writes.length}`, plan: currentAccount().plan, register_location: 'US', register_time: writes.find(write => write.register_time)?.register_time, plan_start_time: '2026-12-11', plan_end_time: '2027-06-11', remark: writes.at(-1)?.remark || '', credentials_editable: true, credentials_reason: '', has_auth_json: true, has_proxy: false, proxy_url_masked: '' });
      if (path === '/agy/accounts/8/edit' && method === 'POST') {
        writes.push(req.postDataJSON());
        return ok({ updated: true, audit_id: String(writes.length), sync_job_id: writes.length === 1 ? '40' : null, local_saved: writes.length === 1, refresh_status: writes.length === 1 ? 'queued' : 'unconfirmed', refresh_message: writes.length === 1 ? 'Account edited. Sync is queued; account status and plan will update after synchronization.' : 'The supplier accepted the edit, but its local sync task could not be confirmed. Reload the account before trying again; do not automatically resend the edit.', updated_at: timestamp, account: currentAccount() });
      }
      if (method === 'GET' && /^\/(?:admin\/)?agy\/accounts\/8\/daily-usage$/.test(path)) return ok({ start_date: url.searchParams.get('start_date'), end_date: url.searchParams.get('end_date'), timezone: 'Asia/Shanghai', collection_time: '03:30', currency: 'CNY', exchange_rate_cny_per_usd: 7.2, rows: [], days: [] });
      unexpected.push(`${method} ${path}`); return route.fulfill({ status: 500, contentType: 'application/json', body: '{"success":false,"message":"Unexpected fixture call"}' });
    });
    const label = english => language === 'zh-CN' ? ({ 'Edit account': '编辑账号', 'Save changes': '保存更改' })[english] : english;
    await page.goto(`${origin}/tk-register/#/accounts/8?organization=agy`);
    await expect(page.locator('.usage-detail-title .subtitle')).toContainText('agy/pro');
    await page.getByRole('button', { name: label('Edit account'), exact: true }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();
    await expect(dialog.locator('input[id$="-registration"]')).toHaveValue('');
    await expect(dialog.locator('input[id$="-registration"]')).toBeEditable();
    await dialog.locator('input[id$="-registration"]').fill('2026-12-01');
    await dialog.locator('select[id$="-plan"]').selectOption('agy/ultra-5x');
    await dialog.locator('.agy-edit-remark').fill('Edited profile');
    await dialog.getByRole('button', { name: label('Save changes'), exact: true }).click();
    await expect(dialog).toHaveCount(0);
    await expect.poll(() => detailReads).toBe(2);
    await expect(page.locator('.usage-detail-title .subtitle')).toContainText('agy/pro');
    await expect(page.getByText(language === 'zh-CN' ? '账号编辑成功，同步已排队。账号状态和套餐将在同步后更新。' : 'Account edited. Sync is queued; account status and plan will update after synchronization.', { exact: true })).toBeVisible();
    assert.equal(writes.length, 1);
    assert.equal(writes[0].plan, 'agy/ultra-5x');
    assert.equal(writes[0].register_time, '2026-12-01');
    assert.equal('auth_json' in writes[0] || 'proxy_url' in writes[0], false);
    await page.clock.runFor(10_100);
    await expect.poll(() => detailReads).toBe(3);
    await expect(page.locator('.usage-detail-title .subtitle')).toContainText('agy/pro');
    await page.clock.runFor(10_100);
    await expect.poll(() => detailReads).toBe(4);
    await expect(page.locator('.usage-detail-title .subtitle')).toContainText('agy/ultra-5x');
    assert.equal(writes.length, 1, 'Background refresh must never repeat an edit or create another sync');
    await page.getByRole('button', { name: label('Edit account'), exact: true }).click();
    await expect(dialog.locator('select[id$="-plan"]')).toHaveValue('agy/ultra-5x');
    await expect(dialog.locator('input[id$="-registration"]')).toHaveValue('2026-12-01');
    await expect(dialog.locator('input[id$="-registration"]')).not.toBeEditable();
    await dialog.locator('.agy-edit-remark').fill('Second edit with uncertain local persistence');
    await dialog.getByRole('button', { name: label('Save changes'), exact: true }).click();
    await expect(dialog).toHaveCount(0);
    await expect.poll(() => detailReads).toBe(5);
    await expect(page.getByText(language === 'zh-CN' ? '上游已接受编辑，但暂时无法确认本地同步任务。请重新加载账号并核查，不要自动重复提交编辑。' : 'The supplier accepted the edit, but its local sync task could not be confirmed. Reload the account before trying again; do not automatically resend the edit.', { exact: true })).toBeVisible();
    await page.clock.runFor(30_000);
    assert.equal('register_time' in writes[1], false, 'An existing registration date must be preserved by the backend');
    assert.equal(writes.length, 2, 'A confirmed upstream edit with uncertain local save must not be replayed');
    assert.equal(detailReads, 5, 'An unconfirmed local job must not be presented as queued or continue the old polling cycle');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2));
    await page.screenshot({ path: resolve(output, `${language}-${width}-edited.png`), fullPage: true });
    assert.deepEqual(errors, []); assert.deepEqual(unexpected, []);
    await context.close();
  }
  console.log('AGY edit browser flow passed: queued/read-only refresh, observed plan, unconfirmed local result, Chinese/English, desktop/mobile.');
} finally { await browser?.close(); await new Promise(done => server.close(done)); }
