import { test, expect, type Locator, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1178: a project's Services page on a phone. The canvas places cards at fixed
// positions wider than the screen, so a phone gets the same cards as a list.

const PHONE = { width: 390, height: 844 };
const NOW = '2026-10-01T00:00:00Z';
const PROJECT = {
  projectId: 'p1', projectName: 'storefront', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, createdAt: NOW, updatedAt: NOW,
};
const app = (id: string) => ({ id, projectId: 'p1', name: id, image: 'ghcr.io/me/api:1.4', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, createdAt: NOW, updatedAt: NOW });

async function mockWorld(page: Page, apps: string[] = []) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: apps.length > 0, sites: false, features: {} });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await mockOrgAccess(page);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/apps/', apps.map(app));
  await at('**/api/projects/p1/apps/*/deploys*', []);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions', []);
}

async function expectTappableOnScreen(page: Page, card: Locator) {
  await expect(card).toBeVisible();
  // ratio 1: the whole card, not an edge of it, is inside the screen and not clipped by a scroller.
  await expect(card).toBeInViewport({ ratio: 1 });
  const box = await card.boundingBox();
  expect(box!.height).toBeGreaterThanOrEqual(44);
  expect(box!.width).toBeGreaterThanOrEqual(44);
}

async function expectNoSidewaysScroll(page: Page) {
  const wider = await page.locator('main').evaluate((main) => {
    const boxes = [document.documentElement, main, ...Array.from(main.querySelectorAll('*'))];
    return boxes.filter((el) => el.scrollWidth > el.clientWidth && ['auto', 'scroll'].includes(getComputedStyle(el).overflowX)).length;
  });
  expect(wider).toBe(0);
}

test.describe('services page on a phone', () => {
  test.use({ viewport: PHONE, hasTouch: true, isMobile: true });

  test('every service card is on screen at first view, with its status', async ({ page }) => {
    await mockWorld(page, ['api']);
    await page.goto('/project/p1');
    const services = page.getByRole('list', { name: 'Services' });
    await expect(services.getByRole('link')).toHaveCount(3);
    for (const card of await services.getByRole('link').all()) await expectTappableOnScreen(page, card);
    await expect(services.getByRole('link', { name: /Database/ })).toContainText('Running');
    await expectNoSidewaysScroll(page);
  });

  test('with more services than fit, the first are on screen and the last is reached by scrolling', async ({ page }) => {
    await mockWorld(page, Array.from({ length: 9 }, (_, i) => `app-${i + 1}`));
    await page.goto('/project/p1');
    const services = page.getByRole('list', { name: 'Services' });
    await expect(services.getByRole('link')).toHaveCount(11);
    await expectTappableOnScreen(page, services.getByRole('link', { name: /Database/ }));
    const last = services.getByRole('link', { name: /Functions/ });
    await last.scrollIntoViewIfNeeded();
    await expectTappableOnScreen(page, last);
    await expectNoSidewaysScroll(page);
  });

  test('a tap opens the service panel and it closes again', async ({ page }) => {
    await mockWorld(page);
    await page.goto('/project/p1');
    await page.getByRole('list', { name: 'Services' }).getByRole('link', { name: /Database/ }).tap();
    const panel = page.getByRole('region', { name: 'Database panel' });
    await expect(panel).toBeInViewport();
    await panel.getByRole('button', { name: /close/i }).tap();
    await expect(panel).toHaveCount(0);
    await expectTappableOnScreen(page, page.getByRole('list', { name: 'Services' }).getByRole('link', { name: /Database/ }));
  });
});

test('a desktop screen keeps the canvas', async ({ page }) => {
  await mockWorld(page);
  await page.goto('/project/p1');
  await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Fit' })).toBeVisible();
});
