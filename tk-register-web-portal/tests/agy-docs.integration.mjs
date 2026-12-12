import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile, mkdir } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Real built UI, synthetic authentication only. No server, Google, or supplier writes.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist'), output = resolve(project, 'test-results/agy-docs');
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
const agyPath = '/vendors/tk-register-0/agy/accounts';
const claudePath = '/vendors/tk-register-0/claude/accounts';
const endpointURL = `${origin}/tk-register/api/v1${agyPath}`;
const topic = '#/docs/submit-agy-account';
const labels = {
  'en-US': { title: 'Submit an AGY account', nav: 'Submit AGY account', claude: 'Submit an account', parameters: 'Parameters', example: 'cURL example', response: 'Response', errors: 'Errors' },
  'zh-CN': { title: '提交 AGY 账号', nav: '提交 AGY 账号', claude: '提交账号', parameters: '参数', example: 'cURL 示例', response: '响应', errors: '错误' },
};
let browser;
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  for (const width of [1280, 393]) for (const initialLanguage of ['en-US', 'zh-CN']) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: initialLanguage });
    const page = await context.newPage(), errors = [], unexpected = [], calls = [];
    let currentLanguage = initialLanguage;
    await page.addInitScript(code => {
      localStorage.setItem('tk-register.language', code);
      // Capture the UI's exact copy payload without reading or changing the OS clipboard.
      window.__agyDocsCopy = null;
      Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async value => { window.__agyDocsCopy = String(value); } } });
    }, initialLanguage);
    page.on('pageerror', error => errors.push(error.message));
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
      const path = url.pathname.slice('/tk-register/api'.length), method = req.method(); calls.push({ path, method });
      const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
      if (method === 'GET' && path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
      if (method === 'GET' && path === '/auth/me') return ok({ user: { id: 2, email: 'docs@example.test', role: 'member', status: 'active', created_at: '2026-12-10T00:00:00Z' }, csrf_token: 'mock-csrf' });
      if (method === 'GET' && path === '/members/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }] });
      if (method === 'GET' && path === '/exchange-rate') return ok({ exchange_rate_cny_per_usd: 7.2 });
      unexpected.push(`${method} ${path}`);
      return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ success: false, message: 'Unexpected documentation API request' }) });
    });
    const docs = page.locator('.api-docs');
    const activePanel = () => docs.getByRole('tabpanel');
    const expectFits = async () => assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2), `${initialLanguage} ${width}px documentation overflow`);
    const verifySection = async section => {
      await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(labels[currentLanguage].title);
      await expect(docs.getByRole('tab')).toHaveCount(4);
      await expect(docs.getByRole('tab', { name: labels[currentLanguage][section], exact: true })).toHaveAttribute('aria-selected', 'true');
      await expect(activePanel()).toBeVisible();
      assert.equal(new URL(page.url()).hash, section === 'parameters' ? topic : `${topic}/${section}`);
    };
    const selectSection = async section => {
      await docs.getByRole('tab', { name: labels[currentLanguage][section], exact: true }).click();
      await verifySection(section);
    };
    const changeLanguage = async code => {
      const before = page.url(), requestCount = calls.length;
      await page.locator('#site-language').click();
      await page.getByRole('option', { name: code === 'zh-CN' ? '简体中文' : 'English', exact: true }).click();
      currentLanguage = code;
      await expect(page.locator('html')).toHaveAttribute('lang', code);
      assert.equal(page.url(), before, 'Language change must preserve documentation topic and section');
      assert.equal(calls.length, requestCount, 'Documentation language change must not request API data');
    };
    const copy = async (button, expected) => {
      await page.evaluate(() => { window.__agyDocsCopy = null; });
      await button.click();
      await expect.poll(() => page.evaluate(() => window.__agyDocsCopy)).toBe(expected);
      await expect(docs.locator('.api-docs-feedback')).not.toBeEmpty();
    };

    await page.goto(`${origin}/tk-register/#/docs`);
    await expect(page.locator('html')).toHaveAttribute('lang', initialLanguage);
    const agyEntry = docs.locator(`.api-docs-api-row[href="${topic}"]`);
    const claudeEntry = docs.locator('.api-docs-api-row[href="#/docs/submit-account"]');
    await expect(agyEntry).toBeVisible(); await expect(claudeEntry).toBeVisible();
    await expect(agyEntry.locator('.api-docs-api-title')).toHaveText(labels[currentLanguage].title);
    await expect(agyEntry.locator('code')).toHaveText(agyPath);
    await expect(claudeEntry.locator('code')).toHaveText(claudePath);
    const linkedTopics = await docs.locator('.api-docs-api-list > a').evaluateAll(links => links.map(link => link.getAttribute('href')));
    assert.equal(Math.abs(linkedTopics.indexOf(topic) - linkedTopics.indexOf('#/docs/submit-account')), 1, 'AGY and Claude submission references should be adjacent');
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-index.png`), fullPage: true });

    await agyEntry.click(); await verifySection('parameters');
    await expect(docs.locator(`.api-docs-topic-nav a[href="${topic}"]`)).toHaveText(labels[currentLanguage].nav);
    await expect(docs.locator(`.api-docs-topic-nav a[href="${topic}"]`)).toHaveAttribute('aria-current', 'page');
    await expect(docs.locator('.api-docs-meta')).toContainText('agy:submit');
    await expect(docs.locator('.api-docs-endpoint > code')).toHaveText(agyPath);
    await copy(docs.locator('.api-docs-endpoint button'), endpointURL);
    const fieldNames = await activePanel().locator('tbody th code').allTextContents();
    for (const field of ['plan', 'account', 'auth_json', 'register_location', 'register_time', 'plan_start_time', 'plan_end_time']) assert.ok(fieldNames.includes(field), `Missing AGY parameter ${field}`);
    for (const field of ['password', 'payment_method', 'claude_device_ids']) assert.equal(fieldNames.includes(field), false, `Claude-only parameter leaked into AGY: ${field}`);
    const planRow = activePanel().locator('tbody tr').filter({ has: page.locator('th code', { hasText: /^plan$/ }) });
    for (const plan of ['agy/pro', 'agy/ultra-5x', 'agy/ultra-20x']) await expect(planRow).toContainText(plan);
    await expect(planRow).toContainText(initialLanguage === 'zh-CN' ? '新提交不再接受旧值 agy/ultra' : 'Legacy agy/ultra is not accepted for new submissions');
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-parameters.png`), fullPage: true });

    await selectSection('example');
    const curlBlock = activePanel().locator('.api-docs-code-frame').filter({ has: page.locator('pre', { hasText: 'curl --' }) }).first();
    const curl = await curlBlock.locator('pre').innerText();
    assert.ok(curl.includes(endpointURL), 'cURL must use this deployment origin');
    assert.equal(curl.includes('Idempotency-Key'), false);
    assert.equal(curl.includes('/claude/accounts'), false);
    const headers = [...curl.matchAll(/-H\s+(?:"([^"]+)"|'([^']+)')/g)].map(match => match[1] || match[2]);
    assert.equal(headers.length, 2, 'AGY cURL should show only the bearer and JSON content-type headers');
    assert.ok(headers.some(value => value.startsWith('Authorization: Bearer ')));
    assert.ok(headers.includes('Content-Type: application/json'));
    const bodyMatch = curl.match(/<<'JSON'\s*\n([\s\S]+)\nJSON\s*$/);
    assert.ok(bodyMatch, 'cURL must include a complete JSON example');
    const body = JSON.parse(bodyMatch[1]);
    assert.ok(['agy/pro', 'agy/ultra-5x', 'agy/ultra-20x'].includes(body.plan));
    assert.equal(body.account, body.auth_json.id_token_email);
    assert.equal(typeof body.auth_json.token.access_token, 'string');
    assert.equal(typeof body.auth_json.token.refresh_token, 'string');
    assert.equal('password' in body, false); assert.match(body.register_time, /^\d{4}-\d{2}-\d{2}$/);
    assert.ok(body.register_time <= body.plan_start_time && body.plan_start_time < body.plan_end_time);
    await copy(curlBlock.getByRole('button'), curl);
    await changeLanguage(initialLanguage === 'en-US' ? 'zh-CN' : 'en-US'); await verifySection('example');
    await expect(activePanel().locator('pre').filter({ hasText: 'curl --' })).toHaveText(curl);
    await changeLanguage(initialLanguage); await verifySection('example');
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-example.png`), fullPage: true });

    await selectSection('response');
    await expect(activePanel()).toContainText('data.submission.status');
    for (const state of ['accepted', 'failed', 'unknown', 'running']) await expect(activePanel()).toContainText(state);
    const responseBlock = activePanel().locator('.api-docs-code-frame').filter({ has: page.locator('pre', { hasText: '"submission"' }) }).first();
    const responseText = await responseBlock.locator('pre').innerText();
    const response = JSON.parse(responseText);
    assert.equal(response.success, true);
    assert.equal(response.data.submission.status, 'accepted');
    assert.equal(typeof response.data.submission.remote_id, 'string');
    assert.ok(response.data.submission.remote_alias.startsWith('agy-'));
    assert.ok(Array.isArray(response.data.executions));
    await copy(responseBlock.getByRole('button'), responseText);
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-response.png`), fullPage: true });

    await selectSection('errors');
    const invalidRequest = activePanel().locator('.api-docs-error-table tbody tr').filter({ hasText: 'INVALID_REQUEST' });
    await expect(invalidRequest.first()).toContainText('400');
    await expect(activePanel()).toContainText('3 MiB');
    await expect(activePanel()).toContainText('429');
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-errors.png`), fullPage: true });
    await page.goBack(); await verifySection('response');
    await page.goBack(); await verifySection('example');

    // Hash routes must survive direct entry and a full browser reload.
    for (const section of ['parameters', 'example', 'response', 'errors']) {
      await page.goto(`${origin}/tk-register/${section === 'parameters' ? topic : `${topic}/${section}`}`);
      currentLanguage = initialLanguage;
      await verifySection(section);
      await page.reload(); await verifySection(section);
    }

    // The independent AGY lookup keeps the same read contract as Claude.
    const lookupTopic = '#/docs/agy-account-lookup';
    const lookupEndpoint = `${origin}/tk-register/api/v1${agyPath}/lookup`;
    const lookupTitle = () => currentLanguage === 'zh-CN' ? '查询 AGY 账号' : 'Look up an AGY account';
    await page.goto(`${origin}/tk-register/#/docs`);
    await expect(docs.locator(`.api-docs-api-row[href="${lookupTopic}"]`)).toBeVisible();
    await docs.locator(`.api-docs-api-row[href="${lookupTopic}"]`).click();
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(lookupTitle());
    await expect(docs.locator('.api-docs-meta')).toContainText('accounts:read');
    await expect(docs.locator('.api-docs-meta')).toContainText('600');
    await copy(docs.locator('.api-docs-endpoint button'), lookupEndpoint);
    assert.deepEqual(await activePanel().locator('tbody th code').allTextContents(), ['username', 'account']);
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-lookup-parameters.png`), fullPage: true });
    await docs.getByRole('tab', { name: labels[currentLanguage].example, exact: true }).click();
    const lookupCurlBlock = activePanel().locator('.api-docs-code-frame').filter({ has: page.locator('pre', { hasText: 'curl --' }) }).first();
    const lookupCurl = await lookupCurlBlock.locator('pre').innerText();
    assert.ok(lookupCurl.includes(lookupEndpoint));
    assert.ok(lookupCurl.includes('--get'));
    assert.equal([...lookupCurl.matchAll(/--data-urlencode/g)].length, 2);
    assert.ok(lookupCurl.includes('username=') && lookupCurl.includes('account='));
    assert.equal(/--data-binary|auth_json|Idempotency-Key|Content-Type|\/claude\//.test(lookupCurl), false);
    await copy(lookupCurlBlock.getByRole('button'), lookupCurl);
    await changeLanguage(initialLanguage === 'en-US' ? 'zh-CN' : 'en-US');
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(lookupTitle());
    assert.equal(new URL(page.url()).hash, `${lookupTopic}/example`);
    await expect(activePanel().locator('pre').filter({ hasText: 'curl --' })).toHaveText(lookupCurl);
    await changeLanguage(initialLanguage);
    await docs.getByRole('tab', { name: labels[currentLanguage].response, exact: true }).click();
    const lookupResponseBlock = activePanel().locator('.api-docs-code-frame').filter({ has: page.locator('pre', { hasText: '"snapshot"' }) }).first();
    const lookupResponseText = await lookupResponseBlock.locator('pre').innerText();
    const lookupResponse = JSON.parse(lookupResponseText);
    assert.equal(lookupResponse.success, true);
    assert.equal(lookupResponse.data.plan, 'agy/pro');
    assert.equal(lookupResponse.data.remote_id, '860077');
    assert.equal(lookupResponse.data.platform_account_id, '41169');
    assert.equal(lookupResponse.data.snapshot.account_id, lookupResponse.data.id);
    assert.equal(lookupResponse.data.snapshot.exchange_rate_cny_per_usd, 7.2);
    assert.equal(lookupResponse.data.snapshot.cost_total_usd, lookupResponse.data.snapshot.cost_total / 7.2);
    for (const secret of ['auth_json', 'access_token', 'refresh_token', 'password', 'remote_alias']) assert.equal(lookupResponseText.includes(`"${secret}"`), false);
    await copy(lookupResponseBlock.getByRole('button'), lookupResponseText);
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-lookup-response.png`), fullPage: true });
    await docs.getByRole('tab', { name: labels[currentLanguage].errors, exact: true }).click();
    for (const code of ['INVALID_REQUEST', 'INVALID_API_TOKEN', 'INSUFFICIENT_SCOPE', 'ACCOUNT_NOT_FOUND', 'METHOD_NOT_ALLOWED', 'RATE_LIMITED', 'UNAVAILABLE']) await expect(activePanel()).toContainText(code);
    await page.goBack();
    assert.equal(new URL(page.url()).hash, `${lookupTopic}/response`);
    for (const section of ['parameters', 'example', 'response', 'errors']) {
      const hash = section === 'parameters' ? lookupTopic : `${lookupTopic}/${section}`;
      await page.goto(`${origin}/tk-register/${hash}`);
      currentLanguage = initialLanguage;
      await page.reload();
      await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(lookupTitle());
      await expect(docs.getByRole('tab', { name: labels[currentLanguage][section], exact: true })).toHaveAttribute('aria-selected', 'true');
      assert.equal(new URL(page.url()).hash, hash);
    }

    // Credential updates have their own AGY route, body, audit semantics, and translations.
    const updateTopic = '#/docs/update-agy-auth-json';
    const updateEndpoint = `${origin}/tk-register/api/v1${agyPath}/auth-json`;
    const updateTitle = () => currentLanguage === 'zh-CN' ? '更新 AGY Auth JSON' : 'Update AGY Auth JSON';
    await page.goto(`${origin}/tk-register/#/docs`);
    await docs.locator(`.api-docs-api-row[href="${updateTopic}"]`).click();
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(updateTitle());
    await expect(docs.locator('.api-docs-meta')).toContainText('agy:auth-json:update');
    await copy(docs.locator('.api-docs-endpoint button'), updateEndpoint);
    assert.deepEqual(await activePanel().locator('section').first().locator('tbody th code').allTextContents(), ['username', 'account', 'auth_json']);
    await expect(activePanel()).toContainText('bound_failed');
    await expect(activePanel()).toContainText('cpa_proxy_url');
    await expectFits();
    await docs.getByRole('tab', { name: labels[currentLanguage].example, exact: true }).click();
    const updateCurlBlock = activePanel().locator('.api-docs-code-frame').filter({ has: page.locator('pre', { hasText: 'curl --' }) }).first();
    const updateCurl = await updateCurlBlock.locator('pre').innerText();
    assert.ok(updateCurl.includes(updateEndpoint));
    const updateBody = JSON.parse(updateCurl.match(/<<'JSON'\s*\n([\s\S]+)\nJSON\s*$/)[1]);
    assert.deepEqual(Object.keys(updateBody), ['username', 'account', 'auth_json']);
    assert.equal(updateBody.account, updateBody.auth_json.id_token_email);
    assert.ok(updateBody.auth_json.token.refresh_token);
    assert.equal(/Idempotency-Key|\/claude\/|"proxy_url"|"password"/.test(updateCurl), false);
    await copy(updateCurlBlock.getByRole('button'), updateCurl);
    await changeLanguage(initialLanguage === 'en-US' ? 'zh-CN' : 'en-US');
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(updateTitle());
    assert.equal(new URL(page.url()).hash, `${updateTopic}/example`);
    await expect(activePanel().locator('pre').filter({ hasText: 'curl --' })).toHaveText(updateCurl);
    await changeLanguage(initialLanguage);
    await docs.getByRole('tab', { name: labels[currentLanguage].response, exact: true }).click();
    const updateResponse = JSON.parse(await activePanel().locator('pre').filter({ hasText: '"updated"' }).innerText());
    assert.deepEqual(updateResponse, { success: true, data: { updated: true } });
    await expect(activePanel()).toContainText('agy_account_auth_json_audits');
    await expect(activePanel()).toContainText('X-Request-ID');
    await expect(activePanel()).not.toContainText('X-Auth-JSON-Audit-ID');
    await expect(activePanel().locator('a[href="#/docs/agy-account-lookup"]')).toBeVisible();
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-update-response.png`), fullPage: true });
    await docs.getByRole('tab', { name: labels[currentLanguage].errors, exact: true }).click();
    for (const code of ['AUTH_JSON_EMAIL_MISMATCH', 'AUTH_JSON_NOT_EDITABLE', 'AUTH_JSON_UPDATE_UNCONFIRMED', 'SYNC_RUNNING']) await expect(activePanel()).toContainText(code);
    for (const section of ['parameters', 'example', 'response', 'errors']) {
      const hash = section === 'parameters' ? updateTopic : `${updateTopic}/${section}`;
      await page.goto(`${origin}/tk-register/${hash}`);
      await page.reload();
      await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(updateTitle());
      await expect(docs.getByRole('tab', { name: labels[currentLanguage][section], exact: true })).toHaveAttribute('aria-selected', 'true');
      assert.equal(new URL(page.url()).hash, hash);
    }

    // Partial account edits document the queued workflow without issuing writes.
    const editTopic = '#/docs/edit-agy-account';
    const editTitle = () => currentLanguage === 'zh-CN' ? '编辑 AGY 账号' : 'Edit AGY account';
    await page.goto(`${origin}/tk-register/#/docs`);
    const editEntry = docs.locator(`.api-docs-api-row[href="${editTopic}"]`);
    await expect(editEntry.locator('.api-docs-api-title')).toHaveText(editTitle());
    await expect(editEntry.locator('code')).toHaveText(`${agyPath}/edit`);
    await editEntry.click();
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(editTitle());
    await expect(docs.locator('.api-docs-meta')).toContainText('agy:accounts:edit');
    assert.deepEqual(await activePanel().locator('section').first().locator('tbody th code').allTextContents(), ['username', 'account', 'plan', 'register_time', 'plan_start_time', 'plan_end_time', 'remark', 'auth_json', 'proxy_url']);
    await expectFits();
    await docs.getByRole('tab', { name: labels[currentLanguage].example, exact: true }).click();
    const editCurlBlock = activePanel().locator('.api-docs-code-frame').filter({ has: page.locator('pre', { hasText: 'curl --' }) }).first();
    const editCurl = await editCurlBlock.locator('pre').innerText();
    assert.ok(editCurl.includes(`${origin}/tk-register/api/v1${agyPath}/edit`));
    const editBody = JSON.parse(editCurl.match(/<<'JSON'\s*\n([\s\S]+)\nJSON\s*$/)[1]);
    assert.deepEqual(Object.keys(editBody), ['username', 'account', 'plan', 'remark']);
    await copy(editCurlBlock.getByRole('button'), editCurl);
    await changeLanguage(initialLanguage === 'en-US' ? 'zh-CN' : 'en-US');
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(editTitle());
    await changeLanguage(initialLanguage);
    await docs.getByRole('tab', { name: labels[currentLanguage].response, exact: true }).click();
    const editResponse = JSON.parse(await activePanel().locator('pre').filter({ hasText: '"updated"' }).innerText());
    assert.equal(editResponse.data.refresh_status, 'queued');
    assert.ok(editResponse.data.audit_id && editResponse.data.sync_job_id);
    assert.equal(editResponse.data.local_saved, true);
    assert.equal(editResponse.data.account, null);
    await expect(activePanel()).toContainText('unconfirmed');
    await expectFits();
    await page.screenshot({ path: resolve(output, `${initialLanguage}-${width}-edit-response.png`), fullPage: true });
    await docs.getByRole('tab', { name: labels[currentLanguage].errors, exact: true }).click();
    for (const code of ['ACCOUNT_EDIT_NO_CHANGES', 'ACCOUNT_EDIT_UNCONFIRMED', 'ACCOUNT_CHANGED', 'SYNC_RUNNING']) await expect(activePanel()).toContainText(code);
    for (const section of ['parameters', 'example', 'response', 'errors']) {
      const hash = section === 'parameters' ? editTopic : `${editTopic}/${section}`;
      await page.goto(`${origin}/tk-register/${hash}`);
      await page.reload();
      await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(editTitle());
      await expect(docs.getByRole('tab', { name: labels[currentLanguage][section], exact: true })).toHaveAttribute('aria-selected', 'true');
      assert.equal(new URL(page.url()).hash, hash);
    }

    // Daily usage has a distinct AGY endpoint and independently configurable model costs.
    const dailyTopic = '#/docs/agy-daily-usage';
    const dailyTitle = currentLanguage === 'zh-CN' ? '查询 AGY 每日用量' : 'Read AGY daily usage';
    await page.goto(`${origin}/tk-register/#/docs`);
    const dailyEntry = docs.locator(`.api-docs-api-row[href="${dailyTopic}"]`);
    await expect(dailyEntry.locator('.api-docs-api-title')).toHaveText(dailyTitle);
    await dailyEntry.click();
    await expect(docs.locator('.api-docs-meta')).toContainText('accounts:read');
    await expect(activePanel()).toContainText('03:30');
    assert.deepEqual(await activePanel().locator('tbody th code').allTextContents(), ['username', 'accounts', 'date']);
    await docs.getByRole('tab', { name: labels[currentLanguage].example, exact: true }).click();
    const dailyCurl = await activePanel().locator('pre').filter({ hasText: 'curl --' }).innerText();
    assert.ok(dailyCurl.includes(`${origin}/tk-register/api/v1${agyPath}/daily-usage`));
    const dailyBody = JSON.parse(dailyCurl.match(/<<'JSON'\s*\n([\s\S]+)\nJSON\s*$/)[1]);
    assert.deepEqual(Object.keys(dailyBody), ['username', 'accounts', 'date']);
    await docs.getByRole('tab', { name: labels[currentLanguage].response, exact: true }).click();
    const dailyExamples = activePanel().locator('pre').filter({ hasText: '"model_costs_enabled"' });
    await expect(dailyExamples).toHaveCount(2);
    const dailyResponse = JSON.parse(await dailyExamples.nth(0).innerText());
    assert.equal(dailyResponse.data.model_costs_enabled, false);
    assert.equal('models' in dailyResponse.data.accounts[0], false);
    assert.equal('model_totals' in dailyResponse.data, false);
    const enabledDailyResponse = JSON.parse(await dailyExamples.nth(1).innerText());
    assert.equal(enabledDailyResponse.data.model_costs_enabled, true);
    assert.deepEqual(enabledDailyResponse.data.summary, dailyResponse.data.summary);
    await expect(activePanel()).toContainText('agy_api_user_overview_model_costs_enabled');
    assert.equal(dailyResponse.data.accounts[1].cost_usd, '0.00');
    assert.equal(dailyResponse.data.accounts[2].cost_usd, null);
    assert.deepEqual(enabledDailyResponse.data.accounts[1].models, []);
    await expectFits();
    await page.reload();
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(dailyTitle);
    assert.equal(new URL(page.url()).hash, `${dailyTopic}/response`);
    await docs.getByRole('tab', { name: labels[currentLanguage].errors, exact: true }).click();
    await expect(activePanel()).toContainText('INVALID_DATE');
    await expect(activePanel()).toContainText('REQUEST_TIMEOUT');

    // The original Claude page and its request example keep their original contract.
    await docs.locator('.api-docs-topic-nav a[href="#/docs/submit-account"]').click();
    await expect(docs.locator('.api-docs-detail-heading h2')).toHaveText(labels[currentLanguage].claude);
    await expect(docs.getByRole('tab', { name: labels[currentLanguage].parameters, exact: true })).toHaveAttribute('aria-selected', 'true');
    await expect(docs.locator('.api-docs-meta')).toContainText('claude:submit');
    const claudeFields = await activePanel().locator('tbody th code').allTextContents();
    assert.ok(claudeFields.includes('password')); assert.ok(claudeFields.includes('register_time'));
    await docs.getByRole('tab', { name: labels[currentLanguage].example, exact: true }).click();
    const claudeCurl = await activePanel().locator('pre').filter({ hasText: 'curl --' }).innerText();
    assert.ok(claudeCurl.includes(`${origin}/tk-register/api/v1${claudePath}`));
    assert.ok(claudeCurl.includes('"password"')); assert.ok(claudeCurl.includes('"register_time"'));
    assert.equal(claudeCurl.includes('/agy/accounts'), false);
    await docs.locator('.api-docs-topic-nav a[href="#/docs/account-lookup"]').click();
    await expect(docs.locator('.api-docs-endpoint > code')).toHaveText(`${claudePath}/lookup`);
    await docs.getByRole('tab', { name: labels[currentLanguage].response, exact: true }).click();
    const claudeLookup = JSON.parse(await activePanel().locator('pre').filter({ hasText: '"snapshot"' }).first().innerText());
    assert.ok(claudeLookup.data.plan.startsWith('claude/'));
    assert.equal(claudeLookup.data.remote_id, '300001');
    assert.equal(calls.some(call => call.method !== 'GET'), false, 'Reading and copying API docs must not submit accounts or start synchronization');
    assert.deepEqual(unexpected, []); assert.deepEqual(errors, []);
    console.log(`AGY API docs passed: ${initialLanguage}, ${width}px, index/tabs/deep links/back/copy/dynamic origin/Claude regression`);
    await context.close();
  }
} finally { await browser?.close(); await new Promise(done => server.close(done)); }
