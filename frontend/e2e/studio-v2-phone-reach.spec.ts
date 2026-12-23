import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1178: other places a phone could not reach or read, found walking Studio at 390 px.

const PHONE = 390;
const NOW = '2026-10-01T00:00:00Z';
const PROJECT = {
  projectId: 'p1', projectName: 'storefront', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, createdAt: NOW, updatedAt: NOW,
};
const IMAGE = 'ghcr.io/acme-trading/checkout-api-service:2026.12.20-abcdef1';
const APP = { id: 'api', projectId: 'p1', name: 'api', image: IMAGE, env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, createdAt: NOW, updatedAt: NOW };
const DEPLOY = { id: 'd1', appId: 'api', projectId: 'p1', revision: 3, image: IMAGE, status: 'succeeded', createdBy: '1', createdAt: NOW };
const USER = { id: 1, email: 'a.very.long.customer.address@example.test', role: 'authenticated', allowedRoles: ['authenticated', 'admin'] };

async function mockWorld(page: Page) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: false, features: { projectcontainers: true } });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await mockOrgAccess(page);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/apps/', [APP]);
  await at('**/api/projects/p1/apps/api', APP);
  await at('**/api/projects/p1/apps/api/deploys*', [DEPLOY]);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions', []);
  await at('**/api/projects/p1/end-users/**', { users: [USER], total: 1 });
  // The database answers plain text; a line has a time only when its own text states one.
  await at('**/api/provision/p1/logs**', { logs: `${new Date().toISOString()} LOG: checkpoint complete: wrote 42 buffers (0.3%), 1 WAL file recycled, sync took 0.004 s\n` });
}

async function open(page: Page, path: string) {
  await mockWorld(page);
  await page.goto(path);
}

test.use({ viewport: { width: PHONE, height: 844 } });

test('every tab of the database panel is on screen', async ({ page }) => {
  await open(page, '/project/p1?service=database');
  const tabs = page.getByRole('region', { name: 'Database panel' }).getByRole('tab');
  await expect(tabs).toHaveCount(8);
  for (const tab of await tabs.all()) {
    const box = await tab.boundingBox();
    expect(box!.x, await tab.innerText()).toBeGreaterThanOrEqual(0);
    expect(box!.x + box!.width, await tab.innerText()).toBeLessThanOrEqual(PHONE);
  }
});

test('the end-user table scrolls to its actions', async ({ page }) => {
  await open(page, '/project/p1/auth/users');
  const action = page.getByRole('button', { name: `Details of ${USER.email}` });
  await expect(action).toBeAttached();
  // A box that hides its overflow cannot be scrolled with a finger.
  const overflow = await action.evaluate((el) => getComputedStyle(el.closest('table')!.parentElement!).overflowX);
  expect(overflow).toBe('auto');
});

test('a log line gets the width of the list for its text', async ({ page }) => {
  await open(page, '/project/p1/monitoring/logs');
  const text = page.getByTestId('log-lines').getByText(/checkpoint complete/);
  await expect(text).toBeVisible();
  expect((await text.boundingBox())!.width).toBeGreaterThan(250);
});

test('an app pipeline with a long image name does not scroll the page sideways', async ({ page }) => {
  await open(page, '/project/p1/containers/api/pipeline');
  await expect(page.getByTestId('pipeline-deploys')).toBeVisible();
  const { scroll, client } = await page.locator('main').evaluate((el) => ({ scroll: el.scrollWidth, client: el.clientWidth }));
  expect(scroll).toBeLessThanOrEqual(client);
});
