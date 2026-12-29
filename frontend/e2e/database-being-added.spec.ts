import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1317: a database is being added. A reload, a second tab and a second member each read it from the server, and
// none of them may say the project has no database.

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const SAYS_NONE = /has no database/i;

const project = (extra: object = {}) => ({
  projectId: 'p1', projectName: 'shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'PROVISIONING', currentStage: 'CLUSTER_CREATION', noDatabase: true, canAddDatabase: false, ...extra,
});

async function mockWorld(page: Page, read: () => { body: unknown; status?: number }, role = 'owner') {
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, features: {} });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role }]);
  await mockOrgAccess(page);
  await at('**/api/provision', []);
  await at('**/api/projects', []);
  await at('**/api/projects/p1/apps/', []);
  await at('**/api/projects/p1/sites/', []);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions', []);
  await page.route('**/api/provision/p1', (route) => {
    const { body, status } = read();
    return route.fulfill(json(body, status));
  });
}

const PAGES = ['/project/p1', '/project/p1/settings', '/project/p1/database/tables', '/project/p1?add=database', '/project/p1?service=database&tab=connect'];

async function expectBeingAdded(page: Page) {
  await expect(page.getByTestId('database-being-added')).toBeVisible();
  await expect(page.getByTestId('database-being-added')).toContainText('Reset password');
  await expect(page.locator('body')).not.toContainText(SAYS_NONE);
  await expect(page.locator('body')).not.toContainText('not in this project');
}

test('every page still says it is being added after a reload and in a second tab', async ({ page, context }) => {
  await mockWorld(page, () => ({ body: project() }));
  for (const path of PAGES) {
    await page.goto(path);
    await expectBeingAdded(page);
    await page.reload();
    await expectBeingAdded(page);
  }
  const second = await context.newPage();
  await mockWorld(second, () => ({ body: project() }));
  await second.goto('/project/p1');
  await expectBeingAdded(second);
});

test('a member with read rights reads the same', async ({ page }) => {
  await mockWorld(page, () => ({ body: project() }), 'viewer');
  for (const path of PAGES) {
    await page.goto(path);
    await expectBeingAdded(page);
  }
});

test('an API that is away during the reload is not read as no database', async ({ page }) => {
  let away = false;
  await mockWorld(page, () => (away ? { body: { error: 'the server is away' }, status: 503 } : { body: project() }));
  await page.goto('/project/p1/database/tables');
  await expectBeingAdded(page);
  away = true;
  await page.reload();
  await expect(page.getByRole('alert').first()).toBeVisible();
  await expect(page.locator('body')).not.toContainText(SAYS_NONE);
  await expect(page.locator('body')).not.toContainText('not in this project');
});

test('once the add fails the page says there is no database', async ({ page }) => {
  let failed = false;
  await mockWorld(page, () => ({ body: failed ? project({ status: 'ACTIVE', failureReason: 'no room' }) : project() }));
  await page.goto('/project/p1/database/tables');
  await expectBeingAdded(page);
  failed = true;
  await expect(page.getByTestId('database-required')).toContainText('This project has no database');
  await expect(page.getByTestId('database-being-added')).toHaveCount(0);
});
