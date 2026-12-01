import { test, expect, type Page } from '@playwright/test';
import { loginAs, SHOTS_DIR } from './helpers';

// EXC-950: the Studio notice banner. The server is stubbed. A developer sees the open notice under the
// top bar in both layouts, dismisses it for good, and an admin posts and ends one from /admin.

const DEV = { id: 'dev', username: 'dev', email: 'dev@test.com', role: 'user' };
const ADMIN = { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' };
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const TEXT = 'Known issue: stock nginx images crash until release 1.8.1 ships. Use a pinned tag meanwhile.';
const NOTICE = { id: 'n1', text: TEXT, level: 'incident', link: 'https://status.example.com/nginx', endsAt: '2099-01-01T00:00:00Z' };

async function stubStudio(page: Page, user: typeof DEV, v2: boolean, notice: unknown, dark: boolean) {
  await loginAs(page, user);
  await page.addInitScript((isDark) => localStorage.setItem('theme-dark', String(isDark)), dark);
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: { studio_v2: v2 } })));
  await page.route('**/api/orgs', (route) => route.fulfill(json([{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: user.id, role: 'owner' }])));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/notices/active', (route) => route.fulfill(json({ notice })));
}

// The first load compiles the page on the dev server.
const SLOW = { timeout: 20_000 };
const bar = (page: Page) => page.getByTestId('notice-bar');

for (const v2 of [true, false]) {
  test.describe(`developer view, studio_v2 ${v2 ? 'on' : 'off'}`, () => {
    for (const dark of [false, true]) {
      test(`the bar shows under the top bar, ${dark ? 'dark' : 'light'}`, async ({ page }) => {
        await stubStudio(page, DEV, v2, NOTICE, dark);
        await page.setViewportSize({ width: 1280, height: 720 });
        await page.goto('/');
        await expect(bar(page)).toContainText(TEXT, SLOW);
        await expect(bar(page)).toHaveAttribute('data-level', 'incident');
        await expect(bar(page).getByRole('link', { name: 'Details' })).toHaveAttribute('href', 'https://status.example.com/nginx');
        await page.screenshot({ path: `${SHOTS_DIR}/studio-notice-${v2 ? 'v2' : 'v1'}-${dark ? 'dark' : 'light'}.png` });
      });
    }

    test('a dismissed notice stays gone after a reload, and a new one shows', async ({ page }) => {
      await stubStudio(page, DEV, v2, NOTICE, false);
      await page.goto('/');
      await expect(bar(page)).toBeVisible(SLOW);
      await page.getByRole('button', { name: 'Dismiss notice' }).click();
      await expect(bar(page)).toHaveCount(0);
      await Promise.all([page.waitForResponse('**/api/notices/active'), page.reload()]);
      await expect(bar(page)).toHaveCount(0);
      await page.unroute('**/api/notices/active');
      await page.route('**/api/notices/active', (route) => route.fulfill(json({ notice: { ...NOTICE, id: 'n2', text: 'A newer notice' } })));
      await page.reload();
      await expect(bar(page)).toContainText('A newer notice', SLOW);
    });

    test('markup in the text stays text', async ({ page }) => {
      await stubStudio(page, DEV, v2, { ...NOTICE, link: undefined, text: '<img src=x onerror="window.pwnedFlag=1"><b>bold</b>' }, false);
      await page.goto('/');
      await expect(bar(page)).toContainText('<img src=x onerror="window.pwnedFlag=1"><b>bold</b>', SLOW);
      expect(await bar(page).locator('img, b').count()).toBe(0);
      expect(await page.evaluate(() => (window as unknown as { pwnedFlag?: number }).pwnedFlag)).toBeUndefined();
    });

    test('at phone width the text wraps and the page does not scroll sideways', async ({ page }) => {
      await stubStudio(page, DEV, v2, NOTICE, false);
      await page.setViewportSize({ width: 375, height: 700 });
      await page.goto('/');
      await expect(bar(page)).toBeVisible(SLOW);
      const box = await bar(page).boundingBox();
      expect(box?.width).toBeLessThanOrEqual(375);
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      expect(overflow).toBeLessThanOrEqual(0);
      await page.screenshot({ path: `${SHOTS_DIR}/studio-notice-${v2 ? 'v2' : 'v1'}-phone.png` });
    });

    test('there is no bar while no notice is open', async ({ page }) => {
      await stubStudio(page, DEV, v2, null, false);
      await Promise.all([page.waitForResponse('**/api/notices/active'), page.goto('/')]);
      await expect(bar(page)).toHaveCount(0);
    });
  });
}

test.describe('admin posts a notice', () => {
  test('previews, posts and ends it', async ({ page }) => {
    await stubStudio(page, ADMIN, true, null, false);
    const posted: unknown[] = [];
    const ended: string[] = [];
    let open: Record<string, unknown> | null = null;
    await page.route('**/api/admin/console/overview', (route) => route.fulfill(json({ newlySuspended: [], signups24h: 0, signupDomains: [], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] })));
    await page.route('**/api/admin/attention/**', (route) => route.fulfill(json({ items: [], total: 0 })));
    await page.route('**/api/admin/console/notices/*/end', (route) => { ended.push(new URL(route.request().url()).pathname); open = null; return route.fulfill(json({ ended: true })); });
    await page.route('**/api/admin/console/notices', async (route) => {
      if (route.request().method() === 'POST') {
        const body = route.request().postDataJSON();
        posted.push(body);
        open = { ...body, id: 'n9', startsAt: new Date().toISOString(), createdBy: 'boss', createdAt: new Date().toISOString() };
        return route.fulfill(json(open, 201));
      }
      return route.fulfill(json({ notices: open ? [open] : [] }));
    });
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto('/admin?tab=notices');
    await expect(page.getByTestId('no-open-notice')).toBeVisible(SLOW);
    await page.getByRole('textbox', { name: /^Notice/ }).fill('Maintenance tonight at 22:00 UTC');
    await page.getByLabel('Level').selectOption('warning');
    await expect(page.getByTestId('notice-preview')).toContainText('Maintenance tonight at 22:00 UTC');
    await page.screenshot({ path: `${SHOTS_DIR}/admin-notice-preview.png` });
    await page.getByRole('button', { name: 'Post notice' }).click();
    await expect(page.getByTestId('open-notice')).toContainText('Maintenance tonight at 22:00 UTC');
    expect(posted).toHaveLength(1);
    expect(posted[0]).toMatchObject({ text: 'Maintenance tonight at 22:00 UTC', level: 'warning' });
    await page.getByRole('button', { name: 'End notice' }).click();
    await expect(page.getByTestId('no-open-notice')).toBeVisible();
    expect(ended).toEqual(['/api/admin/console/notices/n9/end']);
  });
});
