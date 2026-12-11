import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Load the real bundle. All APIs are synthetic; external and missed requests fail.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist'), output = resolve(project, 'test-results/agy-submissions');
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
const auth = { auth_method: 'consumer', id_token_email: 'agy@example.test', token: { access_token: 'fixture-access', refresh_token: 'fixture-refresh', expiry: '2027-12-10T00:00:00Z' }, extra: { preserve: true } };
const vendor = { id: '1', name: 'TK Register 0', enabled: true, configured: true, timezone: 'Asia/Shanghai', protocols: [{ id: '1', version_id: '1', code: 'submit_account', name: 'Submit account', operation: 'push', version: 1 }] };
const submission = { id: '12', account: auth.id_token_email, plan: 'agy/pro', vendor_id: '1', vendor_name: vendor.name, remote_id: '12345', remote_alias: 'agy-fixture', status: 'accepted', created_at: '2026-12-10T01:00:00Z', user_email: 'member@example.test', account_source: { id: 'myself', label: 'myself' } };
const detail = { submission: { ...submission, parameters: { register_time: '2026-12-01', plan_start_time: '2026-12-10', plan_end_time: '2027-01-10' } }, executions: [{ id: '20', status: 'succeeded', http_status: 200, request_id: 'test-request' }] };
let browser;
const passed = [];
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  for (const width of [1280, 393]) for (const scenario of ['upload', 'authorize', 'mismatch', 'unknown', 'metadata']) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: 'en-US' });
    const page = await context.newPage(), unexpected = [], errors = [], calls = [];
    let releaseClaudeProxy;
    page.on('pageerror', error => errors.push(error.message)); page.on('dialog', dialog => dialog.accept());
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
      const path = url.pathname.slice('/tk-register/api'.length), method = req.method(), body = method === 'POST' ? req.postDataJSON() : undefined;
      calls.push({ path, method, body });
      const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
      if (path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
      if (path === '/auth/me') return ok({ user: { id: 2, email: 'member@example.test', role: 'admin', status: 'active', created_at: '2026-12-01T00:00:00Z' }, csrf_token: 'mock-csrf' });
      if (path === '/members/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }, { id: '3', label: 'child@example.test' }] });
      if (path === '/vendors') return ok({ vendors: [vendor] });
      if (path === '/credential-flows/proxy-test') {
        await new Promise(done => { releaseClaudeProxy = done; });
        return ok({ proxy_check: { ok: true, ip: '203.0.113.10', checked_at: new Date().toISOString(), elapsed_ms: 5 } });
      }
      if (path === '/agy/vendors') return scenario === 'metadata' ? route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ success: false, message: 'AGY platform settings are unavailable.' }) }) : ok({ vendors: [vendor] });
      if (path === '/agy/proxy-test') return ok({ proxy_check: { ok: true, ip: '203.0.113.10', checked_at: new Date().toISOString(), elapsed_ms: 5 } });
      const flow = { flow_id: 'agy-mock-flow', status: 'awaiting_code', auth_url: 'https://accounts.example.test/authorize?state=fixture', expires_at: new Date(Date.now() + 1800000).toISOString() };
      if (path === '/agy/credential-flows') return ok(flow);
      if (path === '/agy/credential-flows/agy-mock-flow/exchange') return ok({ ...flow, status: 'ready', account_email: auth.id_token_email });
      if (path === '/agy/submissions' && method === 'POST') return ok(scenario === 'unknown' ? { ...detail, submission: { ...submission, status: 'unknown', remote_id: null, remote_alias: null } } : detail);
      if (['/agy/submissions', '/admin/agy/submissions'].includes(path)) return ok({ items: [submission], total: 1, page: 1, page_size: 20 });
      if (['/agy/submissions/12', '/admin/agy/submissions/12'].includes(path)) return ok(detail);
      if (['/submissions', '/admin/submissions'].includes(path)) return ok({ items: [], total: 0, page: 1, page_size: 20 });
      unexpected.push(`${method} ${path}`); return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ success: false, message: 'Unexpected mock request' }) });
    });
    const choose = async (id, label) => { await page.locator(`#${id}`).click(); await page.getByRole('option', { name: label, exact: true }).click(); };
    await page.goto(`${origin}/tk-register/#/submit`);
    await expect(page.locator('#submit-organization')).toHaveText('Claude');
    if (scenario === 'upload') {
      await page.getByLabel('Account proxy', { exact: true }).fill('http://proxy.example.test:8080');
      await page.getByRole('button', { name: 'Test connection', exact: true }).click();
      await expect(page.locator('#submit-organization')).toBeDisabled();
      await expect(page.getByRole('tab', { name: 'Upload Auth JSON', exact: true })).toBeDisabled();
      await expect.poll(() => typeof releaseClaudeProxy).toBe('function'); releaseClaudeProxy();
      await expect(page.locator('#submit-organization')).toBeEnabled();
      await page.getByLabel('Account proxy', { exact: true }).fill('');
    }
    await choose('submit-organization', 'AGY');
    if (scenario === 'metadata') {
      await expect(page.locator('#authorize-submit-panel').getByText('AGY platform settings are unavailable.', { exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Generate authorization link', exact: true })).toHaveCount(0);
    } else {
      const today = await page.evaluate(() => new Intl.DateTimeFormat('en-CA', { timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit' }).format(new Date()));
      await expect(page.locator('#agy-authorize-register_time')).toHaveValue(today);
      await choose('agy-authorize-plan', 'Ultra 20x');
      await page.getByRole('tab', { name: 'Upload Auth JSON', exact: true }).click();
      await expect(page.locator('#submit-organization')).toHaveText('AGY');
      await expect(page.locator('#agy-upload-account')).toBeVisible();
      await expect(page.locator('#agy-upload-register_time')).toHaveValue(today);
      await expect(page.getByLabel('Account password', { exact: true })).toHaveCount(0);
      await page.getByRole('tab', { name: 'Authorize & submit', exact: true }).click();
      await expect(page.locator('#agy-authorize-plan')).toHaveText('Ultra 20x');
      const mode = ['upload', 'unknown'].includes(scenario) ? 'upload' : 'authorize';
      if (mode === 'upload') await page.getByRole('tab', { name: 'Upload Auth JSON', exact: true }).click();
      const panel = page.locator(mode === 'upload' ? '#manual-submit-panel' : '#authorize-submit-panel');
      await panel.getByRole('button', { name: mode === 'upload' ? 'Submit account' : 'Generate authorization link', exact: true }).click();
      assert.equal(calls.filter(call => ['/agy/submissions', '/agy/credential-flows'].includes(call.path) && call.method === 'POST').length, 0);
      await choose(`agy-${mode}-plan`, 'Pro'); await choose(`agy-${mode}-register_location`, 'Japan');
      await page.locator(`#agy-${mode}-register_time`).fill('2026-12-01');
      await page.locator(`#agy-${mode}-plan_start_time`).fill('2026-12-10'); await page.locator(`#agy-${mode}-plan_end_time`).fill('2027-01-10');
      if (mode === 'upload') {
        await panel.locator('input[type=file]').setInputFiles({ name: 'agy-auth.json', mimeType: 'application/json', buffer: Buffer.from(JSON.stringify(auth)) });
        await expect(page.locator('#agy-upload-account')).toHaveValue(auth.id_token_email);
        await page.evaluate(() => { document.activeElement?.blur(); window.scrollTo(0, 0); });
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false, `${scenario}-${width} form overflow`);
        await page.screenshot({ path: resolve(output, `${scenario}-${width}.png`), fullPage: true });
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
      } else {
        if (scenario === 'mismatch') {
          await page.locator('#agy-authorize-account').fill('different@example.test'); await panel.getByLabel('Proxy URL (optional)', { exact: true }).fill('http://proxy.example.test:8080');
          await panel.getByRole('button', { name: 'Test connection', exact: true }).click(); await expect(panel.getByText(/Connected · Exit IP/)).toBeVisible();
        }
        await page.evaluate(() => { document.activeElement?.blur(); window.scrollTo(0, 0); });
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false, `${scenario}-${width} form overflow`);
        await page.screenshot({ path: resolve(output, `${scenario}-${width}.png`), fullPage: true });
        await panel.getByRole('button', { name: 'Generate authorization link', exact: true }).click(); await expect(page.locator('#agy-callback')).toBeVisible();
        assert.equal(calls.find(call => call.path === '/agy/credential-flows').body.proxy_url, scenario === 'mismatch' ? 'http://proxy.example.test:8080' : undefined);
        await page.locator('#agy-callback').fill('http://localhost:8085/callback?code=fixture-code&state=fixture-state');
        await panel.getByRole('button', { name: 'Authorize & submit', exact: true }).click();
        if (scenario === 'mismatch') {
          await expect(panel.getByRole('heading', { name: 'Confirm the authorized account' })).toBeVisible();
          assert.equal(calls.filter(call => call.path === '/agy/submissions' && call.method === 'POST').length, 0);
          await panel.getByRole('button', { name: 'Submit authorized account', exact: true }).click();
        }
      }
      await expect(panel.getByRole('heading', { name: scenario === 'unknown' ? 'Submission result pending' : 'Account submitted', exact: true })).toBeVisible();
      if (scenario === 'unknown') { await expect(panel.getByRole('button', { name: 'Submit account', exact: true })).toHaveCount(0); await page.waitForTimeout(150); }
      else await expect(panel.getByText('agy-fixture', { exact: true })).toBeVisible();
      const submits = calls.filter(call => call.path === '/agy/submissions' && call.method === 'POST'); assert.equal(submits.length, 1);
      const body = submits[0].body; assert.equal(body.parameters.account, auth.id_token_email);
      assert.equal(body.parameters.register_time, '2026-12-01');
      for (const field of ['password', 'payment_method']) assert.equal(field in body.parameters, false);
      if (mode === 'authorize') { assert.equal(body.credential_flow_id, 'agy-mock-flow'); assert.equal('auth_json' in body.parameters, false); } else assert.equal(body.parameters.auth_json, JSON.stringify(auth));
      await panel.getByRole('button', { name: 'View submission', exact: true }).click(); await expect(page).toHaveURL(/submissions\/12\?organization=agy/);
      await expect(page.locator('.agy-submission-detail')).toBeVisible();
      await expect(page.locator('.agy-detail-grid > div').filter({ has: page.getByText('Registration date', { exact: true }) }).locator('dd')).toHaveText('2026-12-01'); await expect(page.getByRole('button', { name: /Sync|Query metrics|Query bills/ })).toHaveCount(0);
      await page.getByRole('button', { name: 'AGY submission history', exact: true }).click(); await expect(page.locator('#history-organization')).toHaveText('AGY');
      await expect(page.locator('.agy-history')).toBeVisible(); await choose('history-organization', 'Claude'); await expect(page.locator('#history-status')).toBeVisible();
      await page.goto(`${origin}/tk-register/#/account-pool/submissions?organization=agy`); await expect(page.locator('#admin-history-organization')).toHaveText('AGY');
      await expect(page.locator('.agy-history td[data-label="Submitted by"]')).toHaveText('member@example.test');
    }
    assert.deepEqual(unexpected, [], `${scenario}-${width} unexpected requests`); assert.deepEqual(errors, [], `${scenario}-${width} browser errors`);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false, `${scenario}-${width} horizontal overflow`);
    passed.push(`${scenario}-${width}`); await context.close();
  }
  console.log(`AGY browser checks passed: ${passed.join(', ')}`);
} finally { await browser?.close(); await new Promise(done => server.close(done)); }
