import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';
import { extname, resolve, sep } from 'node:path';
import { chromium, expect } from '@playwright/test';

const dist = resolve('dist');
const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const server = createServer(async (req, res) => {
  try {
    const pathname = new URL(req.url, 'http://localhost').pathname;
    const path = resolve(dist, pathname === '/tk-register/' ? 'index.html' : pathname.replace(/^\/tk-register\//, ''));
    if (!pathname.startsWith('/tk-register/') || !path.startsWith(dist + sep) || pathname.includes('/api/')) return res.writeHead(404).end();
    res.writeHead(200, { 'Content-Type': mime[extname(path)] || 'application/octet-stream' });res.end(await readFile(path));
  } catch { res.writeHead(404).end(); }
});
await new Promise((resolve, reject) => { server.once('error', reject);server.listen(0, '127.0.0.1', resolve); });
const origin = `http://127.0.0.1:${server.address().port}`;
let browser;
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' });
  const page = await browser.newPage({ viewport: { width: 1280, height: 1000 }, locale: 'en-US' });
  const errors = [], unexpected = [], calls = [];
  page.on('pageerror', error => errors.push(error.message));
  const webKey = 'agy_user_overview_model_costs_enabled', apiKey = 'agy_api_user_overview_model_costs_enabled';
  let values = { user_overview_model_costs_enabled: 'false', api_user_overview_model_costs_enabled: 'true', model_usage_source: 'raw', [webKey]: 'false', [apiKey]: 'false' };
  let state = 'full';
  const settings = () => Object.entries(values).map(([key, value]) => ({ key, value, category: 'overview', type: key === 'model_usage_source' ? 'string' : 'boolean', description: key === webKey ? 'Show AGY model costs and model-level usage on personal account pages. Management views always retain model details.' : key === apiKey ? 'Include per-model costs in the AGY Daily usage API. Disabled by default; account totals remain available. This API switch is independent of AGY website model details and Claude settings.' : '', ...(key === 'model_usage_source' ? { options: ['raw', 'modified'] } : {}) }));
  const sources = [{ id: 'myself', label: 'myself' }, { id: '2', label: 'member-b@example.test' }];
  const adminSources = [...sources, { id: '3', label: 'member-c@example.test' }];
  const end = new Date(Date.parse(new Date(Date.now() + 8 * 3600000).toISOString().slice(0, 10)) - 86400000).toISOString().slice(0, 10);
  const start = new Date(Date.parse(end) - 29 * 86400000).toISOString().slice(0, 10);
  function overview(query, admin) {
    const enabled = admin || values[webKey] === 'true';
    const period = query.get('period'), count = { day: 1, week: 7, month: 30, all_time: 30 }[period];
    const singleDate = query.get('date');
    const a = count ? new Date(Date.parse(end) - (count - 1) * 86400000).toISOString().slice(0, 10) : singleDate || query.get('start_date');
    const b = count ? end : singleDate || query.get('end_date');
    const available = state !== 'missing' && state !== 'refreshing';
    const selected = (admin ? adminSources : sources).filter(s => query.get('sources') === 'all' || query.get('sources')?.split(',').includes(s.id));
    const days = [], rows = [], daily_totals = [];
    if (available) for (let at = Date.parse(a);at <= Date.parse(b);at += 86400000) {
      const date = new Date(at).toISOString().slice(0, 10), zero = state === 'zero';
      if (state === 'uncollected') {
        days.push({ date, status: 'missing', collected: 0, expected: selected.length });
        continue;
      }
      const input = zero ? '0' : '9007199254740993';
      days.push({ date, status: 'complete', collected: selected.length, expected: selected.length });
      daily_totals.push({ date, input_tokens: input, output_tokens: zero ? '0' : '100', cache_read_tokens: '0', cache_write_tokens: '0', cost_cny: zero ? '0' : '72', cost_usd: zero ? 0 : 10 });
      if (!zero) rows.push({ ...daily_totals.at(-1), model: 'gemini-example' });
    }
    const total = daily_totals.length ? daily_totals.reduce((n, d) => n + d.cost_usd, 0) : null;
    const sourceCost = total === null ? null : total / Math.max(1, selected.length);
    return {
      summary_available: available, summary_refreshing: state === 'refreshing', summary_generated_at: `${end}T20:00:00Z`,
      summary_period: singleDate ? 'date' : period, model_costs_enabled: enabled, start_date: a, end_date: b, earliest_date: start,
      timezone: 'Asia/Shanghai', collection_time: '03:30', exchange_rate_cny_per_usd: 7.2, latest_account_data: `${end}T19:00:00Z`,
      total_cost_usd: total, total_cost_days: daily_totals.length,
      daily_costs: days.map(day => ({ ...day, cost_usd: day.collected ? state === 'zero' ? 0 : 10 : null })),
      sources: available ? selected.map(s => {
        const count = s.id === 'myself' ? 10 : s.id === '2' ? admin ? 5 : 8 : 3;
        return { ...s, total: count, statuses: { active: count }, cost_usd: sourceCost, cost_known: Number(total !== null), collected_days: daily_totals.length };
      }) : [],
      days, daily_totals,
      ...(enabled ? { rows, model_costs: rows.length ? selected.map(s => ({ source_id: s.id, model: 'gemini-example', cost_cny: '72', cost_usd: sourceCost })) : [] } : {}),
    };
  }
  await page.route('**/*', async route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin !== origin) return route.abort();
    if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
    const path = url.pathname.slice('/tk-register/api'.length);calls.push({ path, query: url.searchParams, method: req.method() });
    const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
    if (path === '/auth/status') return ok({ registration_enabled: false, password_login_enabled: true, email_code_login_enabled: true });
    if (path === '/auth/me') return ok({ user: { id: 1, email: 'owner@example.test', role: 'admin', is_super_admin: true, status: 'active' }, csrf_token: 'fake' });
    if (path === '/members/sources') return ok({ sources });
    if (path === '/admin/agy/accounts/overview/sources') return ok({ sources: adminSources });
    if (path === '/agy/accounts/overview' || path === '/admin/agy/accounts/overview') return ok(overview(url.searchParams, path.startsWith('/admin/')));
    if (path === '/agy/accounts' || path === '/admin/agy/accounts') return ok({ items: [], total: 0, page: 1, page_size: 20 });
    if (path === '/admin/settings') { if (req.method() === 'PUT') values = { ...values, ...req.postDataJSON().settings };return ok({ settings: settings() }); }
    unexpected.push(path);return route.fulfill({ status: 500, body: 'Unexpected mock' });
  });
  const open = async hash => { await page.goto(`${origin}/tk-register/${hash}`); };
  const loaded = () => page.locator('.agy-accounts-overview .overview-summary').waitFor();
  const personalCalls = () => calls.filter(c => c.path === '/agy/accounts/overview');
  const dateTrigger = page.getByRole('button', { name: /^Usage date range:/ });
  const dialog = page.getByRole('dialog', { name: 'Usage dates', exact: true });
  const dayField = dialog.getByLabel('Specific date', { exact: true });
  const applyDate = async (date, sources = 'all') => {
    await dateTrigger.click();
    await dayField.fill(date);
    await dialog.getByRole('button', { name: 'Apply' }).click();
    await expect(dateTrigger).toHaveText(date);
    await loaded();
    assert.deepEqual(Object.fromEntries(personalCalls().at(-1).query), { date, sources });
    await expect(page.locator('.overview-usage .overview-section-heading p')).toHaveText(`${date} · Asia/Shanghai`);
  };
  await open('#/accounts?organization=agy');await loaded();
  await expect(page.locator('.overview-stat-value').first()).toHaveText('18');
  await expect(page.locator('#daily-model-trigger')).toHaveCount(0);
  assert.equal(calls.filter(c => c.path === '/agy/accounts/overview').at(-1).query.get('period'), 'all_time');
  await expect(page.locator('.overview-usage')).toContainText('03:30');
  await page.getByRole('group', { name: 'Daily chart metric' }).getByRole('button', { name: 'Input tokens', exact: true }).click();
  assert.match(await page.locator('.overview-chart-total strong').innerText(), /270,215,977,642,229,790/);
  const beforeCancel = personalCalls().length;
  await dateTrigger.click();
  await expect(dialog.locator('input[type=date]')).toHaveCount(1);
  await expect(dayField).toHaveValue(end);
  await expect(dayField).toHaveAttribute('max', end);
  await dayField.fill(new Date(Date.parse(end) + 86400000).toISOString().slice(0, 10));
  await expect(dialog.getByRole('button', { name: 'Apply' })).toBeDisabled();
  await dayField.fill(start);
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dateTrigger).toHaveText('All time');
  assert.equal(personalCalls().length, beforeCancel);
  await applyDate(start);
  await expect(page.locator('.overview-chart-total strong')).toHaveText('9,007,199,254,740,993');
  await expect(page.locator('.overview-summary-spent strong')).toHaveText('10.00 $');
  await dateTrigger.click();await expect(dayField).toHaveValue(start);await page.keyboard.press('Escape');
  for (const [label, period] of [['Past day', 'day'], ['Past 7 days', 'week'], ['Past month', 'month'], ['All time', 'all_time']]) {
    await dateTrigger.click();await dialog.getByRole('button', { name: label, exact: true }).click();await loaded();
    assert.deepEqual(Object.fromEntries(personalCalls().at(-1).query), { sources: 'all', period });
  }
  state = 'uncollected';await applyDate(start);
  await expect(page.locator('.overview-summary-spent strong')).toHaveText('—');
  await expect(page.locator('.overview-chart-total strong')).toHaveText('—');
  await expect(page.locator('.overview-stat-value').first()).toHaveText('18');
  await expect(page.getByText(`No bill is available for ${start}.`, { exact: false })).toBeVisible();
  await page.locator('#site-language').click();await page.getByRole('option', { name: '简体中文', exact: true }).click();
  await expect(page.getByText('暂无账单', { exact: false })).toBeVisible();
  await page.locator('#overview-period-trigger').click();await expect(page.getByLabel('指定日期')).toHaveValue(start);
  await page.keyboard.press('Escape');
  await page.locator('#site-language').click();await page.getByRole('option', { name: 'English', exact: true }).click();
  state = 'zero';await applyDate(end);await expect(page.locator('.overview-summary-spent strong')).toHaveText('0.00 $');
  state = 'missing';await applyDate(start);await expect(page.locator('.overview-stat-value').first()).toHaveText('—');
  await expect(page.locator('.overview-chart-placeholder')).toBeVisible();
  state = 'full';
  await open('#/config/overview');await page.locator('#value-' + webKey).waitFor();
  await expect(page.locator('#value-user_overview_model_costs_enabled')).toBeDisabled();
  await expect(page.locator('#value-' + webKey)).toBeEnabled();
  await expect(page.locator('#value-' + apiKey)).toBeEnabled();
  await page.locator('#value-' + webKey).check();await page.getByRole('button', { name: 'Save changes', exact: true }).click();await expect(page.getByText('Changes saved.', { exact: true })).toBeVisible();
  assert.equal(values[webKey], 'true');assert.equal(values[apiKey], 'false');assert.equal(values.user_overview_model_costs_enabled, 'false');assert.equal(values.model_usage_source, 'raw');
  await open('#/accounts?organization=agy');await loaded();await expect(page.locator('#daily-model-trigger')).toBeVisible();
  await applyDate(start);
  const beforeModel = personalCalls().length;
  await page.locator('#daily-model-trigger').click();
  await page.getByRole('checkbox', { name: 'gemini-example' }).uncheck();
  await expect(page.locator('.overview-summary-spent strong')).toHaveText('—');
  await page.getByRole('checkbox', { name: 'gemini-example' }).check();
  await page.getByRole('button', { name: 'Done', exact: true }).click();
  assert.equal(personalCalls().length, beforeModel);
  await page.locator('#overview-source').click();await page.getByRole('checkbox', { name: 'myself', exact: true }).uncheck();await page.getByRole('button', { name: 'Done', exact: true }).click();await expect(page.locator('.overview-stat-value').first()).toHaveText('8');
  assert.deepEqual(Object.fromEntries(personalCalls().at(-1).query), { date: start, sources: '2' });
  for (const width of [390, 320]) {
    await page.setViewportSize({ width, height: 700 });await dateTrigger.click();
    await expect(dayField).toBeVisible();
    assert.ok(await dialog.evaluate(el => {
      const box = el.getBoundingClientRect(), field = el.querySelector('input').getBoundingClientRect();
      return el.scrollWidth <= el.clientWidth && box.left >= 0 && box.right <= innerWidth && field.left >= box.left && field.right <= box.right;
    }), `date input overflow at ${width}`);
    await page.keyboard.press('Escape');
  }
  await applyDate(end, '2');
  await page.setViewportSize({ width: 1280, height: 1000 });
  await dateTrigger.click();await page.getByRole('dialog', { name: 'Usage dates', exact: true }).getByRole('button', { name: 'Past 7 days', exact: true }).click();await expect(page.locator('.overview-daily-chart.is-bar')).toBeVisible();
  await page.getByRole('tab', { name: 'Account list', exact: true }).click();await page.getByRole('heading', { name: 'No accounts yet', exact: true }).waitFor();await page.getByRole('tab', { name: 'Overview', exact: true }).click();await loaded();
  assert.equal(calls.filter(c => c.path === '/agy/accounts/overview').at(-1).query.get('period'), 'all_time');await expect(page.locator('.overview-stat-value').first()).toHaveText('8');
  await open('#/account-pool/accounts?organization=agy');await loaded();
  await expect(page.locator('.overview-stat-value').first()).toHaveText('18');await expect(page.locator('.overview-source-table tbody tr')).toHaveCount(3);
  await dateTrigger.click();await expect(dialog.locator('input[type=date]')).toHaveCount(2);await expect(dayField).toHaveCount(0);
  await dialog.getByLabel('Start date', { exact: true }).fill(start);
  await dialog.getByLabel('End date', { exact: true }).fill(end);
  await dialog.getByRole('button', { name: 'Apply' }).click();await loaded();
  const adminQuery = calls.filter(c => c.path === '/admin/agy/accounts/overview').at(-1).query;
  assert.equal(adminQuery.get('start_date'), start);assert.equal(adminQuery.get('end_date'), end);assert.equal(adminQuery.has('date'), false);
  values[webKey] = 'false';await page.reload();await loaded();await expect(page.locator('#daily-model-trigger')).toBeVisible();
  state = 'zero';await page.reload();await loaded();await expect(page.locator('.overview-summary-spent strong')).toHaveText('0.00 $');
  state = 'missing';await page.reload();await loaded();await expect(page.locator('.overview-stat-value').first()).toHaveText('—');await expect(page.locator('.overview-chart-placeholder')).toBeVisible();
  state = 'refreshing';await page.reload();await loaded();await expect(page.getByText('Overview is updating after a membership change.', { exact: true })).toBeVisible();
  state = 'full';await expect(page.locator('.overview-stat-value').first()).toHaveText('18', { timeout: 12000 });
  for (const width of [1280, 736, 390, 320]) { await page.setViewportSize({ width, height: 1000 });await page.waitForTimeout(100);assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow at ${width}`); }
  assert.deepEqual(unexpected, []);assert.deepEqual(errors, []);
  console.log('AGY overview passed: independent routes/config, recursive vs actual-owner scope, website visibility, aggregate tokens, admin details, range lifecycle, zero/missing, membership polling and mobile layouts.');
} finally { if (browser) await browser.close();await new Promise(resolve => server.close(resolve)); }
