import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdir, readFile } from 'node:fs/promises';
import { dirname, extname, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium, expect } from '@playwright/test';

// Real built UI, isolated synthetic users, no production or supplier requests.
const project = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const dist = resolve(project, 'dist'), output = resolve(project, 'test-results/admin-link-parent');
await mkdir(output, { recursive: true });
const mime = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' };
const server = createServer(async (req, res) => {
  const pathname = new URL(req.url, 'http://localhost').pathname;
  const path = resolve(dist, pathname === '/tk-register/' ? 'index.html' : pathname.replace(/^\/tk-register\//, ''));
  if (!path.startsWith(dist + sep)) return res.writeHead(404).end();
  try { res.writeHead(200, { 'Content-Type': mime[extname(path)] || 'application/octet-stream' }); res.end(await readFile(path)); }
  catch { res.writeHead(404).end(); }
});
await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
const origin = `http://127.0.0.1:${server.address().port}`;
let browser;
try {
  browser = await chromium.launch({ headless: true, executablePath: process.env.CHROME_PATH || (process.platform === 'darwin' ? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' : undefined) });
  const page = await browser.newPage({ viewport: { width: 1440, height: 1100 } });
  const errors = [], unexpected = [], posts = [];
  let superAdmin = true, conflict = false, gate;
  const parent = { id: '95', email: 'zhou.fang@example.com' };
  const user = (id, email, role = 'member', existing = false) => ({ id, email, role, is_super_admin: false, status: 'active', created_at: '2026-11-30T07:43:00Z', parent: existing ? parent : null, membership_version: '9007199254740993' });
  let users = [user('95', parent.email), user('131', 'chen.lin@example.com'), user('130', 'wang.yu@example.com', 'member', true), user('128', 'team.admin@example.com', 'admin'), user('129', 'li.ming@example.com')];
  page.on('pageerror', error => errors.push(error.message));
  await page.route('**/*', async route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin !== origin) { unexpected.push(url.origin); return route.abort(); }
    if (!url.pathname.startsWith('/tk-register/api/')) return route.continue();
    const path = url.pathname.slice('/tk-register/api'.length);
    const ok = data => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ success: true, data }) });
    if (path === '/auth/me') return ok({ user: { id: 1, email: 'admin@example.com', role: 'admin', is_super_admin: superAdmin }, csrf_token: 'test-csrf' });
    if (path === '/auth/status') return ok({ registration_enabled: true });
    if (path === '/members/sources') return ok({ sources: [{ id: 'myself', label: 'myself' }] });
    if (path === '/admin/settings') return ok({ settings: [] });
    if (path === '/admin/users') {
      const q = url.searchParams.get('search') || '', pageNo = Number(url.searchParams.get('page') || 1);
      const filtered = users.filter(u => u.email.includes(q) || u.id === q);
      return ok({ items: filtered.slice((pageNo - 1) * 4, pageNo * 4), page: pageNo, page_size: 4, total: filtered.length });
    }
    if (path === '/admin/users/link-parent') {
      const body = req.postDataJSON(); posts.push(body);
      assert.equal(req.headers()['x-csrf-token'], 'test-csrf');
      if (gate) await gate;
      if (conflict) return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ success: false, code: 'USER_RELATION_CHANGED', message: 'The selected users’ relationships have changed. Select both users again.' }) });
      const linked = { ...users.find(u => u.id === body.user_id), parent, membership_version: '9007199254740994' };
      users = users.map(u => u.id === linked.id ? linked : u);
      return ok({ user: linked });
    }
    unexpected.push(`${req.method()} ${path}`); return route.abort();
  });
  const dialog = page.getByRole('dialog');
  const open = () => page.getByRole('button', { name: /^(Link parent and child|建立父子关系)$/ }).click();
  const choose = async (kind, email) => {
    await page.locator(`#admin-link-${kind}-trigger`).click();
    await page.locator(`#admin-link-${kind}-menu input`).fill(email);
    const option = page.locator(`#admin-link-${kind}-menu .admin-link-option`).filter({ has: page.getByText(email, { exact: true }) });
    await expect(option).toBeEnabled();
    // Click the row's padding, not only its text or icon.
    await option.click({ position: { x: 5, y: 10 } });
  };
  await page.goto(`${origin}/tk-register/#/config/users`);
  await expect(page.locator('.admin-users-table tbody tr')).toHaveCount(4);
  await open(); await expect(dialog).not.toContainText('Relationship preview');
  await expect(page.getByRole('button', { name: 'Confirm link', exact: true })).toBeDisabled();
  await choose('parent', parent.email);
  await page.locator('#admin-link-child-trigger').click();
  await expect(page.locator('#admin-link-child-menu .admin-link-option').filter({ has: page.getByText(parent.email, { exact: true }) })).toBeDisabled();
  await page.getByRole('button', { name: 'Load more users', exact: true }).click();
  await expect(page.locator('#admin-link-child-menu .admin-link-option').filter({ hasText: 'li.ming@example.com' })).toBeEnabled();
  await page.keyboard.press('Escape'); await expect(dialog).toBeVisible();
  await choose('child', 'wang.yu@example.com');
  await expect(dialog).toContainText('This user already has a direct parent:');
  await expect(page.getByRole('button', { name: 'Confirm link', exact: true })).toBeDisabled();
  await choose('child', 'chen.lin@example.com');
  await page.locator('#admin-link-child-trigger').click();
  await page.locator('#admin-link-child-menu input').press('Enter');
  assert.equal(posts.length, 0);
  await page.keyboard.press('Escape');
  let release; gate = new Promise(resolve => { release = resolve; });
  await page.getByRole('button', { name: 'Confirm link', exact: true }).click();
  await expect(page.getByRole('button', { name: 'Linking…', exact: true })).toBeDisabled();
  await page.keyboard.press('Escape'); await expect(dialog).toBeVisible();
  release(); gate = null;
  await expect(dialog).toHaveCount(0);
  assert.deepEqual(posts, [{ user_id: '131', parent_id: '95', membership_version: '9007199254740993', parent_membership_version: '9007199254740993' }]);
  await expect(page.locator('.admin-users-table tr').filter({ hasText: 'chen.lin@example.com' })).toContainText(parent.email);
  await expect(page.locator('.admin-users .notice.success')).toContainText('Related overviews are updating.');
  // A stale dialog refreshes its choices instead of silently attaching elsewhere.
  conflict = true;
  await open(); await choose('parent', parent.email); await choose('child', 'li.ming@example.com');
  await page.getByRole('button', { name: 'Confirm link', exact: true }).click();
  await expect(dialog).toContainText('The selected users’ relationships have changed.');
  await page.getByRole('button', { name: 'Select users again', exact: true }).click();
  await expect(page.locator('#admin-link-child-trigger')).toContainText('Search and select a user');
  assert.equal(posts.length, 2);
  await page.getByRole('button', { name: 'Cancel', exact: true }).click(); conflict = false;
  for (const language of ['en', 'zh']) {
    if (language === 'zh') { await page.getByRole('combobox', { name: 'Language', exact: true }).click(); await page.getByRole('option', { name: '简体中文', exact: true }).click(); }
    await open(); await choose('parent', parent.email); await choose('child', 'li.ming@example.com');
    for (const width of [1440, 1024, 390, 320]) {
      await page.setViewportSize({ width, height: 900 });
      const geometry = await dialog.evaluate(el => {
        const r = el.getBoundingClientRect();
        return { left: r.left, right: r.right, scroll: el.scrollWidth, width: el.clientWidth, overflow: [...el.querySelectorAll('button,input')].filter(x => x.getClientRects().length).filter(x => { const b = x.getBoundingClientRect(); return b.left < r.left || b.right > r.right; }).map(x => x.id) };
      });
      assert.ok(geometry.left >= 0 && geometry.right <= width + 1 && geometry.scroll <= geometry.width + 1, JSON.stringify(geometry));
      assert.deepEqual(geometry.overflow, []);
      await dialog.screenshot({ path: resolve(output, `${language}-${width}.png`) });
    }
    await page.getByRole('button', { name: language === 'zh' ? '取消' : 'Cancel', exact: true }).click();
  }
  superAdmin = false; await page.reload(); await open();
  await choose('parent', parent.email); await choose('child', 'team.admin@example.com');
  await expect(dialog).toContainText('只有超级管理员可以为管理员用户设置上级。');
  await expect(page.getByRole('button', { name: '确认建立', exact: true })).toBeDisabled();
  assert.equal(posts.length, 2); assert.deepEqual(errors, []); assert.deepEqual(unexpected, []);
  console.log('PASS: link UI, paginated search, full-row clicks, self/parent/admin guards, single submit, versions, stale selection, bilingual desktop/mobile');
} finally { await browser?.close(); await new Promise(resolve => server.close(resolve)); }
