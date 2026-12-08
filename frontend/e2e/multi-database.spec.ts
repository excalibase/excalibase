import { test, expect, type Page } from '@playwright/test';
import { loginAs, SHOTS_DIR } from './helpers';

// EXC-946: with multidatabase on, the project page names each database and the apps that read it, and an
// app's settings bind it to databases by name. Off, neither shows.

const reference = (sourceName: string, name = 'DATABASE_URL') => ({
  name, kind: 'reference', reference: { sourceKind: 'database', sourceName, variable: 'DATABASE_URL' },
});
const shop = { kind: 'database', id: 'proj-1', name: 'shop', status: 'ACTIVE' };
const ledger = { kind: 'database', id: 'proj-2', name: 'ledger', status: 'ACTIVE' };
const web = { id: 'app-1', projectId: 'proj-1', name: 'web', image: 'nginx:1.27', env: [reference('shop_db')], port: 8080, replicas: 1, tier: 'STANDARD', status: 'ACTIVE', version: 3, createdAt: '', updatedAt: '' };
const container = { id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'org-1-prj-1', createdAt: '2026-12-01T00:00:00Z', services: [shop, ledger, { kind: 'app', id: 'app-1', name: 'web', status: 'ACTIVE' }] };

async function mockWorld(page: Page, multidatabase: boolean, patches: unknown[]) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, features: { projectcontainers: true, multidatabase } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '9', role: 'owner' }]);
  await at('**/api/projects', [container]);
  await at('**/api/provision', [
    { projectId: 'proj-1', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE', databaseName: 'shop_db' },
    { projectId: 'proj-2', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE', databaseName: 'ledger_db' },
  ]);
  await at('**/api/provision/proj-1', { projectId: 'proj-1', databaseType: 'POSTGRESQL', tier: 'STANDARD', status: 'ACTIVE', databaseName: 'shop_db' });
  await at('**/api/projects/proj-1/apps/', [web, { ...web, id: 'app-2', name: 'api', env: [reference('shop_db'), reference('ledger_db', 'LEDGER_URL')] }]);
  await page.route('**/api/projects/proj-1/apps/app-1', (route) => {
    if (route.request().method() === 'PATCH') {
      patches.push(route.request().postDataJSON());
      return route.fulfill(json({ ...web, version: 4 }));
    }
    return route.fulfill(json(web));
  });
}

test.describe('more than one database per project', () => {
  test('the project page names each database and the apps that read it', async ({ page }) => {
    await mockWorld(page, true, []);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('database-apps-proj-1')).toContainText('Read by web, api');
    await expect(page.getByTestId('database-apps-proj-1')).toContainText('shop_db');
    await expect(page.getByTestId('database-apps-proj-2')).toContainText('ledger_db');
    await expect(page.getByTestId('database-apps-proj-2')).toContainText('Read by api');
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-1-project-page.png` });
  });

  test('an app is bound to another database by name from its settings', async ({ page }) => {
    const patches: Array<{ env: unknown[] }> = [];
    await mockWorld(page, true, patches);
    await page.goto('/project/proj-1/containers/app-1/edit');
    const picker = page.getByTestId('app-databases');
    await expect(picker).toBeVisible();
    await expect(picker.getByLabel('shop_db')).toBeChecked();
    await expect(picker.getByLabel('ledger_db')).not.toBeChecked();
    await picker.getByLabel('ledger_db').check();
    await expect(page.getByTestId('env-name-1')).toHaveValue('LEDGER_DB_DATABASE_URL');
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-2-app-settings.png` });
    await page.getByTestId('app-submit').click();
    await expect.poll(() => patches.length).toBe(1);
    expect(patches[0].env).toEqual([
      reference('shop_db'),
      reference('ledger_db', 'LEDGER_DB_DATABASE_URL'),
    ]);
  });

  test('with the flag off nothing of it shows', async ({ page }) => {
    await mockWorld(page, false, []);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('service-row')).toHaveCount(3);
    await expect(page.getByTestId('database-apps-proj-1')).toHaveCount(0);
    await page.goto('/project/proj-1/containers/app-1/edit');
    await expect(page.getByTestId('app-form')).toBeVisible();
    await expect(page.getByTestId('app-databases')).toHaveCount(0);
  });
});
