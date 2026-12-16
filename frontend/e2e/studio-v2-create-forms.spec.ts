import { test, expect, type Page } from '@playwright/test';
import { loginAs, pickPostgresVersion } from './helpers';

// EXC-858: the create forms (project, database, container, site), behind studio_v2.

const PROJECT = {
  projectId: 'p1', projectName: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const CATALOG = { documentDbRef: 'x', majors: [{ major: '16', available: true, documentDb: true }] };

interface World {
  calls: string[];
  noDatabase: boolean;
  provisionFails: boolean;
}

async function mockWorld(page: Page, world: World) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', sites: true, appHosting: true, features: { studio_v2: true } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi', instances: 1 }]);
  await at('**/api/postgres/catalog', CATALOG);
  await page.route('**/api/provision', (route) => {
    if (route.request().method() === 'POST') {
      world.calls.push(`POST provision ${route.request().postData()}`);
      return route.fulfill(world.provisionFails ? json({ error: 'project limit reached' }, 409) : json({ projectId: 'p1' }));
    }
    return route.fulfill(json([PROJECT]));
  });
  await page.route('**/api/provision/p1', (route) =>
    route.fulfill(json({ ...PROJECT, ...(world.noDatabase ? { noDatabase: true, canAddDatabase: true } : {}) })));
  await page.route('**/api/provision/p1/database', (route) => {
    world.calls.push(`POST database ${route.request().postData()}`);
    return route.fulfill(json({ projectId: 'p1', status: 'PROVISIONING', noDatabase: true }, 202));
  });
  await page.route('**/api/projects/p1/sites/', (route) => {
    if (route.request().method() === 'POST') {
      world.calls.push(`POST site ${route.request().postData()}`);
      return route.fulfill(json({ id: 's1', name: 'shop', projectId: 'p1', hostname: 'shop.example.app' }));
    }
    return route.fulfill(json([]));
  });
  await page.route('**/api/projects/p1/sites/s1**', (route) => route.fulfill(json({ id: 's1', name: 'shop', projectId: 'p1', hostname: 'shop.example.app', spaFallback: true })));
}

for (const [name, size] of [['desktop', { width: 1280, height: 800 }], ['phone', { width: 390, height: 800 }]] as const) {
  test.describe(`Studio v2 create forms, ${name}`, () => {
    let world: World;

    test.beforeEach(async ({ page }) => {
      world = { calls: [], noDatabase: true, provisionFails: false };
      await page.setViewportSize(size);
      await mockWorld(page, world);
    });

    test('new project: refuses an empty name, then creates it', async ({ page }) => {
      await page.goto('/provision');
      await expect(page.getByRole('heading', { level: 1, name: 'New project' })).toBeVisible();
      await pickPostgresVersion(page, '16');
      await page.getByTestId('provision-submit').click();
      await expect(page.getByTestId('project-name-error')).toBeVisible();
      expect(world.calls).toHaveLength(0);
      await page.getByLabel('Project name').fill('shop');
      await page.getByTestId('provision-submit').click();
      await expect.poll(() => world.calls[0]).toContain('"projectName":"shop"');
      await expect(page).toHaveURL(/\/project\/p1/);
    });

    test('new project: a refusal shows the reason', async ({ page }) => {
      world.provisionFails = true;
      await page.goto('/provision');
      await pickPostgresVersion(page, '16');
      await page.getByLabel('Project name').fill('shop');
      await page.getByTestId('provision-submit').click();
      await expect(page.getByTestId('provision-error')).toContainText('project limit reached');
    });

    test('add a database to a project without one: the old URL opens the Add service dialog', async ({ page }) => {
      await page.goto('/project/p1/database/add');
      await expect(page).toHaveURL(/\/project\/p1\?add=database$/);
      const dialog = page.getByRole('dialog', { name: 'Add a service' });
      await expect(dialog.getByRole('radio', { name: /Database/ })).toBeChecked();
      await expect(dialog.getByRole('button', { name: 'Create database' })).toBeDisabled();
      await dialog.getByLabel('Engine and version').selectOption('pg:16');
      await dialog.getByRole('button', { name: 'Create database' }).click();
      await expect.poll(() => world.calls[0]).toContain('"postgresVersion":"16"');
    });

    test('add a database: a project that has one says so, with no dialog', async ({ page }) => {
      world.noDatabase = false;
      await page.goto('/project/p1/database/add');
      await expect(page.getByTestId('add-database-has-one')).toContainText('already has a database');
      await expect(page.getByRole('dialog')).toHaveCount(0);
    });

    test('new container: the old URL opens the dialog on the app choice', async ({ page }) => {
      await page.goto('/project/p1/containers/new');
      await expect(page).toHaveURL(/\/project\/p1\?add=app$/);
      await expect(page.getByRole('dialog', { name: 'Add a service' }).getByRole('radio', { name: /App from an image/ })).toBeChecked();
    });

    test('new site: a bad name is refused, a good one creates it', async ({ page }) => {
      await page.goto('/project/p1/sites/new');
      await expect(page.getByRole('heading', { level: 1, name: 'New site' })).toBeVisible();
      await page.getByTestId('site-name').fill('My_Site');
      await expect(page.getByTestId('site-name-error')).toBeVisible();
      await expect(page.getByTestId('site-create')).toBeDisabled();
      await page.getByTestId('site-name').fill('shop');
      await page.getByTestId('site-create').click();
      await expect.poll(() => world.calls[0]).toContain('"name":"shop"');
    });

    test('no form scrolls sideways', async ({ page }) => {
      await page.goto('/provision');
      await expect(page.getByTestId('provision-submit')).toBeVisible();
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      expect(overflow).toBeLessThanOrEqual(0);
    });
  });
}
