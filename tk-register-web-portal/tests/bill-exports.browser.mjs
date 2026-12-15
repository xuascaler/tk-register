import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdir, readFile } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Exercise built UI with synthetic responses only. No vendor or live TK traffic.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist');
const output = resolve(project, 'test-results/bill-exports');
await mkdir(output, { recursive: true });
const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const server = createServer(async (req, res) => {
  const pathname = new URL(req.url, 'http://localhost').pathname;
  const path = resolve(dist, pathname === '/tk-register/' ? 'index.html' : pathname.replace(/^\/tk-register\//, ''));
  if (!path.startsWith(dist + sep)) return res.writeHead(404).end();
  try { const data = await readFile(path); res.writeHead(200, { 'Content-Type': mime[extname(path)] || 'application/octet-stream' }); res.end(data); }
  catch { res.writeHead(404).end(); }
});
await new Promise((resolveListening, reject) => { server.once('error', reject); server.listen(0, '127.0.0.1', resolveListening); });
const origin = `http://127.0.0.1:${server.address().port}`;
let browser;
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.CHROME_PATH || (process.platform === 'darwin' ? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' : undefined) });
  const page = await browser.newPage({ viewport: { width: 1440, height: 1000 }, hasTouch: true });
  const unexpected = [], errors = [], requests = [], exportPaths = [];
  const jobs = { claude: new Map(), agy: new Map() };
  let failAllUsers = false, allUsersGate = null;
  page.on('pageerror', error => errors.push(error.message));
  const admin = { id: 1, email: 'admin@example.test', role: 'admin', status: 'active', created_at: '2026-11-19T00:00:00Z' };
  const owner = { id: '2', email: 'team@example.test' };
  const member = { id: '3', email: 'member@example.test' };
  const nested = { id: '4', email: 'nested@example.test' };
  const other = { id: '5', email: 'other@example.test' };
  const bulk = Array.from({ length: 128 }, (_, index) => ({ id: String(100 + index), email: `bulk${String(index + 1).padStart(3, '0')}@example.test` }));
  const catalog = [owner, member, nested, other, ...bulk];
  const account = (user, email, id) => ({ username: user.email, account: email, platform_account_id: id, latest_submitted_at: '2026-11-15T00:00:00Z', plan: 'claude/cc-max-20x', row_count: 2, amount_cny: '100.00', status: 'matched' });
  const mismatch = 'The platform account ID matches, but the email differs. Usage and amount are included.';
  const accounts = new Map([
    ['2', account(owner, 'claude-parent@example.test', '101')],
    ['3', { ...account(member, 'claude-child@example.test', '102'), status: 'needs_review', reason: mismatch }],
    ['4', account(nested, 'claude-nested@example.test', '103')],
    ['5', { ...account(other, 'claude-other@example.test', ''), status: 'needs_review', reason: 'Platform account ID is missing or invalid.', row_count: 0, amount_cny: null }],
  ]);
  const selectedUsers = job => job.users || [job.user];
  const scopeIds = job => new Set(selectedUsers(job).flatMap(user => job.include_sub_users ? ({ '2': ['2', '3', '4'], '3': ['3', '4'] }[user.id] || [user.id]) : [user.id]));
  const summaryFor = job => [...scopeIds(job)].map(id => accounts.get(id)).filter(Boolean).map(row =>
    job.organization === 'agy' ? { ...row, account: row.account.replace('claude-', 'agy-'), plan: 'agy/pro' } : row);
  await page.route('**/*', async route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin !== origin) { unexpected.push(`External request ${url.origin}`); return route.abort(); }
    if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
    const path = url.pathname.slice('/tk-register/api'.length), method = req.method();
    const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
    if (path === '/auth/me') return ok({ user: admin, csrf_token: 'bill-export-ui-test' });
    if (path === '/auth/status') return ok({ registration_enabled: true, password_login_enabled: true, email_code_login_enabled: true });
    if (path === '/members/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }] });
    if (path === '/admin/settings') return ok({ settings: [] });
    if (path === '/admin/bill-exports/users') {
      if (allUsersGate) await allUsersGate;
      if (failAllUsers) return route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ success: false, message: 'All users temporarily unavailable.' }) });
      return ok({ items: catalog });
    }
    if (path === '/admin/users') {
      const search = (url.searchParams.get('search') || '').toLowerCase(), current = Number(url.searchParams.get('page') || '1');
      const users = catalog.filter(user => user.email.toLowerCase().includes(search));
      return ok({ items: users.slice((current - 1) * 10, current * 10).map(user => ({ ...admin, ...user })), page: current, page_size: 10, total: users.length });
    }
    const agy = path.startsWith('/admin/agy/');
    const base = agy ? '/admin/agy/bill-exports' : '/admin/bill-exports';
    const orgJobs = agy ? jobs.agy : jobs.claude;
    if (path === base || path.startsWith(base + '/')) exportPaths.push(`${method} ${path}`);
    if (path === base && method === 'POST') {
      const body = req.postDataJSON(); requests.push(body);
      assert.equal(Object.hasOwn(body, 'organization'), false, 'organization is identified exclusively by URL');
      assert.equal(Object.hasOwn(body, 'user_id'), false, 'new requests must use user_ids only');
      assert.ok(body.user_ids.length > 0);
      assert.equal(new Set(body.user_ids).size, body.user_ids.length, 'each user is requested once');
      const users = body.user_ids.map(id => catalog.find(user => user.id === id));
      const job = { id: String(orgJobs.size + 1), ...(agy ? { organization: 'agy' } : {}), users, ...(users.length === 1 ? { user: users[0] } : {}), ...(admin.is_super_admin ? { model_usage_source: body.model_usage_source } : {}), include_sub_users: body.include_sub_users, start_date: body.start_date, end_date: body.end_date, status: 'queued', currency: 'CNY', created_at: '2026-11-22T00:00:00Z' };
      const items = summaryFor(job), billed = items.filter(row => row.amount_cny != null);
      Object.assign(job, { download_filename: `${job.organization || 'claude'}-bills_${users.length}-users_${job.id}_${body.start_date}_to_${body.end_date}.xlsx`, account_count: items.length, summary_count: items.length, matched_account_count: billed.length, review_account_count: items.filter(row => row.status === 'needs_review').length, row_count: billed.length * 2, total_cny: `${billed.length * 100}.00` });
      if (requests.length === 1) delete job.users; // Legacy single-user DTO remains readable.
      orgJobs.set(job.id, { ...job, status: 'completed' }); return ok(job);
    }
    const match = path.match(/^\/admin\/(?:agy\/)?bill-exports\/(\d+)(?:\/(results|download))?$/);
    if (match) {
      const job = orgJobs.get(match[1]);
      if (!match[2]) return ok(job);
      if (match[2] === 'download') return route.fulfill({ status: 200, contentType: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet', body: 'Synthetic download fixture' });
      const items = summaryFor(job), view = url.searchParams.get('view');
      const columns = ['Username', 'Account', 'Platform ID', 'Submitted', 'Model', 'Input tokens', 'Output tokens', 'Cache read', 'Cache write', 'Amount (CNY)'];
      const models = job.organization === 'agy' ? ['gemini-pro', 'gemini-flash'] : ['fable', 'opus'];
      const rows = view === 'summary' ? items : view === 'details' ? items.filter(row => row.amount_cny != null).flatMap(item => models.map(model => [item.username, item.account, item.platform_account_id, '2026-11-15 08:00:00', model, '10', '20', '30', '40', job.model_usage_source === 'raw' ? (model === models[0] ? '70.00' : '30.00') : '50.00'])) : items.filter(row => row.status === 'needs_review').map(({ account, platform_account_id, reason }) => ({ username: '', account, platform_account_id, reason }));
      return ok({ items: rows, columns, total: rows.length, page: 1, page_size: 20 });
    }
    unexpected.push(`${method} ${path}`);
    return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ message: 'Unexpected test request' }) });
  });
  await page.goto(`${origin}/tk-register/#/config/bill_exports`);
  const checkIncluded = async () => {
    const flagged = page.locator('.bill-summary-table tbody tr').filter({ hasText: 'child@example.test' });
    await expect(flagged.locator('.bill-result-label')).toHaveText('Included · needs review');
    await expect(flagged.locator('.bill-amount')).toHaveText('100.00');
    await expect(flagged).toContainText(mismatch);
    await expect(page.locator('.bill-total strong')).toHaveText('300.00');
    await expect(page.locator('.bill-review-notice')).toContainText('The total includes flagged amounts');
  };
  const picker = page.getByRole('button', { name: 'Users', exact: true });
  const organization = page.getByRole('combobox', { name: 'Organization', exact: true });
  const dialog = page.getByRole('dialog', { name: 'Select users', exact: true });
  const search = page.getByRole('searchbox', { name: 'Search user email', exact: true });
  const scope = page.getByRole('switch', { name: 'Include all sub-users', exact: true });
  const generate = page.getByRole('button', { name: 'Generate export', exact: true });
  const changed = page.getByText('Settings changed. Generate a new export to apply them.', { exact: true });
  const selectUsers = async users => {
    await picker.click();
    for (const user of users) {
      await search.fill(user.email);
      await page.getByRole('checkbox', { name: user.email, exact: true }).check();
      await expect(dialog).toBeVisible();
    }
    await page.getByRole('button', { name: 'Done', exact: true }).click();
  };
  const dates = async () => {
    await page.getByLabel('Start date', { exact: true }).fill('2026-11-15');
    await page.getByLabel('End date', { exact: true }).fill('2026-11-21');
  };
  const assertMobile = async () => {
    const trigger = await picker.boundingBox(), chips = await page.locator('.bill-selected-users').boundingBox(), start = await page.locator('.bill-start-field').boundingBox();
    assert.ok(trigger.y + trigger.height <= chips.y && chips.y + chips.height <= start.y, 'mobile selected users immediately follow Users, before dates');
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, 'mobile page overflow');
  };
  await expect(page.getByRole('heading', { name: 'Claude bill exports', exact: true })).toBeVisible();
  await expect(organization).toHaveText('Claude');
  await expect(page.getByText('Prepare a Claude bill export', { exact: true })).toBeVisible();
  await expect(page.getByText('Recent exports', { exact: true })).toHaveCount(0);
  await expect(picker).toContainText('Select users');
  await expect(scope).not.toBeChecked();
  await expect(page.getByRole('combobox', { name: 'Data source', exact: true })).toHaveCount(0);
  const scopeFont = await page.locator('#bill-include-sub-users-label').evaluate(element => getComputedStyle(element).fontFamily);
  assert.doesNotMatch(scopeFont, /monospace|SFMono/i, 'scope label uses the product sans-serif font');
  console.log('Scope label font:', scopeFont);
  await generate.click();
  await expect(page.getByText('Select at least one user.', { exact: true })).toBeVisible();

  // Checkbox selections survive searches; keyboard navigation never submits the form.
  await picker.click();
  await search.fill('team');
  await search.press('Enter');
  await page.getByRole('checkbox', { name: owner.email, exact: true }).check();
  await expect(dialog).toBeVisible();
  await search.fill('member');
  await page.getByRole('checkbox', { name: member.email, exact: true }).check();
  await search.fill('');
  await expect(page.getByRole('checkbox', { name: owner.email, exact: true })).toBeChecked();
  await expect(page.getByRole('checkbox', { name: member.email, exact: true })).toBeChecked();
  await search.press('ArrowDown');
  await expect(page.getByRole('checkbox', { name: owner.email, exact: true })).toBeFocused();
  await page.keyboard.press('Enter');
  assert.equal(requests.length, 0, 'Enter in the picker must not generate an export');
  await expect(dialog).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
  await expect(picker).toBeFocused();
  await expect(page.locator('.bill-user-chip')).toHaveCount(2);
  await page.getByRole('button', { name: `Remove ${member.email}`, exact: true }).click();
  await expect(page.locator('.bill-user-chip')).toHaveCount(1);
  await page.getByRole('button', { name: 'Clear all', exact: true }).click();
  await expect(page.locator('.bill-user-chip')).toHaveCount(0);
  await search.press('Escape');

  // Manual selection can pass twenty across pages; row clicks still toggle once.
  await picker.click();
  await search.fill('bulk');
  for (const user of bulk.slice(0, 10)) await page.getByRole('checkbox', { name: user.email, exact: true }).check();
  await page.getByRole('button', { name: 'Load more users', exact: true }).click();
  for (const user of bulk.slice(10, 20)) await page.getByRole('checkbox', { name: user.email, exact: true }).check();
  await page.getByRole('button', { name: 'Load more users', exact: true }).click();
  await expect(page.getByRole('checkbox', { name: bulk[20].email, exact: true })).toBeEnabled();
  await expect(page.getByText('20 selected', { exact: true })).toBeVisible();
  const extraRow = page.locator('.bill-user-option').filter({ hasText: bulk[20].email });
  await extraRow.scrollIntoViewIfNeeded();
  const extraRowBox = await extraRow.boundingBox();
  await extraRow.click({ position: { x: extraRowBox.width - 8, y: extraRowBox.height / 2 } });
  await expect(dialog).toBeVisible();
  await expect(page.locator('.bill-user-chip')).toHaveCount(21);
  await expect(page.getByRole('checkbox', { name: bulk[20].email, exact: true })).toBeChecked();
  await page.getByRole('checkbox', { name: bulk[0].email, exact: true }).uncheck();
  await page.getByRole('checkbox', { name: bulk[20].email, exact: true }).check();
  await expect(page.locator('.bill-user-chip')).toHaveCount(20);
  await page.getByRole('button', { name: 'Done', exact: true }).click();
  await expect(dialog).toHaveCount(0);
  await page.getByRole('button', { name: 'Clear all', exact: true }).click();
  await search.press('Escape');

  await selectUsers([owner]);
  await dates();
  await generate.click();
  await expect(scope).toBeDisabled();
  await expect(organization).toBeDisabled();
  await expect(picker).toBeDisabled();
  await expect(page.getByRole('button', { name: `Remove ${owner.email}`, exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Clear all', exact: true })).toBeDisabled();
  await expect(page.getByLabel('Start date', { exact: true })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Download Excel', exact: true })).toBeVisible();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(1);
  await expect(page.locator('.bill-result-title h2')).toHaveText(owner.email);
  assert.deepEqual(requests[0].user_ids, ['2']);
  assert.equal(Object.hasOwn(requests[0], 'organization'), false, 'Claude requests preserve their original shape');
  assert.equal(requests[0].include_sub_users, false);
  assert.equal(Object.hasOwn(requests[0], 'model_usage_source'), false, 'ordinary admins do not send a source');
  await expect(page.locator('.bill-summary-table th').first()).toHaveText('Username');
  await expect(page.locator('.bill-summary-table tbody td').first()).toHaveText(owner.email);
  // Form edits must not silently change the completed result or its saved scope.
  await scope.check();
  await expect(changed).toBeVisible();
  await expect(page.locator('.bill-result-scope')).toHaveText('Selected user only');
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(1);
  await generate.click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);
  assert.equal(requests[1].include_sub_users, true);
  assert.equal(Object.hasOwn(requests[1], 'model_usage_source'), false, 'ordinary admins still omit source with all sub-users');
  await expect(page.locator('.bill-result-scope')).toHaveText('Includes all sub-users');
  await expect(page.locator('.bill-summary-table tbody')).toContainText(nested.email);
  await checkIncluded();
  await expect(changed).toHaveCount(0);
  await page.getByRole('tab', { name: /Bill details/ }).click();
  await expect(page.locator('.bill-details-table tbody tr')).toHaveCount(6);
  await expect(page.locator('.bill-details-table th').first()).toHaveText('Username');
  await expect(page.locator('.bill-details-table tbody')).toContainText(nested.email);
  await page.getByRole('tab', { name: /Needs review/ }).click();
  await expect(page.locator('.bill-review-table tbody tr')).toHaveCount(1);
  await expect(page.locator('.bill-review-table tbody')).toContainText(mismatch);
  await expect(page.locator('.bill-review-table tbody td').first()).toHaveText('—');
  await page.getByRole('tab', { name: /Account summary/ }).click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);

  // Multiple overlapping roots still produce one task/file and a saved user snapshot.
  await selectUsers([member, other]);
  await expect(picker).toContainText('3 users selected');
  await expect(changed).toBeVisible();
  await expect(page.locator('.bill-result-title h2')).toHaveText(owner.email);
  await generate.click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(4);
  await checkIncluded();
  const excluded = page.locator('.bill-summary-table tbody tr').filter({ hasText: 'claude-other@example.test' });
  await expect(excluded.locator('.bill-result-label')).toHaveText('Excluded · needs review');
  await expect(excluded.locator('.bill-amount')).toHaveText('—');
  await expect(page.locator('.bill-review-notice')).toContainText('2 accounts need review.');
  assert.deepEqual(requests[2].user_ids, ['2', '3', '5']);
  await expect(page.locator('.bill-result-title h2')).toHaveText('3 users');
  await expect(page.locator('.bill-result-users')).toHaveText(`${owner.email} · ${member.email} · ${other.email}`);
  await expect(page.getByRole('button', { name: 'Download Excel', exact: true })).toHaveCount(1);
  const downloadPromise = page.waitForEvent('download');
  await page.getByRole('button', { name: 'Download Excel', exact: true }).click();
  assert.equal((await downloadPromise).suggestedFilename(), jobs.claude.get('3').download_filename);
  await page.getByRole('button', { name: `Remove ${owner.email}`, exact: true }).click();
  await expect(picker).toContainText('2 users selected');
  await expect(changed).toBeVisible();
  await expect(page.locator('.bill-result-title h2')).toHaveText('3 users');
  await expect(page.locator('.bill-result-users')).toContainText(owner.email);
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(4);
  await selectUsers([owner]);
  await expect(changed).toHaveCount(0); // Identical selected IDs, even in a different order.
  assert.equal(requests.length, 3, 'selection edits do not create or mutate jobs');
  await page.screenshot({ path: resolve(output, 'desktop.png'), fullPage: true });
  await picker.click();
  await search.fill('');
  await expect(page.getByRole('checkbox', { name: owner.email, exact: true })).toBeChecked();
  await page.screenshot({ path: resolve(output, 'desktop-picker.png'), fullPage: true });
  await search.press('Escape');
  await page.setViewportSize({ width: 390, height: 844 });
  await assertMobile();
  await page.screenshot({ path: resolve(output, 'mobile.png'), fullPage: true });
  await page.setViewportSize({ width: 320, height: 700 });
  await assertMobile();
  await picker.click();
  const userRect = await dialog.boundingBox();
  assert.ok(userRect.x >= 0 && userRect.x + userRect.width <= 320, 'users picker fits narrow viewport');
  await search.press('Escape');
  await page.reload();
  await expect(page.getByText('Prepare a Claude bill export', { exact: true })).toBeVisible();
  await expect(scope).not.toBeChecked();
  await expect(picker).toContainText('Select users');
  await expect(page.locator('.bill-export-result')).toHaveCount(0);

  // Superadmins can choose each new task's source; previous results stay immutable.
  admin.is_super_admin = true;
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.reload();
  const source = page.getByRole('combobox', { name: 'Data source', exact: true });
  await expect(source).toHaveText('Raw');
  await selectUsers([owner, member]);
  await dates();
  await scope.check();
  await generate.click();
  await expect(source).toBeDisabled();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);
  assert.equal(requests[3].model_usage_source, 'raw');
  assert.equal(requests[3].include_sub_users, true);
  assert.deepEqual(requests[3].user_ids, ['2', '3']);
  await expect(page.locator('.bill-result-title h2')).toHaveText('2 users');
  await expect(page.locator('.bill-result-heading')).toContainText('Raw');
  await page.getByRole('tab', { name: /Bill details/ }).click();
  await expect(page.locator('.bill-details-table tbody tr').first().locator('td').last()).toHaveText('70.00');
  await source.click();
  await page.getByRole('option', { name: 'Cache', exact: true }).click();
  await expect(source).toHaveText('Cache');
  await expect(changed).toBeVisible();
  await expect(page.locator('.bill-result-heading')).toContainText('Raw');
  await expect(page.locator('.bill-details-table tbody tr').first().locator('td').last()).toHaveText('70.00');
  assert.equal(requests.length, 4, 'changing source does not create or mutate a job');
  await generate.click();
  await expect(source).toBeDisabled();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);
  await checkIncluded();
  assert.equal(requests[4].model_usage_source, 'cache');
  assert.equal(requests[4].include_sub_users, true);
  await expect(page.locator('.bill-result-heading')).toContainText('Cache');
  await expect(changed).toHaveCount(0);
  await page.getByRole('tab', { name: /Bill details/ }).click();
  await expect(page.locator('.bill-details-table tbody tr').first().locator('td').last()).toHaveText('50.00');
  await page.getByRole('tab', { name: /Account summary/ }).click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);
  await page.screenshot({ path: resolve(output, 'superadmin-desktop.png'), fullPage: true });
  await page.setViewportSize({ width: 390, height: 844 });
  await assertMobile();
  await expect(source).toBeVisible();
  await page.evaluate(() => window.scrollTo(0, 0));
  await page.screenshot({ path: resolve(output, 'superadmin-mobile.png'), fullPage: true });
  await picker.click();
  await search.fill('');
  await expect(page.getByRole('checkbox', { name: owner.email, exact: true })).toBeChecked();
  await page.screenshot({ path: resolve(output, 'mobile-picker.png'), fullPage: true });
  await search.press('Escape');
  await page.setViewportSize({ width: 320, height: 700 });
  await source.click();
  const menu = page.getByRole('listbox', { name: 'Data source', exact: true });
  await expect(menu).toBeVisible();
  const rect = await menu.boundingBox();
  assert.ok(rect.x >= 0 && rect.x + rect.width <= 320, 'source picker fits narrow viewport');
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, 'superadmin narrow page overflow');
  await source.press('Escape');
  await page.reload();
  await expect(source).toHaveText('Raw');
  await expect(picker).toContainText('Select users');
  await expect(page.locator('.bill-export-result')).toHaveCount(0);

  // All uses the whole catalog, even while searching and before loading more pages.
  await page.setViewportSize({ width: 1440, height: 1000 });
  const allUsersButton = page.getByRole('button', { name: 'Select all users', exact: true });
  const clearUsersButton = page.getByRole('button', { name: 'Clear', exact: true });
  await picker.click();
  await search.fill(owner.email);
  await expect(dialog.getByRole('checkbox')).toHaveCount(1);
  await allUsersButton.click();
  await expect(page.locator('.bill-user-chip')).toHaveCount(catalog.length);
  await expect(allUsersButton).toBeDisabled();
  await clearUsersButton.click();
  await expect(page.locator('.bill-user-chip')).toHaveCount(0);
  await expect(search).toHaveValue(owner.email);
  await expect(clearUsersButton).toBeDisabled();
  await expect(dialog).toBeVisible();
  await allUsersButton.click();
  await page.getByRole('checkbox', { name: owner.email, exact: true }).uncheck();
  await expect(page.locator('.bill-user-chip')).toHaveCount(catalog.length - 1);
  await expect(allUsersButton).toBeEnabled();
  await allUsersButton.click();
  await page.getByRole('button', { name: 'Done', exact: true }).click();
  await dates();
  await generate.click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(4);
  assert.deepEqual(requests[5].user_ids, catalog.map(user => user.id));
  assert.equal(requests[5].include_sub_users, false);
  await expect(page.locator('.bill-result-title h2')).toHaveText(`${catalog.length} users`);

  // A failed or late full-list load cannot clear or overwrite the user's choices.
  await page.reload();
  failAllUsers = true;
  await picker.click();
  await expect(page.getByText(/Could not load all users/)).toBeVisible();
  await expect(allUsersButton).toBeDisabled();
  await page.getByRole('checkbox', { name: owner.email, exact: true }).check();
  await expect(page.locator('.bill-user-chip')).toHaveCount(1);
  failAllUsers = false;
  await page.getByRole('button', { name: 'Reload all users', exact: true }).click();
  await expect(allUsersButton).toBeEnabled();
  await expect(page.locator('.bill-user-chip')).toHaveCount(1);
  await clearUsersButton.click();
  await search.press('Escape');
  let releaseAllUsers;
  allUsersGate = new Promise(resolve => { releaseAllUsers = resolve; });
  await picker.click();
  await expect(allUsersButton).toBeDisabled();
  await page.getByRole('checkbox', { name: owner.email, exact: true }).check();
  await clearUsersButton.click();
  releaseAllUsers(); allUsersGate = null;
  await expect(allUsersButton).toBeEnabled();
  await expect(page.locator('.bill-user-chip')).toHaveCount(0);
  await search.press('Escape');

  // Native label activation must complete before outside-focus dismissal.
  // Exercise real clicks/taps on the text and row padding, not just checkbox.check().
  for (const language of ['en-US', 'zh-CN']) {
    for (const touch of [false, true]) {
      await page.setViewportSize(touch ? { width: 390, height: 844 } : { width: 1440, height: 1000 });
      await page.evaluate(value => localStorage.setItem('tk-register.language', value), language);
      await page.reload();
      const trigger = page.locator('#bill-export-users');
      const menu = page.locator('#bill-user-menu');
      const searchInput = page.locator('#bill-user-search');
      const row = page.locator('.bill-user-option').filter({ hasText: owner.email });
      const checkbox = row.locator('input');
      const activate = (locator, position) => touch ? locator.tap({ position }) : locator.click({ position });
      await activate(trigger);
      await expect(searchInput).toBeFocused();
      await expect(row).toBeVisible();
      for (const target of ['checkbox', 'email', 'user-number', 'padding']) {
        for (const checked of [true, false]) {
          // Start from the search box to reproduce the original focus transition.
          await searchInput.focus();
          if (target === 'checkbox') await activate(checkbox);
          else if (target === 'email') await activate(row.locator('span'), { x: 8, y: 8 });
          else if (target === 'user-number') await activate(row.locator('small'));
          else {
            await row.scrollIntoViewIfNeeded();
            const box = await row.boundingBox();
            await activate(row, { x: box.width - 8, y: box.height / 2 });
          }
          await expect(menu).toBeVisible();
          await expect(checkbox).toBeChecked({ checked });
          await expect(page.locator('.bill-user-chip')).toHaveCount(checked ? 1 : 0);
        }
      }
      const allButton = menu.locator('.bill-user-actions button').nth(0);
      const clearButton = menu.locator('.bill-user-actions button').nth(1);
      await expect(allButton).toHaveText(language === 'en-US' ? 'All' : '全选');
      await expect(clearButton).toHaveText(language === 'en-US' ? 'Clear' : '清空');
      await searchInput.fill(owner.email);
      await expect(menu.getByRole('checkbox')).toHaveCount(1);
      await activate(allButton);
      await expect(page.locator('.bill-user-chip')).toHaveCount(catalog.length);
      await expect(allButton).toBeDisabled();
      await expect(menu).toBeVisible();
      await activate(clearButton);
      await expect(page.locator('.bill-user-chip')).toHaveCount(0);
      await expect(searchInput).toHaveValue(owner.email);
      await expect(menu).toBeVisible();
      await searchInput.fill('');
      await expect(checkbox).toBeVisible();
      await activate(menu.locator('.bill-user-menu-footer > span'));
      await expect(menu).toBeVisible();
      await searchInput.focus();
      await searchInput.press('ArrowDown');
      await expect(checkbox).toBeFocused();
      await checkbox.press('Space');
      await expect(checkbox).toBeChecked();
      await checkbox.press('Space');
      await expect(checkbox).not.toBeChecked();
      await checkbox.press('Escape');
      await expect(menu).toHaveCount(0);
      await expect(trigger).toBeFocused();
      await activate(trigger);
      await menu.locator('.bill-user-menu-footer button').focus();
      await page.keyboard.press('Tab');
      await expect(menu).toHaveCount(0);
      await activate(trigger);
      await activate(page.locator('.bill-export-heading h2'));
      await expect(menu).toHaveCount(0);
      await activate(trigger);
      await activate(menu.locator('.bill-user-menu-footer button'));
      await expect(menu).toHaveCount(0);
      await expect(trigger).toBeFocused();
      console.log(`User picker row interactions passed: ${language}, ${touch ? 'mobile touch' : 'desktop mouse'}`);
    }
  }
  assert.equal(requests.length, 6, 'row selection, All/Clear and keyboard interactions never submit an export');
  assert.ok(exportPaths.every(path => !path.includes('/admin/agy/')), 'all legacy Claude requests use the existing routes');
  const agyStart = exportPaths.length;
  const selectOrganization = async name => {
    await page.locator('#bill-export-organization').click();
    await page.getByRole('option', { name, exact: true }).click();
  };
  await selectOrganization('AGY');
  await expect(page.getByRole('combobox', { name: '厂商', exact: true })).toHaveText('AGY');
  await expect(page.getByRole('heading', { name: 'AGY 账单导出', exact: true })).toBeVisible();
  await expect(page.getByText('准备导出 AGY 账单', { exact: true })).toBeVisible();
  await expect(page.getByRole('combobox', { name: '数据来源', exact: true })).toHaveText('原始数据');
  await page.screenshot({ path: resolve(output, 'agy-mobile-zh.png'), fullPage: true });

  // Switching organizations keeps the desired scope, clears previous results,
  // and remembers each source separately. No export is created on selection.
  await page.evaluate(() => localStorage.setItem('tk-register.language', 'en-US'));
  await page.setViewportSize({ width: 1440, height: 1000 });
  await page.reload();
  await expect(organization).toHaveText('Claude');
  await selectUsers([owner, member]);
  await dates();
  await scope.check();
  await source.click();
  await page.getByRole('option', { name: 'Cache', exact: true }).click();
  await selectOrganization('AGY');
  await expect(source).toHaveText('Raw');
  await expect(page.getByRole('heading', { name: 'AGY bill exports', exact: true })).toBeVisible();
  await expect(page.getByText('Prepare an AGY bill export', { exact: true })).toBeVisible();
  assert.equal(requests.length, 6);
  await generate.click();
  await expect(organization).toBeDisabled();
  await expect(source).toBeDisabled();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);
  assert.deepEqual(requests[6], { user_ids: ['2', '3'], start_date: '2026-11-15', end_date: '2026-11-21', include_sub_users: true, model_usage_source: 'raw' });
  await expect(page.locator('.bill-result-heading')).toContainText('AGY');
  await expect(page.locator('.bill-result-heading')).toContainText('Raw');
  await expect(page.locator('.bill-summary-table tbody')).toContainText('agy/pro');
  await checkIncluded();
  await page.getByRole('tab', { name: /Bill details/ }).click();
  await expect(page.locator('.bill-details-table tbody')).toContainText('gemini-pro');
  await page.getByRole('tab', { name: /Needs review/ }).click();
  await expect(page.locator('.bill-review-table tbody tr')).toHaveCount(1);
  await expect(page.locator('.bill-review-table tbody')).toContainText(mismatch);
  await selectOrganization('Claude');
  await expect(source).toHaveText('Cache');
  await expect(page.locator('.bill-export-result')).toHaveCount(0);
  await selectOrganization('AGY');
  await expect(source).toHaveText('Raw');
  await expect(page.locator('.bill-export-result')).toHaveCount(0);
  await source.click();
  await page.getByRole('option', { name: 'Cache', exact: true }).click();
  await generate.click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(3);
  assert.deepEqual(requests[7], { ...requests[6], model_usage_source: 'cache' });
  await expect(page.locator('.bill-result-heading')).toContainText('Cache');
  await checkIncluded();
  const switchLanguage = language => page.evaluate(value => {
    const key = 'tk-register.language';
    localStorage.setItem(key, value);
    window.dispatchEvent(new StorageEvent('storage', { key, newValue: value }));
  }, language);
  await switchLanguage('zh-CN');
  await expect(page.locator('.bill-summary-table .is-review')).toHaveText('已计入 · 待核查');
  await expect(page.locator('.bill-review-notice')).toContainText('1 个账号待核查。');
  await page.getByRole('tab', { name: /待核查/ }).click();
  await expect(page.locator('.bill-review-table tbody')).toContainText('平台账号 ID 匹配，邮箱不一致。用量和金额已计入。');
  await switchLanguage('en-US');
  const downloadAGY = page.waitForEvent('download');
  await page.getByRole('button', { name: 'Download Excel', exact: true }).click();
  assert.match((await downloadAGY).suggestedFilename(), /^agy-bills_.*\.xlsx$/);
  await page.screenshot({ path: resolve(output, 'agy-superadmin-desktop.png'), fullPage: true });
  await page.setViewportSize({ width: 320, height: 700 });
  await assertMobile();
  await organization.click();
  const orgRect = await page.getByRole('listbox', { name: 'Organization' }).boundingBox();
  assert.ok(orgRect.x >= 0 && orgRect.x + orgRect.width <= 320);
  await organization.press('Escape');

  admin.is_super_admin = false;
  await page.reload();
  await selectOrganization('AGY');
  await expect(source).toHaveCount(0);
  await selectUsers([owner]);
  await generate.click();
  await expect(page.locator('.bill-summary-table tbody tr')).toHaveCount(1);
  assert.equal(Object.hasOwn(requests[8], 'organization'), false);
  assert.equal(Object.hasOwn(requests[8], 'model_usage_source'), false);
  await expect(page.locator('.bill-result-heading')).toContainText('AGY');
  await expect(page.locator('.bill-result-heading')).not.toContainText(/Cache|Raw/);
  await assertMobile();
  const agyPaths = exportPaths.slice(agyStart);
  assert.equal(agyPaths.filter(value => value === 'POST /admin/agy/bill-exports').length, 3);
  assert.ok(agyPaths.every(value => value.includes('/admin/agy/bill-exports')), 'AGY jobs never use the Claude results, progress or download routes');
  assert.ok(jobs.claude.has('1') && jobs.agy.has('1'), 'regression fixture has overlapping task IDs');
  for (const id of jobs.agy.keys()) {
    assert.ok(agyPaths.includes(`GET /admin/agy/bill-exports/${id}`));
    assert.ok(agyPaths.includes(`GET /admin/agy/bill-exports/${id}/results`));
  }
  assert.ok(agyPaths.includes('GET /admin/agy/bill-exports/2/download'));
  console.log('AGY exports passed for both administrator roles, Raw and Cache, Excel filenames, Chinese and English, and narrow layouts.');
  assert.deepEqual(unexpected, [], 'No recent-export lookup or unexpected API requests');
  assert.deepEqual(errors, []);
  console.log('Bill export UI passed: unlimited selection across pages, All includes unfiltered/unloaded users, Clear preserves search, 132-user export, failed/late loads preserve selection, bilingual desktop/touch row and All/Clear controls, keyboard controls, locked generation, legacy DTO compatibility, immutable snapshots, hierarchy scope, source permissions and responsive menus.');

} finally {
  await browser?.close();
  await new Promise(resolveClosed => server.close(resolveClosed));
}
