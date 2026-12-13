import { test, expect, type Page } from '@playwright/test';
import { FORCED_V2, loginAs, mockOrgAccess, SHOTS_DIR } from './helpers';

// EXC-946 PR 5: one project holding one database looks as it always did; with two, each database is named beside its id,
// the add form says the single-host gap, and deleting one asks for that database's name and says what stays.

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const database = (id: string, name: string) => ({ kind: 'database', id, name, status: 'ACTIVE' });
const web = { kind: 'app', id: 'web', name: 'web', status: 'RUNNING' };
const instance = (id: string, databaseName: string) => ({
  projectId: id, projectName: id, orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', namespace: 'ns', status: 'ACTIVE',
  currentStage: 'COMPLETED', host: 'localhost', port: '5432', databaseName, backupEnabled: false, backupSchedule: '', backupRetentionDays: 0,
  createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z',
});

async function mockWorld(page: Page, services: unknown[], singleHost: boolean) {
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', singleHost, features: { projectcontainers: true, multidatabase: true } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await mockOrgAccess(page);
  await at('**/api/projects', [{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'org-1-prj-1', createdAt: '2026-12-01T00:00:00Z', services }]);
  await at('**/api/provision', [instance('db-1', 'shop_db'), instance('db-2', 'ledger_db')]);
  await at('**/api/provision/db-1', instance('db-1', 'shop_db'));
  await at('**/api/provision/db-2', instance('db-2', 'ledger_db'));
  await at('**/api/projects/db-1/apps/', []);
  await at('**/api/postgres/catalog', { majors: [{ major: '17', available: true, documentDb: false }] });
}

test.describe('more than one database per project', () => {
  test('one database: the project page, the add form and the delete confirmation are as before', async ({ page }) => {
    await mockWorld(page, [database('db-1', 'shop'), web], true);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('service-row')).toHaveCount(2);
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-del-1-one-project.png` });
    await page.getByRole('button', { name: /add database/i }).click();
    await page.getByTestId('add-database-form').waitFor();
    await expect(page.getByTestId('single-host-gap')).toBeVisible();
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-del-2-one-add-form.png` });
    await page.goto('/project/db-1/settings');
    await page.getByTestId('delete-project-btn').click();
    await expect(page.getByRole('heading', { name: 'Delete Project' })).toBeVisible();
    await expect(page.getByPlaceholder('db-1')).toBeVisible();
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-del-3-one-delete.png` });
  });

  test('two databases: each named beside its id, the gap said, and the delete asks for the database name', async ({ page }) => {
    await mockWorld(page, [database('db-1', 'shop'), database('db-2', 'ledger'), web], true);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('service-row')).toHaveCount(3);
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-del-4-two-project.png` });
    await page.getByRole('button', { name: /add database/i }).click();
    await expect(page.getByTestId('single-host-gap')).toContainText('share one network');
    await expect(page.getByTestId('add-database-name')).toBeVisible();
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-del-5-two-add-form.png` });
    await page.goto('/project/db-2/settings');
    // The two layouts name the switcher and the open database differently.
    if (FORCED_V2) {
      await expect(page.getByRole('button', { name: /^Project: / })).toContainText('db-2 (database ledger)');
    } else {
      await expect(page.getByTestId('project-switcher')).toContainText('ledger (db-2)');
    }
    await expect(page.getByTestId('deletion-grace-note')).toContainText('The project shop and its other databases stay');
    await expect(page.getByTestId('delete-project-btn')).toHaveText('Delete database ledger');
    await page.getByTestId('delete-project-btn').click();
    await expect(page.getByRole('heading', { name: 'Delete database ledger' })).toBeVisible();
    await expect(page.getByText(/What stays: the project shop/)).toBeVisible();
    await expect(page.getByText(/its data, end users, files, functions, access rules, S3 keys, secrets, sign-in settings and public address/)).toBeVisible();
    await expect(page.getByPlaceholder('ledger')).toBeVisible();
    await expect(page.getByPlaceholder('db-2')).toHaveCount(0);
    await page.screenshot({ path: `${SHOTS_DIR}/multidb-del-6-two-delete.png` });
  });
});
