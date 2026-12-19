import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// Release regression 2026-12-19 (MOB-1..4): at 390 px these four pages scrolled sideways or ran past the right edge.
// Each test waits for a positive element of the page first, then checks the page and the scrolling area.

const WIDTH = 390;
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', backupRetentionDays: 7, deletionProtection: false,
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const MEMBERS = [
  { orgId: 'org-1', userId: '1', role: 'owner', email: 'admin@test.com', username: 'admin' },
  { orgId: 'org-1', userId: '2', role: 'developer', email: 'a-rather-long-address.for.a.member@example.test', username: 'bob' },
];

async function mockWorld(page: Page) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.setViewportSize({ width: WIDTH, height: 844 });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'http://api.127.0.0.1.nip.io:8088', features: { iam: true } });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  const org = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' };
  await at('**/api/orgs', [org]);
  await at('**/api/orgs/org-1', org);
  await at('**/api/orgs/org-1/members', MEMBERS);
  await at('**/api/orgs/org-1/invites', []);
  await mockOrgAccess(page);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/projects', []);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/sdk-keys/', { keys: [] });
  await at('**/api/projects/p1/cors', { allowedOrigins: [], allowWildcard: false });
  await at('**/api/schema/p1/tables*', [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }]);
  await at('**/api/schema/p1/roles*', [
    { name: 'reporting', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1 },
    { name: 'a_role_with_a_rather_long_name', login: true, superuser: false, createDb: true, createRole: true, connLimit: 10 },
  ]);
  await at('**/api/provision/p1/permissions/', { tables: [], functions: [], functionPermissions: [] });
  await at('**/api/provision/p1/cluster', { projectId: 'p1', tier: 'FREE', orgTier: 'FREE', storageSize: '10Gi', storageStart: '10Gi', storageLimit: '10Gi', storageUsedBytes: null, canChange: true, instances: 1, maxCopies: 0, readLoginOffered: false, synchronousReplication: false, parameters: {}, tunableParameters: ['deadlock_timeout', 'default_transaction_isolation', 'effective_cache_size', 'effective_io_concurrency', 'lock_timeout', 'work_mem'] });
  for (const kind of ['apps/', 'sites/', 'functions', 'containers*']) await at(`**/api/projects/p1/${kind}`, []);
}

// The page must not scroll sideways, and nothing in the main area may run past the right edge of the screen.
async function expectFits(page: Page) {
  const wide = await page.evaluate((width) => {
    const doc = document.documentElement;
    const main = document.querySelector('main');
    const past = Array.from(document.querySelectorAll<HTMLElement>('main *'))
      .filter((el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.right > width + 1 && !el.closest('.overflow-x-auto, pre, [data-scroll]'); })
      .slice(0, 5).map((el) => `${el.tagName}.${el.className}`.slice(0, 80));
    return { page: Math.max(doc.scrollWidth, document.body.scrollWidth), main: main ? main.scrollWidth - main.clientWidth : 0, past };
  }, WIDTH);
  expect(wide.page, 'the page scrolls sideways').toBeLessThanOrEqual(WIDTH);
  expect(wide.main, 'the main area scrolls sideways').toBeLessThanOrEqual(0);
  expect(wide.past, 'elements run past the right edge').toEqual([]);
}

test.describe('at 390 px', () => {
  test.beforeEach(async ({ page }) => { await mockWorld(page); });

  test('onboarding: the step cards stay inside the screen', async ({ page }) => {
    await page.goto('/project/p1/onboarding');
    await expect(page.getByRole('heading', { level: 1, name: 'Your first API call' })).toBeVisible();
    await expect(page.getByRole('listitem').filter({ hasText: 'Make your first call' })).toBeVisible();
    await expectFits(page);
  });

  test('org members: the Users table scrolls inside its own box, the Edit policies column is reachable', async ({ page }) => {
    await page.goto('/orgs/org-1?tab=members');
    await expect(page.getByRole('button', { name: 'Edit policies for bob' })).toBeAttached();
    await expectFits(page);
    await page.getByRole('button', { name: 'Edit policies for bob' }).scrollIntoViewIfNeeded();
    const box = await page.getByRole('button', { name: 'Edit policies for bob' }).boundingBox();
    expect(box && box.x + box.width, 'Edit policies is reachable by scrolling the table').toBeLessThanOrEqual(WIDTH);
  });

  test('database roles: the roles table fits', async ({ page }) => {
    await page.goto('/project/p1/database/roles');
    await expect(page.getByTestId('role-row-reporting')).toBeVisible();
    await expectFits(page);
  });

  test('project settings: the Postgres parameter inputs end inside the screen', async ({ page }) => {
    await page.goto('/project/p1/settings');
    const input = page.getByLabel('work_mem');
    await expect(input).toBeVisible();
    await expectFits(page);
    const box = await input.boundingBox();
    expect(box && box.x + box.width).toBeLessThanOrEqual(WIDTH);
  });
});
