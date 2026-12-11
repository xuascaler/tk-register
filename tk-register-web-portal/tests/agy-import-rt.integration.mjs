import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Exercise the built application with synthetic tokens. No external request is allowed.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist');
const output = resolve(project, 'test-results/agy-import-rt');
await mkdir(output, { recursive: true });
const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const server = createServer(async (req, res) => {
  try {
    const pathname = new URL(req.url, 'http://localhost').pathname;
    const path = resolve(dist, pathname === '/tk-register/' ? 'index.html' : pathname.replace(/^\/tk-register\//, ''));
    if (!pathname.startsWith('/tk-register/') || !path.startsWith(dist + sep) || pathname.includes('/api/')) return res.writeHead(404).end();
    const body = await readFile(path);
    res.writeHead(200, { 'Content-Type': mime[extname(path)] || 'application/octet-stream' });
    res.end(body);
  } catch { res.writeHead(404).end(); }
});
await new Promise((done, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', done); });
const origin = `http://127.0.0.1:${server.address().port}`;
const vendor = { id: '1', name: 'TK Register 0', enabled: true, configured: true, timezone: 'Asia/Shanghai', protocols: [{ id: '1', version_id: '1', code: 'submit_account', name: 'Submit account', operation: 'push', version: 1 }] };
const rtPath = '/agy/credential-flows/import-rt';
const proxy = 'socks5://fixture-user:fixture-password@proxy.example.test:1080';
const initialTime = Date.parse('2026-08-30T17:15:00Z'); // August 31 in Shanghai; six months clamps to February 28.
const initialDates = ['2026-08-31', '2027-02-28'];
const passed = [];
let browser;

try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  for (const width of [1280, 393]) for (const scenario of ['pro', 'ultra-5x', 'ultra', 'invalid', 'missing-plan', 'invalid-plan', 'ambiguous-plan', 'rejected', 'unknown', 'network', 'expiry', 'reset', 'switch', 'validation', 'manual-pro', 'manual-ultra-5x', 'manual-ultra', 'manual-unknown-plan', 'auto-query-failed', 'plan-change']) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: 'en-US', timezoneId: 'America/Los_Angeles' });
    const page = await context.newPage();
    const unexpected = [], errors = [], calls = [], dialogs = [], releases = [];
    const flows = new Map();
    let now = initialTime, flowSequence = 0, releaseVerify, releaseSubmit;
    page.on('pageerror', error => errors.push(error.message));
    page.on('dialog', async dialog => { dialogs.push(dialog.message()); await dialog.accept(); });
    await page.addInitScript(() => localStorage.setItem('tk-register.language', 'en-US'));
    await page.clock.setFixedTime(new Date(now));
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
      const path = url.pathname.slice('/tk-register/api'.length), method = req.method();
      const body = method === 'POST' ? req.postDataJSON() : undefined;
      calls.push({ path, method, body });
      const reply = (status, value) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(value) });
      const ok = data => reply(200, { success: true, data });
      if (path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
      if (path === '/auth/me') return ok({ user: { id: 2, email: 'member@example.test', role: 'admin', status: 'active', created_at: '2026-08-01T00:00:00Z' }, csrf_token: 'mock-csrf' });
      if (path === '/members/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }] });
      if (path === '/vendors' || path === '/agy/vendors') return ok({ vendors: [vendor] });
      if (path === '/agy/proxy-test' && method === 'POST') return ok({ proxy_check: { ok: true, ip: '203.0.113.10', checked_at: new Date(now).toISOString(), elapsed_ms: 5 } });
      if (path === rtPath && method === 'POST') {
        assert.equal(body.vendor_id, vendor.id);
        assert.equal(typeof body.refresh_token, 'string');
        assert.equal(body.refresh_token, body.refresh_token.trim());
        assert.ok(['auto', 'agy/pro', 'agy/ultra-5x', 'agy/ultra-20x'].includes(body.plan), 'import must explicitly send the selected plan mode');
        assert.deepEqual(Object.keys(body).sort(), body.proxy_url ? ['plan', 'proxy_url', 'refresh_token', 'vendor_id'] : ['plan', 'refresh_token', 'vendor_id']);
        if (scenario === 'pro' && body.refresh_token === 'fixture-alpha') await new Promise(done => { releaseVerify = done; releases.push(done); });
        if (body.refresh_token === 'fixture-invalid') return reply(502, { success: false, code: 'UPSTREAM_REJECTED', message: 'Google rejected the refresh token request. Check the refresh token or authorize the account again.' });
        if (body.plan === 'auto' && body.refresh_token === 'fixture-plan-query-failed') return reply(502, { success: false, code: 'AGY_PLAN_QUERY_FAILED', message: 'Unable to read this account’s AGY plan. Check the connection and try again.' });
        if (body.plan === 'auto' && body.refresh_token === 'fixture-ambiguous-plan') return reply(400, { success: false, code: 'PLAN_UNSUPPORTED', message: 'Google could not confirm a supported AGY plan. Select Pro, Ultra 5x, or Ultra 20x manually and validate the refresh token again.' });
        const email = `${body.refresh_token.replace('fixture-', '')}@example.test`;
        const plan = body.plan !== 'auto' ? body.plan : body.refresh_token === 'fixture-missing-plan' ? undefined : body.refresh_token === 'fixture-invalid-plan' ? 'agy/free' : body.refresh_token === 'fixture-lite' ? 'agy/ultra-5x' : ['fixture-beta', 'fixture-rejected', 'fixture-network'].includes(body.refresh_token) ? 'agy/ultra-20x' : 'agy/pro';
        const flow = { flow_id: `agy-rt-flow-${++flowSequence}`, status: 'ready', expires_at: new Date(now + 30 * 60 * 1000).toISOString(), account_email: email, plan };
        flows.set(flow.flow_id, { ...flow, token: body.refresh_token, planMode: body.plan });
        return ok(flow);
      }
      if (path === '/agy/submissions' && method === 'POST') {
        const flow = flows.get(body.credential_flow_id);
        assert.ok(flow, 'submission must use a verified flow');
        assert.equal(body.parameters.account, flow.account_email);
        assert.match(body.parameters.register_time, /^\d{4}-\d{2}-\d{2}$/);
        assert.ok(body.parameters.register_time <= body.parameters.plan_start_time);
        assert.equal(body.vendor_id, vendor.id);
        assert.match(body.client_request_key, /^[0-9a-f-]{36}$/i);
        for (const forbidden of ['plan', 'auth_json', 'refresh_token', 'access_token', 'password', 'payment_method']) assert.equal(forbidden in body.parameters, false, `credential-flow submission leaked ${forbidden}`);
        assert.equal('refresh_token' in body, false);
        if (scenario === 'pro' && flow.token === 'fixture-alpha') await new Promise(done => { releaseSubmit = done; releases.push(done); });
        if (flow.token === 'fixture-network') return reply(503, { success: false, code: 'UPSTREAM_UNAVAILABLE', message: 'The submission result could not be confirmed.' });
        const status = flow.token === 'fixture-unknown' ? 'unknown' : flow.token === 'fixture-rejected' ? 'failed' : 'accepted';
        const id = String(100 + Number(flow.flow_id.split('-').at(-1)));
        return ok({ submission: { id, account: flow.account_email, plan: flow.plan, vendor_id: vendor.id, vendor_name: vendor.name, remote_id: status === 'accepted' ? String(860000 + Number(id)) : null, remote_alias: status === 'accepted' ? `agy-xxxx-${id}` : null, status, source: 'web', credential_source: 'refresh_token', created_at: new Date(now).toISOString(), user_email: 'member@example.test', account_source: { id: 'myself', label: 'myself' } }, executions: [{ id: `execution-${id}`, status: status === 'accepted' ? 'succeeded' : status, http_status: 200, request_id: `request-${id}` }] });
      }
      unexpected.push(`${method} ${path}`);
      return reply(500, { success: false, message: 'Unexpected mock request' });
    });
    const choose = async (id, label) => { await page.locator(`#${id}`).click(); await page.getByRole('option', { name: label, exact: true }).click(); };
    const imports = () => calls.filter(call => call.path === rtPath && call.method === 'POST');
    const submissions = () => calls.filter(call => call.path === '/agy/submissions' && call.method === 'POST');
    const panel = page.locator('#rt-submit-panel');
    const dateDefaults = async (dates = initialDates) => {
      await expect(page.locator('#agy-rt-register_time')).toHaveValue(dates[0]);
      await expect(page.locator('#agy-rt-plan_start_time')).toHaveValue(dates[0]);
      await expect(page.locator('#agy-rt-plan_end_time')).toHaveValue(dates[1]);
      await expect(page.locator('#agy-rt-register_location')).toHaveText('United States');
    };
    const freshForm = async (dates = initialDates) => {
      await expect(page.locator('#agy-rt-tokens')).toHaveValue('');
      await expect(page.locator('#agy-rt-tokens')).toHaveAttribute('type', 'password');
      await expect(panel.getByLabel('Refresh token', { exact: true })).toBeVisible();
      await expect(page.locator('#agy-rt-tokens')).toHaveAttribute('placeholder', 'Paste a refresh token');
      await expect(page.locator('#agy-rt-plan')).toHaveText('Auto');
      await expect(panel.getByRole('combobox', { name: 'Plan', exact: true })).toBeVisible();
      await expect(panel.getByLabel('Proxy URL (optional)', { exact: true })).toHaveValue('');
      await expect(page.locator('#agy-rt-remark')).toHaveValue('');
      await expect(panel.locator('.agy-rt-row')).toHaveCount(0);
      await expect(panel.getByRole('button', { name: 'Validate RT', exact: true })).toBeVisible();
      await expect(panel.getByRole('button', { name: 'Show', exact: true })).toBeVisible();
      await dateDefaults(dates);
    };
    const screenshot = async stage => {
      await page.evaluate(() => { document.activeElement?.blur(); window.scrollTo(0, 0); });
      if (width >= 1000) {
        const title = await page.locator('.submission-title-heading h1').boundingBox();
        const organization = await page.locator('#submit-organization').boundingBox();
        const subtitle = await page.locator('.submission-title-row > .subtitle').boundingBox();
        assert.ok(title && organization && subtitle, 'submission heading and organization must be visible');
        assert.ok(Math.abs(title.y + title.height / 2 - organization.y - organization.height / 2) <= 6, `${scenario}-${width}-${stage} organization must share the title row`);
        assert.ok(organization.x >= title.x + title.width, 'organization selector must be beside the title');
        assert.ok(subtitle.y >= Math.max(title.y + title.height, organization.y + organization.height) - 1, 'subtitle must appear below the title and organization');
      }
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false, `${scenario}-${width}-${stage} horizontal overflow`);
      await page.screenshot({ path: resolve(output, `${scenario}-${width}-${stage}.png`), fullPage: true });
    };
    const fill = async (tokens, { custom = false } = {}) => {
      await page.locator('#agy-rt-tokens').fill(tokens);
      if (custom) {
        await choose('agy-rt-register_location', 'Japan');
        await page.locator('#agy-rt-register_time').fill('2026-12-01');
        await page.locator('#agy-rt-plan_start_time').fill('2026-12-10');
        await page.locator('#agy-rt-plan_end_time').fill('2027-01-10');
        await panel.getByLabel('Proxy URL (optional)', { exact: true }).fill(proxy);
        await panel.locator('details summary').click();
        await page.locator('#agy-rt-remark').fill('Synthetic single RT fixture');
      }
    };
    const verify = async () => {
      await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
      await expect(panel.getByRole('heading', { name: 'Review account', exact: true })).toBeVisible();
      await expect(panel.locator('.agy-rt-row')).toHaveCount(1);
    };
    const assertNoStorageSecrets = async () => {
      const storage = await page.evaluate(() => JSON.stringify({ local: { ...localStorage }, session: { ...sessionStorage } }));
      for (const secret of ['fixture-alpha', 'fixture-beta', 'fixture-unknown', 'fixture-network', 'fixture-rejected', 'fixture-user', 'fixture-password']) assert.equal(storage.includes(secret), false, 'RT or proxy credentials persisted in browser storage');
    };

    try {
      await page.goto(`${origin}/tk-register/#/submit`);
      await expect(page.locator('#submit-organization')).toHaveText('Claude');
      await expect(page.locator('#rt-submit-tab')).toHaveCount(0);
      await choose('submit-organization', 'AGY');
      await expect(page.locator('#submit-organization')).toHaveText('AGY');
      await page.locator('#rt-submit-tab').click();
      await freshForm();

      if (['pro', 'ultra-5x', 'ultra'].includes(scenario)) {
        const token = scenario === 'pro' ? 'fixture-alpha' : scenario === 'ultra-5x' ? 'fixture-lite' : 'fixture-beta';
        const plan = scenario === 'pro' ? 'agy/pro' : scenario === 'ultra-5x' ? 'agy/ultra-5x' : 'agy/ultra-20x';
        await fill(` ${token} `, { custom: true });
        await screenshot('form');
        if (scenario === 'pro') {
          await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
          await expect.poll(() => typeof releaseVerify).toBe('function');
          await expect(page.locator('#submit-organization')).toBeDisabled();
          await expect(page.locator('#manual-submit-tab')).toBeDisabled();
          await expect(page.locator('#agy-rt-tokens')).toBeDisabled();
          await expect(page.locator('#agy-rt-plan')).toBeDisabled();
          releaseVerify();
          await expect(panel.getByRole('heading', { name: 'Review account', exact: true })).toBeVisible();
        } else await verify();
        assert.equal(imports().length, 1, 'validation must issue exactly one credential request');
        assert.equal(imports()[0].body.refresh_token, token);
        assert.equal(imports()[0].body.proxy_url, proxy);
        assert.equal(imports()[0].body.plan, 'auto');
        assert.equal(submissions().length, 0, 'validation must not submit an account');
        await expect(panel.locator('.agy-rt-row')).toHaveCount(1);
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveText(`Detected plan: ${plan}`);
        await expect(panel.getByRole('combobox', { name: 'Plan', exact: true })).toHaveCount(0);
        await screenshot('review');
        if (scenario === 'ultra') {
          const requestCount = calls.length;
          await choose('site-language', '简体中文');
          await expect(panel.locator('.agy-rt-detected-plan')).toHaveText(`已识别套餐: ${plan}`);
          await expect(panel.getByText('可提交', { exact: true })).toHaveCount(1);
          await expect(panel.getByRole('button', { name: '返回', exact: true })).toBeVisible();
          await expect(panel.getByRole('combobox', { name: '套餐', exact: true })).toHaveCount(0);
          await screenshot('review-zh');
          await choose('site-language', 'English');
          assert.equal(calls.length, requestCount, 'changing language must not revalidate the token');
        }
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
        if (scenario === 'pro') {
          await expect.poll(() => typeof releaseSubmit).toBe('function');
          await expect(page.locator('#submit-organization')).toBeDisabled();
          await expect(page.locator('#authorize-submit-tab')).toBeDisabled();
          releaseSubmit();
        }
        await expect(panel.getByRole('heading', { name: 'Import result', exact: true })).toBeVisible();
        assert.equal(submissions().length, 1, 'one import must submit exactly one account');
        assert.deepEqual(submissions()[0].body.parameters, { account: `${token.replace('fixture-', '')}@example.test`, register_location: 'JP', register_time: '2026-12-01', plan_start_time: '2026-12-10', plan_end_time: '2027-01-10', proxy_url: proxy, remark: 'Synthetic single RT fixture' });
        assert.equal(flows.get(submissions()[0].body.credential_flow_id).plan, plan);
        await expect(panel.getByText('Accepted', { exact: true })).toHaveCount(1);
        await expect(panel.getByText('Return ID', { exact: true })).toHaveCount(1);
        await expect(panel.locator('.agy-rt-result-meta dd').filter({ hasText: /^agy-xxxx-/ })).toHaveCount(1);
        await expect(panel.getByRole('button', { name: 'Submit account', exact: true })).toHaveCount(0);
        await screenshot('results');
      } else if (['manual-pro', 'manual-ultra-5x', 'manual-ultra', 'manual-unknown-plan'].includes(scenario)) {
        const plan = scenario === 'manual-ultra' ? 'agy/ultra-20x' : scenario === 'manual-ultra-5x' ? 'agy/ultra-5x' : 'agy/pro';
        // Opposite auto tiers and an unsupported auto tier must not override a manual choice.
        const token = scenario === 'manual-pro' ? 'fixture-beta' : scenario === 'manual-ultra' ? 'fixture-alpha' : 'fixture-invalid-plan';
        await choose('agy-rt-plan', plan === 'agy/pro' ? 'Pro' : plan === 'agy/ultra-5x' ? 'Ultra 5x' : 'Ultra 20x');
        await fill(token);
        await screenshot('form');
        await verify();
        assert.equal(imports().length, 1);
        assert.equal(imports()[0].body.plan, plan);
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveText(`Selected plan: ${plan}`);
        await expect(panel.getByRole('combobox', { name: 'Plan', exact: true })).toHaveCount(0);
        await screenshot('review');
        if (scenario === 'manual-ultra') {
          const requestCount = calls.length;
          await choose('site-language', '简体中文');
          await expect(panel.locator('.agy-rt-detected-plan')).toHaveText(`所选套餐: ${plan}`);
          await screenshot('review-zh');
          await choose('site-language', 'English');
          assert.equal(calls.length, requestCount, 'changing language must not alter the selected plan');
        }
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
        await expect(panel.getByRole('heading', { name: 'Import result', exact: true })).toBeVisible();
        assert.equal(submissions().length, 1);
        assert.equal(flows.get(submissions()[0].body.credential_flow_id).plan, plan);
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveText(`Selected plan: ${plan}`);
        await expect(panel.getByText('Accepted', { exact: true })).toHaveCount(1);
        await screenshot('results');
      } else if (scenario === 'plan-change') {
        await fill('fixture-beta');
        await verify();
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveText('Detected plan: agy/ultra-20x');
        const originalFlowID = [...flows.keys()][0];
        await panel.getByRole('button', { name: 'Back', exact: true }).click();
        await expect(page.locator('#agy-rt-plan')).toHaveText('Auto');
        await choose('agy-rt-plan', 'Pro');
        await expect(panel.locator('.agy-rt-row')).toHaveCount(0);
        assert.equal(submissions().length, 0);
        await verify();
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveText('Selected plan: agy/pro');
        const revisedFlowID = [...flows.keys()].at(-1);
        assert.notEqual(revisedFlowID, originalFlowID, 'changing a reviewed plan must validate a new credential flow');
        assert.deepEqual(imports().map(call => call.body.plan), ['auto', 'agy/pro']);
        assert.deepEqual(imports().map(call => call.body.refresh_token), ['fixture-beta', 'fixture-beta']);
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
        await expect(panel.getByRole('heading', { name: 'Import result', exact: true })).toBeVisible();
        assert.equal(submissions().length, 1);
        assert.equal(submissions()[0].body.credential_flow_id, revisedFlowID, 'submission must bind to the most recently reviewed plan');
        assert.equal(flows.get(revisedFlowID).plan, 'agy/pro');
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveText('Selected plan: agy/pro');
        await screenshot('results');
      } else if (scenario === 'auto-query-failed' || scenario === 'ambiguous-plan') {
        await fill(scenario === 'ambiguous-plan' ? 'fixture-ambiguous-plan' : 'fixture-plan-query-failed');
        await verify();
        assert.equal(imports()[0].body.plan, 'auto');
        await expect(panel.getByRole('button', { name: 'Submit account', exact: true })).toBeDisabled();
        await expect(panel.getByText('Validation failed', { exact: true })).toHaveCount(1);
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveCount(0);
        assert.equal(submissions().length, 0, 'Auto must not silently choose a paid plan when detection fails');
        if (scenario === 'ambiguous-plan') {
          await expect(panel.getByText('Google could not confirm a supported AGY plan. Select Pro, Ultra 5x, or Ultra 20x manually and validate the refresh token again.', { exact: true })).toBeVisible();
          await choose('site-language', '简体中文');
          await expect(panel.getByText('Google 未能确认受支持的 AGY 套餐。请手动选择 Pro、Ultra 5x 或 Ultra 20x，然后重新验证刷新令牌。', { exact: true })).toBeVisible();
        }
        await screenshot('validation-failed');
      } else if (['invalid', 'missing-plan', 'invalid-plan'].includes(scenario)) {
        await fill(`fixture-${scenario}`);
        await verify();
        await expect(panel.getByRole('button', { name: 'Submit account', exact: true })).toBeDisabled();
        await expect(panel.getByText('Validation failed', { exact: true })).toHaveCount(1);
        await expect(panel.locator('.agy-rt-detected-plan')).toHaveCount(0);
        if (scenario !== 'invalid') await expect(panel.getByText('A supported AGY plan could not be detected. Validate the refresh token again.', { exact: true })).toHaveCount(1);
        assert.equal(imports().length, 1);
        assert.equal(submissions().length, 0, 'invalid credentials or missing/unsupported plans must not submit');
        await screenshot('validation-failed');
      } else if (['unknown', 'network', 'rejected'].includes(scenario)) {
        await fill(`fixture-${scenario}`);
        await verify();
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
        await expect(panel.getByRole('heading', { name: 'Import result', exact: true })).toBeVisible();
        await expect(panel.getByText(scenario === 'rejected' ? 'Submission failed' : 'Submission result pending', { exact: true })).toHaveCount(1);
        if (scenario !== 'rejected') await expect(panel.getByText('Check Submission history before making another attempt. This request will not be submitted again automatically.', { exact: true })).toBeVisible();
        await expect(panel.getByRole('button', { name: 'Submit account', exact: true })).toHaveCount(0);
        await expect(panel.getByRole('button', { name: /Retry|Try again/i })).toHaveCount(0);
        await page.waitForTimeout(350);
        assert.equal(submissions().length, 1, 'unsuccessful or unknown responses must never cause automatic retries');
        assert.equal(imports().length, 1);
        await screenshot('results');
      } else if (scenario === 'expiry') {
        await fill('fixture-alpha');
        await verify();
        now += 31 * 60 * 1000;
        await page.clock.setFixedTime(new Date(now));
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
        await expect(panel.getByRole('heading', { name: 'Import result', exact: true })).toBeVisible();
        await expect(panel.getByText('This token verification has expired. Validate the refresh token again.', { exact: true })).toBeVisible();
        assert.equal(submissions().length, 0, 'expired flows must not reach the submit endpoint');
        await screenshot('results');
      } else if (scenario === 'reset') {
        await choose('agy-rt-plan', 'Ultra 20x');
        await fill('fixture-alpha', { custom: true });
        await panel.getByRole('button', { name: 'Show', exact: true }).click();
        await expect(page.locator('#agy-rt-tokens')).toHaveAttribute('type', 'text');
        await panel.getByRole('button', { name: 'Test connection', exact: true }).click();
        await expect(panel.getByText(/Connected · Exit IP/)).toBeVisible();
        await verify();
        await panel.getByRole('button', { name: 'Submit account', exact: true }).click();
        await expect(panel.getByRole('heading', { name: 'Import result', exact: true })).toBeVisible();
        now = Date.parse('2026-09-30T17:15:00Z');
        await page.clock.setFixedTime(new Date(now));
        await panel.getByRole('button', { name: 'Process next account', exact: true }).click();
        await freshForm(['2026-10-01', '2027-04-01']);
        await expect(panel.getByText(/Connected · Exit IP/)).toHaveCount(0);
        await expect(panel.getByRole('button', { name: 'Test connection', exact: true })).toBeDisabled();
        await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
        await expect(panel.getByText('Enter a refresh token.', { exact: true })).toBeVisible();
        assert.equal(imports().length, 1);
        assert.equal(submissions().length, 1);
        await screenshot('fresh-form');
      } else if (scenario === 'switch') {
        await choose('agy-rt-plan', 'Pro');
        await fill('fixture-alpha', { custom: true });
        await panel.getByRole('button', { name: 'Show', exact: true }).click();
        await page.locator('#manual-submit-tab').click();
        await expect(page.locator('#rt-submit-panel')).toHaveCount(0);
        await expect(page.locator('#submit-organization')).toHaveText('AGY');
        await expect(page.locator('#agy-upload-account')).toBeVisible();
        await page.locator('#rt-submit-tab').click();
        await freshForm();
        await choose('agy-rt-plan', 'Ultra 5x');
        await fill('fixture-beta');
        await verify();
        await page.locator('#authorize-submit-tab').click();
        await expect(page.locator('#agy-authorize-account')).toBeVisible();
        await page.locator('#rt-submit-tab').click();
        await freshForm();
        await choose('agy-rt-plan', 'Pro');
        await fill('fixture-alpha');
        await choose('submit-organization', 'Claude');
        await expect(page.locator('#rt-submit-tab')).toHaveCount(0);
        await expect(page.locator('#rt-submit-panel')).toHaveCount(0);
        await expect(page.locator('#authorize-submit-tab')).toHaveAttribute('aria-selected', 'true');
        await expect(page.locator('#authorize-submit-panel').getByLabel('Account proxy', { exact: true })).toBeVisible();
        assert.equal(dialogs.length, 1, 'changing organization with an RT draft should confirm discard');
        await choose('submit-organization', 'AGY');
        await page.locator('#rt-submit-tab').click();
        await freshForm();
        assert.equal(submissions().length, 0, 'navigation must not submit a previous verified flow');
        assert.equal(imports().length, 1);
        await screenshot('fresh-form');
      } else {
        const tokenField = page.locator('#agy-rt-tokens');
        const multilineError = 'One refresh token at a time. Multiline input is not supported.';
        await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
        await expect(panel.getByText('Enter a refresh token.', { exact: true })).toBeVisible();
        await tokenField.fill('fixture-original');
        for (const pasted of ['fixture-alpha\nfixture-beta', 'fixture-alpha\r\nfixture-beta', 'fixture-alpha\rfixture-beta', 'fixture-alpha fixture-beta']) {
          const rejected = await tokenField.evaluate((field, text) => {
            field.focus(); field.select();
            const clipboardData = new DataTransfer();
            clipboardData.setData('text/plain', text);
            const event = new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true });
            field.dispatchEvent(event);
            return event.defaultPrevented;
          }, pasted);
          assert.equal(rejected, true, 'invalid paste must be prevented before input strips line breaks');
          await expect(tokenField).toHaveValue('fixture-original');
          await expect(panel.getByText(multilineError, { exact: true })).toBeVisible();
        }
        assert.equal(imports().length, 0, 'rejected paste must not trigger verification');
        await choose('site-language', '简体中文');
        await expect(panel.getByText(multilineError, { exact: true })).toHaveCount(0);
        await expect(panel.getByText('每次只能输入一个刷新令牌，不支持多行输入。', { exact: true })).toBeVisible();
        await screenshot('multiline-zh');
        await choose('site-language', 'English');
        await panel.getByRole('button', { name: 'Clear token', exact: true }).click();
        await expect(tokenField).toHaveValue('');
        await expect(panel.getByText(multilineError, { exact: true })).toHaveCount(0);
        await tokenField.evaluate(field => {
          field.focus(); field.select();
          const clipboardData = new DataTransfer();
          clipboardData.setData('text/plain', ' fixture-alpha\r\n');
          field.dispatchEvent(new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true }));
        });
        await expect(tokenField).toHaveValue('fixture-alpha');
        await expect(panel.getByText(multilineError, { exact: true })).toHaveCount(0);
        const dropped = await tokenField.evaluate(field => {
          const dataTransfer = new DataTransfer();
          dataTransfer.setData('text/plain', 'fixture-beta\nfixture-gamma');
          const event = new DragEvent('drop', { dataTransfer, bubbles: true, cancelable: true });
          field.dispatchEvent(event);
          return event.defaultPrevented;
        });
        assert.equal(dropped, true, 'multiline drop must not bypass paste validation');
        await expect(tokenField).toHaveValue('fixture-alpha');
        await expect(panel.getByText(multilineError, { exact: true })).toBeVisible();
        await tokenField.fill('fixture-alpha fixture-beta');
        await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
        await expect(panel.getByText(multilineError, { exact: true })).toBeVisible();
        await tokenField.fill('fixture-alpha');
        await page.locator('#agy-rt-plan_end_time').fill(initialDates[0]);
        await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
        await expect(page.locator('#agy-rt-plan_end_time-error')).toBeVisible();
        await page.locator('#agy-rt-plan_end_time').fill(initialDates[1]);
        await panel.getByLabel('Proxy URL (optional)', { exact: true }).fill('file:///private/test');
        await panel.getByRole('button', { name: 'Validate RT', exact: true }).click();
        await expect(page.locator('#agy-rt-proxy_url-error')).toBeVisible();
        assert.equal(imports().length, 0, 'invalid form or multiple tokens must fail before credential requests');
        assert.equal(submissions().length, 0);
        await screenshot('validation');
      }
      await assertNoStorageSecrets();
      assert.deepEqual(unexpected, [], `${scenario}-${width} unexpected requests`);
      assert.deepEqual(errors, [], `${scenario}-${width} browser errors`);
      assert.equal(calls.some(call => call.method === 'POST' && ['/credential-flows', '/submissions', '/agy/credential-flows'].includes(call.path)), false, 'Import RT must not invoke Claude or authorization-code submission');
      passed.push(`${scenario}-${width}`);
    } finally {
      releases.forEach(release => release());
      await context.close();
    }
  }
  console.log(`AGY Import RT browser checks passed: ${passed.join(', ')}`);
} finally {
  await browser?.close();
  await new Promise(done => server.close(done));
}
