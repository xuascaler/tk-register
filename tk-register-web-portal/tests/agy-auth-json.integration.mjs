import assert from 'node:assert/strict';
import { mkdir, writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Real TK handlers and store with synthetic loopback Google/supplier clients.
// Start TestAGYAuthJSONBrowserFixture before running this integration test.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const origin = process.env.AGY_AUTH_BROWSER_ORIGIN || 'http://127.0.0.1:5102';
const output = resolve(project, 'test-results/agy-auth-json');
await mkdir(output, { recursive: true });
async function state() { const response = await fetch(`${origin}/__test/state`); assert(response.ok); return (await response.json()).data; }
async function authJSON(account) {
  const response = await fetch(`${origin}/__test/auth-json?account=${encodeURIComponent(account)}`);
  // Keep the exact extension integer from the fixture, even in the test input.
  const value = JSON.stringify((await response.json()).data, null, 2);
  return value.replace('9007199254740992', '9007199254740993');
}
const baseline = await state(), accounts = new Map(baseline.accounts.map(item => [item.account, item.id]));
const results = [], calls = [], unexpected = [], errors = [];
let browser, activePage;
const labels = zh => ({ update: zh ? '更新 Auth JSON' : 'Update Auth JSON', upload: zh ? '上传 Auth JSON' : 'Upload Auth JSON', authorize: zh ? '授权并更新' : 'Authorize & update', raw: zh ? '新的 Auth JSON' : 'New Auth JSON', back: zh ? '返回账号' : 'Back to account', success: zh ? 'Auth JSON 已更新' : 'Auth JSON updated' });
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  async function open(role, account, width = 1280, zh = false) {
    const context = await browser.newContext({ viewport: { width, height: 1000 }, locale: zh ? 'zh-CN' : 'en-US' });
    const page = activePage = await context.newPage();
    await page.clock.install();
    await page.addInitScript(language => localStorage.setItem('tk-register.language', language), zh ? 'zh-CN' : 'en-US');
    page.on('pageerror', error => errors.push(error.message));
    page.on('dialog', dialog => dialog.accept());
    await page.route('**/*', async route => {
      const req = route.request(), url = new URL(req.url());
      if (url.origin !== origin) { unexpected.push(`external ${url.origin}`); return route.abort(); }
      if (url.pathname.startsWith('/tk-register/api/')) {
        calls.push({ method: req.method(), path: url.pathname, body: req.method() === 'POST' ? req.postDataJSON() : undefined, bearer: !!req.headers().authorization });
      }
      return route.continue();
    });
    await page.goto(`${origin}/__test/${role}`);
    const prefix = role === 'admin' ? 'account-pool/accounts' : 'accounts';
    const suffix = role === 'admin' ? '/usage' : '';
    await page.goto(`${origin}/tk-register/#/${prefix}/${accounts.get(account)}${suffix}?organization=agy`);
    await expect(page.getByRole('heading', { name: account, exact: true })).toBeVisible();
    const text = labels(zh);
    const edit = async () => {
      await page.getByRole('button', { name: text.update, exact: true }).click();
      const dialog = page.locator('.agy-auth-json-dialog');
      await expect(dialog).toBeVisible();
      await expect(dialog.getByRole('tab', { name: text.authorize, exact: true })).toHaveAttribute('aria-selected', 'true');
      return dialog;
    };
    const screenshot = async name => {
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 2), 'Page fits viewport');
      const dialog = page.locator('.agy-auth-json-dialog');
      if (await dialog.count()) assert(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth + 2), 'Dialog fits viewport');
      await page.screenshot({ path: resolve(output, name), fullPage: true });
    };
    return { context, page, edit, text, screenshot };
  }
  async function startFlow(dialog) {
    await dialog.getByRole('button', { name: 'Generate authorization link', exact: true }).click();
    const link = dialog.getByRole('link', { name: 'Open Google authorization', exact: true });
    await expect(link).toBeVisible();
    const url = new URL(await link.getAttribute('href'));
    assert.equal(url.origin, 'https://accounts.google.com');
    assert(url.searchParams.get('state'));
    return url;
  }
  async function callback(dialog, url, email) {
    await dialog.getByRole('textbox', { name: 'Complete callback URL', exact: true }).fill(`http://localhost:8085/callback?code=${encodeURIComponent(email)}&state=${encodeURIComponent(url.searchParams.get('state'))}`);
    await dialog.getByRole('button', { name: 'Verify Google authorization', exact: true }).click();
  }
  async function finish(test, dialog, mode) {
    const name = test.text.update;
    const writes = (await state()).writes;
    const getCount = calls.filter(call => call.method === 'GET').length;
    await dialog.getByRole('button', { name, exact: true }).click();
    await expect(dialog.getByRole('button', { name: test.text.back, exact: true })).toBeVisible();
    await expect(dialog.getByRole('heading', { name: test.text.success, exact: true })).toBeVisible();
    await expect(dialog.getByText(test.text.back, { exact: true })).toBeVisible();
    const latest = await state();
    assert.equal(latest.writes, writes + 1);
    const audit = latest.updates.at(-1);
    assert.equal(audit.source, 'web'); assert.equal(audit.credential_source, mode === 'rt' ? 'refresh_token' : mode); assert.equal(audit.operation, 'update');
    assert.equal(audit.status, 'updated'); assert.equal(audit.encrypted, true);
    await test.screenshot(`${mode}-${test.text.update.startsWith('更新') ? 'zh-mobile' : 'en-desktop'}-success.png`);
    await dialog.getByRole('button', { name: test.text.back, exact: true }).click();
    await expect(dialog).toHaveCount(0);
    await test.page.clock.fastForward(125_000);
    await test.page.waitForLoadState('networkidle');
    assert.equal(calls.filter(call => call.method === 'GET').length, getCount, 'Successful credential update and closing the modal never refresh or poll account data');
    await expect(test.page.locator('.usage-detail-title .usage-status')).toHaveText(test.text.update.startsWith('更新') ? '登录失败' : 'Login failed');
    return audit;
  }

  // Owner: raw JSON is checked locally and posted without lossy serialization.
  {
    const test = await open('owner', 'upload@example.com');
    const dialog = await test.edit();
    await expect(dialog.getByRole('button', { name: 'Generate authorization link', exact: true })).toBeEnabled();
    await test.screenshot('authorize-en-desktop.png');
    await dialog.getByRole('tab', { name: test.text.upload, exact: true }).click();
    const raw = dialog.getByRole('textbox', { name: test.text.raw });
    await raw.fill(await authJSON('wrong@example.com'));
    await dialog.getByRole('button', { name: test.text.update, exact: true }).click();
    await expect(dialog.getByText('The Auth JSON email must match the account being updated.', { exact: true })).toBeVisible();
    assert.equal((await state()).writes, baseline.writes);
    await raw.fill(await authJSON('upload@example.com'));
    await test.screenshot('upload-en-desktop.png');
    const audit = await finish(test, dialog, 'json');
    assert.equal(audit.owner_id, audit.actor_id);
    const request = calls.find(call => call.method === 'POST' && call.path.endsWith(`/${accounts.get('upload@example.com')}/auth-json`));
    assert.deepEqual(Object.keys(request.body), ['auth_json']);
    assert.equal(typeof request.body.auth_json, 'string'); assert(request.body.auth_json.includes('9007199254740993'));
    await test.context.close();
    results.push({ scenario: 'owner upload validation and encrypted audit', passed: true });
  }

  // Owner OAuth: test optional proxy, restore reference only, explicit final save.
  {
    const test = await open('owner', 'authorize@example.com');
    let dialog = await test.edit();
    await dialog.getByLabel('Proxy URL (optional)', { exact: true }).fill('http://proxy.example.com:8080');
    await dialog.getByRole('button', { name: 'Test connection', exact: true }).click();
    await expect(dialog.getByText('Connected · Exit IP 8.8.8.8', { exact: true })).toBeVisible();
    const url = await startFlow(dialog);
    const stored = await test.page.evaluate(() => Object.entries(sessionStorage).filter(([key]) => key.startsWith('tk-register:agy-auth-json-flow:')));
    assert.equal(stored.length, 1); assert.deepEqual(Object.keys(JSON.parse(stored[0][1])).sort(), ['expires_at', 'flow_id']);
    assert(!stored[0][1].includes('proxy'));
    await test.page.reload();
    dialog = await test.edit();
    await expect(dialog.getByRole('link', { name: 'Open Google authorization', exact: true })).toBeVisible();
    await callback(dialog, url, 'authorize@example.com');
    await expect(dialog.getByText('Google authorization verified', { exact: true })).toBeVisible();
    assert.equal((await state()).writes, baseline.writes + 1, 'Exchanging never updates the supplier automatically');
    await test.screenshot('verified-en-desktop.png');
    await finish(test, dialog, 'oauth');
    const request = calls.find(call => call.method === 'POST' && call.path.endsWith(`/${accounts.get('authorize@example.com')}/auth-json`));
    assert.deepEqual(Object.keys(request.body), ['flow_id']);
    assert.equal(await test.page.evaluate(() => Object.keys(sessionStorage).filter(key => key.startsWith('tk-register:agy-auth-json-flow:')).length), 0);
    await test.context.close();
    results.push({ scenario: 'Google authorization, reference restore, explicit update', passed: true });
  }

  // Administrator: mobile Chinese layout and JSON file upload with actor retained.
  {
    const test = await open('admin', 'admin-target@example.com', 393, true);
    const dialog = await test.edit();
    await test.screenshot('authorize-zh-mobile.png');
    await dialog.getByRole('tab', { name: test.text.upload, exact: true }).click();
    await dialog.getByLabel('上传 Auth JSON 文件', { exact: true }).setInputFiles({ name: 'synthetic-agy.json', mimeType: 'application/json', buffer: Buffer.from(await authJSON('admin-target@example.com')) });
    await expect(dialog.getByRole('textbox', { name: test.text.raw })).toHaveValue(/admin-target@example.com/);
    await test.screenshot('upload-zh-mobile.png');
    const audit = await finish(test, dialog, 'json');
    assert.notEqual(audit.owner_id, audit.actor_id);
    await test.context.close();
    results.push({ scenario: 'admin mobile Chinese file update', passed: true });
  }

  // RT: one click obtains credentials and updates the current account. No flow is stored.
  {
    const test = await open('owner', 'rt-proxy@example.com');
    let dialog = await test.edit();
    await dialog.getByRole('tab', { name: 'Update with RT', exact: true }).click();
    await expect(dialog.getByLabel('Account’s saved proxy', { exact: true })).toHaveValue(/8\.8\.8\.8:8080/);
    const masked = await dialog.getByLabel('Account’s saved proxy', { exact: true }).inputValue();
    assert(!masked.includes('proxy-password'));
    await dialog.getByRole('button', { name: 'Test connection', exact: true }).click();
    await expect(dialog.getByText('Connected · Exit IP 8.8.8.8', { exact: true })).toBeVisible();
    const token = dialog.getByLabel('Refresh Token', { exact: true });
    await token.fill('rt:wrong-email@example.com');
    const writes = (await state()).writes;
    await dialog.getByRole('button', { name: test.text.update, exact: true }).click();
    await expect(dialog.getByRole('alert')).toContainText('email must match');
    assert.equal((await state()).writes, writes, 'A different Google account cannot update the target');
    await token.fill('rt:rt-proxy@example.com');
    await expect(token).toHaveAttribute('type', 'password');
    await dialog.getByRole('button', { name: 'Show refresh token', exact: true }).click();
    await expect(token).toHaveAttribute('type', 'text');
    await dialog.getByRole('button', { name: 'Hide refresh token', exact: true }).click();
    await test.screenshot('rt-saved-proxy-en-desktop.png');
    await finish(test, dialog, 'rt');
    const sent = calls.filter(call => call.method === 'POST' && call.path.endsWith(`/${accounts.get('rt-proxy@example.com')}/auth-json/rt`)).at(-1);
    assert.deepEqual(sent.body, { refresh_token: 'rt:rt-proxy@example.com', proxy_mode: 'saved' });
    let latest = await state();
    assert.deepEqual(latest.rt_requests.at(-1), { account: 'rt-proxy@example.com', has_proxy: true, proxy_host: '8.8.8.8:8080' });
    const storage = await test.page.evaluate(() => JSON.stringify({ local: { ...localStorage }, session: { ...sessionStorage } }));
    assert(!storage.includes('rt:rt-proxy@example.com') && !storage.includes('proxy-password'));
    dialog = await test.edit();
    await dialog.getByRole('tab', { name: 'Update with RT', exact: true }).click();
    await expect(dialog.getByLabel('Refresh Token', { exact: true })).toHaveValue('');
    await expect(dialog.getByLabel('Account’s saved proxy', { exact: true })).toHaveValue(masked);
    await dialog.getByRole('button', { name: 'Direct connection', exact: true }).click();
    await dialog.getByLabel('Refresh Token', { exact: true }).fill('rt:rt-proxy@example.com');
    await finish(test, dialog, 'rt');
    latest = await state();
    assert.deepEqual(latest.rt_requests.at(-1), { account: 'rt-proxy@example.com', has_proxy: false, proxy_host: '' });
    const direct = calls.filter(call => call.method === 'POST' && call.path.endsWith(`/${accounts.get('rt-proxy@example.com')}/auth-json/rt`)).at(-1);
    assert.deepEqual(direct.body, { refresh_token: 'rt:rt-proxy@example.com', proxy_mode: 'direct' });
    dialog = await test.edit();
    await dialog.getByRole('tab', { name: 'Update with RT', exact: true }).click();
    await expect(dialog.getByLabel('Account’s saved proxy', { exact: true })).toHaveValue(masked);
    await test.context.close();
    results.push({ scenario: 'RT matching identity, saved proxy, direct override, one-click update and clean reopening', passed: true });
  }

  {
    const test = await open('owner', 'rt@example.com', 393, true);
    const dialog = await test.edit();
    await dialog.getByRole('tab', { name: '通过 RT 更新', exact: true }).click();
    await expect(dialog.getByText('此账号原来使用直连。', { exact: true })).toBeVisible();
    await dialog.getByRole('button', { name: '临时代理', exact: true }).click();
    await dialog.getByLabel('临时代理 URL', { exact: true }).fill('http://temporary-user:temporary-password@1.1.1.1:8888');
    await dialog.getByRole('button', { name: '测试连接', exact: true }).click();
    await expect(dialog.getByText('已连接 · 出口 IP 8.8.8.8', { exact: true })).toBeVisible();
    await dialog.getByLabel('刷新令牌', { exact: true }).fill('invalid-rt');
    const writes = (await state()).writes;
    await dialog.getByRole('button', { name: test.text.update, exact: true }).click();
    await expect(dialog.getByRole('alert')).toBeVisible();
    assert.equal((await state()).writes, writes, 'Google rejection does not write credentials');
    await dialog.getByLabel('刷新令牌', { exact: true }).fill('rt:rt@example.com');
    await test.screenshot('rt-custom-proxy-zh-mobile.png');
    await finish(test, dialog, 'rt');
    const latest = await state();
    assert.deepEqual(latest.rt_requests.at(-1), { account: 'rt@example.com', has_proxy: true, proxy_host: '1.1.1.1:8888' });
    const sent = calls.filter(call => call.method === 'POST' && call.path.endsWith(`/${accounts.get('rt@example.com')}/auth-json/rt`)).at(-1);
    assert.deepEqual(sent.body, { refresh_token: 'rt:rt@example.com', proxy_mode: 'custom', proxy_url: 'http://temporary-user:temporary-password@1.1.1.1:8888' });
    const reopened = await test.edit();
    await reopened.getByRole('tab', { name: '通过 RT 更新', exact: true }).click();
    await expect(reopened.getByText('此账号原来使用直连。', { exact: true })).toBeVisible();
    await expect(reopened.getByLabel('刷新令牌', { exact: true })).toHaveValue('');
    await test.context.close();
    results.push({ scenario: 'RT Chinese mobile, temporary proxy, failed exchange, original direct connection preserved', passed: true });
  }

  {
    const test = await open('owner', 'locked@example.com');
    const dialog = await test.edit();
    await expect(dialog.getByText('The supplier has locked this account. Auth JSON cannot be updated.', { exact: true })).toBeVisible();
    await expect(dialog.getByRole('button', { name: test.text.update, exact: true })).toBeDisabled();
    await test.context.close();
    const pending = await open('owner', 'pending@example.com');
    await expect(pending.page.getByRole('button', { name: pending.text.update, exact: true })).toBeDisabled();
    await pending.context.close();
    const member = await open('member', 'upload@example.com');
    await expect(member.page.locator('.agy-authentication')).toHaveCount(0);
    await member.context.close();
    results.push({ scenario: 'locked, unaccepted, and read-only member protection', passed: true });
  }

  {
    const test = await open('owner', 'mismatch@example.com');
    const dialog = await test.edit();
    const url = await startFlow(dialog);
    await callback(dialog, url, 'wrong-email@example.com');
    await expect(dialog.locator('[role="alert"]')).toContainText('email');
    await expect(dialog.getByRole('button', { name: test.text.update, exact: true })).toBeDisabled();
    await expect(dialog.getByRole('button', { name: 'Start a new authorization', exact: true })).toBeEnabled();
    await test.context.close();
    results.push({ scenario: 'Google account mismatch cannot update', passed: true });
  }

  {
    const test = await open('owner', 'unknown@example.com');
    const dialog = await test.edit();
    await dialog.getByRole('tab', { name: test.text.upload, exact: true }).click();
    await dialog.getByRole('textbox', { name: test.text.raw }).fill(await authJSON('unknown@example.com'));
    const writes = (await state()).writes;
    await dialog.getByRole('button', { name: test.text.update, exact: true }).click();
    await expect(dialog.getByRole('button', { name: 'Close dialog', exact: true })).toBeDisabled();
    await expect(dialog.getByRole('button', { name: 'Updating…', exact: true })).toBeDisabled();
    await test.page.keyboard.press('Escape');
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText('The update result could not be confirmed. Do not submit it again. Check the account before continuing.', { exact: true })).toBeVisible();
    await expect(dialog.getByRole('button', { name: test.text.update, exact: true })).toBeDisabled();
    await expect(dialog.getByRole('tab', { name: test.text.authorize, exact: true })).toBeDisabled();
    assert.equal((await state()).writes, writes + 1);
    await test.screenshot('unknown-result-en-desktop.png');
    await test.context.close();
    results.push({ scenario: 'busy blocks dismissal and unconfirmed update prevents retry', passed: true });
  }

  const final = await state();
  assert.equal(final.writes, baseline.writes + 7);
  assert.equal(final.flow_exchanges, baseline.flow_exchanges + 2);
  for (const key of ['submissions', 'snapshots', 'proxy_audits', 'collections']) assert.equal(final[key], baseline[key], `${key} remains unchanged`);
  assert.equal(final.sync_jobs, baseline.sync_jobs + 6, 'Every confirmed credential update persists one synchronization task');
  assert(!calls.some(call => /\/sync$|\/submissions(?:\/|$)/.test(call.path) && call.method === 'POST'));
  assert(!calls.some(call => call.bearer), 'Web editor uses session/CSRF, not an API token');
  assert.deepEqual(unexpected, []); assert.deepEqual(errors, []);
  console.log(JSON.stringify({ passed: true, scenarios: results.length, writes: final.writes - baseline.writes, output }));
} catch (error) {
  results.push({ passed: false, error: error.stack });
  if (activePage && !activePage.isClosed()) await activePage.screenshot({ path: resolve(output, 'failure.png'), fullPage: true }).catch(() => {});
  throw error;
} finally {
  await writeFile(resolve(output, 'results.json'), JSON.stringify(results, null, 2));
  await browser?.close();
}
