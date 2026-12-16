import { test, expect, Page } from '@playwright/test';
import { FORCED_V2, expectProjectPages, loginAs, mockSchemaEndpoints } from './helpers';

// ADR 0041: MySQL is offered only where the server can create it (/api/config's top-level mysql).
const FIRST_RENDER = 20_000;
const PROJECT_ID = 'shop-mysql';
const HOST = 'moco-shop-mysql-mysql-primary.org-1-shop-mysql.svc.cluster.local';

async function json(page: Page, pattern: string | RegExp, body: unknown) {
  await page.route(pattern, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) }),
  );
}

async function mockPlatform(page: Page, mysql: boolean) {
  await json(page, '**/api/config', { deploymentMode: 'cloud', mysql, features: {} });
  await json(page, '**/api/postgres/catalog', { majors: [{ major: '17', available: true, documentDb: true }] });
  await json(page, '**/api/mysql/catalog', { defaultVersion: '8.4.10', versions: [{ version: '8.4.10' }, { version: '8.4.9' }] });
  await json(page, /\/api\/orgs(\?.*)?$/, [{ id: 'org-1', name: 'Org One', slug: 'org-one', tier: 'FREE', ownerId: '1' }]);
}

test.describe('MySQL projects', () => {
  test('no MySQL card where the server cannot create MySQL', async ({ page }) => {
    await loginAs(page);
    await mockPlatform(page, false);
    await page.goto('/provision');
    if (FORCED_V2) {
      await expect(page.getByRole('radio', { name: 'Postgres' })).toBeAttached({ timeout: FIRST_RENDER });
      await expect(page.getByRole('radio', { name: 'MySQL' })).toHaveCount(0);
      return;
    }
    await expect(page.getByTestId('engine-POSTGRESQL')).toBeVisible({ timeout: FIRST_RENDER });
    await expect(page.getByTestId('engine-MYSQL')).toHaveCount(0);
  });

  test('creates a MySQL project on a catalogue version', async ({ page }) => {
    await loginAs(page);
    await mockPlatform(page, true);
    let requested: unknown;
    await page.route('**/api/provision', (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      requested = route.request().postDataJSON();
      return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ projectId: PROJECT_ID }) });
    });
    await page.goto('/provision');
    if (FORCED_V2) {
      await page.getByRole('radio', { name: 'MySQL' }).check({ timeout: FIRST_RENDER, force: true });
      await expect(page.getByLabel('MySQL version')).toHaveValue('8.4.10');
      await page.getByLabel('MySQL version').selectOption('8.4.9');
    } else {
      await page.getByTestId('engine-MYSQL').click({ timeout: FIRST_RENDER });
      await expect(page.getByTestId('mysql-version-8.4.10')).toHaveAttribute('aria-pressed', 'true');
      await page.getByTestId('mysql-version-8.4.9').click();
    }
    await page.getByLabel('Project Name').fill('shop');
    await page.getByTestId('provision-submit').click();
    await expect.poll(() => requested).toEqual({ projectName: 'shop', orgId: 'org-1', databaseType: 'MYSQL', mysqlVersion: '8.4.9' });
  });

  test('a MySQL project lists only what works on it', async ({ page }) => {
    await loginAs(page);
    await mockPlatform(page, true);
    await mockSchemaEndpoints(page, PROJECT_ID);
    await json(page, `**/api/provision/${PROJECT_ID}`, {
      projectId: PROJECT_ID, orgId: 'org-1', databaseType: 'MYSQL', mysqlVersion: '8.4.10', tier: 'FREE',
      namespace: 'org-1-shop-mysql', status: 'ACTIVE', currentStage: 'COMPLETED', host: HOST, port: 3306,
      databaseName: 'app', createdAt: '2026-10-11T00:00:00Z', updatedAt: '2026-10-11T00:00:00Z',
    });
    if (FORCED_V2) {
      await json(page, `**/api/provision/${PROJECT_ID}/credentials`, { projectId: PROJECT_ID, engine: 'mysql', host: HOST, port: 3306, databaseName: 'app', username: 'app' });
      await json(page, `**/api/projects/${PROJECT_ID}/db-endpoint`, {
        projectId: PROJECT_ID, publicOffered: true, publicEnabled: false, available: false, host: '', port: 0, requireTls: true,
        database: 'app', username: 'app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '',
      });
    }
    // v1 prints the endpoint note on the overview card; v2 shows the same note on the panel's Connect tab.
    const endpoint = FORCED_V2 ? page.getByTestId('db-connect') : page.getByTestId('service-database-mysql-endpoint');
    await page.goto(FORCED_V2 ? `/project/${PROJECT_ID}?service=database&tab=connect` : `/project/${PROJECT_ID}`);
    await expect(endpoint).toContainText('Not reachable from the internet', { timeout: FIRST_RENDER });
    await expect(endpoint).not.toContainText('svc.cluster.local');
    // ADR 0041 decision 9: the engine-aware pages are listed, the Postgres-only ones are not.
    if (FORCED_V2) {
      await expectProjectPages(page, { shown: ['Settings', 'SQL Editor', 'Database: Tables'], hidden: ['Authentication: Users', 'Database: Roles'] });
    } else {
      await expect(page.getByTestId('nav-settings')).toBeVisible();
      await expect(page.getByTestId('nav-sql')).toBeVisible();
      await expect(page.getByTestId('nav-database')).toBeVisible();
      await expect(page.getByTestId('nav-auth')).toHaveCount(0);
    }
    await page.goto(`/project/${PROJECT_ID}/auth/users`);
    await expect(page.getByTestId('postgres-required')).toBeVisible({ timeout: FIRST_RENDER });
  });

  // EXC-586: backups on the plan, and restores to a time inside the backup window.
  test('a MySQL project restores within its backup window', async ({ page }) => {
    await loginAs(page);
    await mockPlatform(page, true);
    await mockSchemaEndpoints(page, PROJECT_ID);
    await json(page, `**/api/provision/${PROJECT_ID}`, {
      projectId: PROJECT_ID, orgId: 'org-1', databaseType: 'MYSQL', mysqlVersion: '8.4.10', tier: 'FREE',
      namespace: 'org-1-shop-mysql', status: 'ACTIVE', currentStage: 'COMPLETED', host: HOST, port: 3306,
      databaseName: 'app', backupEnabled: true, backupSchedule: '0 */6 * * *', backupRetentionDays: 7,
    });
    await json(page, `**/api/provision/${PROJECT_ID}/backup/list`, {
      backups: [{ id: '20261011-060000', timestamp: '2026-10-11T06:00:00Z', size: '', status: 'COMPLETED', type: 'SCHEDULED' }],
      backupEnabled: true, schedule: '0 */6 * * *', retentionDays: 7,
      restoreWindow: { earliest: '2026-10-11T00:00:00Z', latest: '2026-10-11T06:00:00Z' },
    });
    let requested: unknown;
    await page.route(`**/api/provision/${PROJECT_ID}/backup/restore`, (route) => {
      requested = route.request().postDataJSON();
      return route.fulfill({ status: 400, contentType: 'application/json',
        body: JSON.stringify({ error: 'point-in-time within the backup window: 2026-10-11T00:00:00Z – 2026-10-11T06:00:00Z' }) });
    });
    if (FORCED_V2) await page.route('**/api/orgs', (route) => route.fulfill({ json: [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }] }));
    await page.goto(`/project/${PROJECT_ID}/operations/backups`);
    await expect(page.getByText('20261011-060000')).toBeVisible({ timeout: FIRST_RENDER });
    if (FORCED_V2) {
      // The database panel's Backups tab restores into this project first; a new project is one radio away.
      await page.getByRole('radio', { name: /A new project/ }).check();
    } else {
      await page.getByRole('button', { name: 'Restore', exact: true }).click();
    }
    await expect(page.getByTestId('restore-window')).toContainText('Point-in-time within the backup window:');
    await expect(page.getByText(/PITR/)).toHaveCount(0);
    await page.getByLabel('New project name *').fill('shop copy');
    await page.getByLabel(/Target time/).fill('2026-10-11T09:00');
    await page.getByRole('button', { name: /Restore to Point in Time/ }).click();
    await expect.poll(() => (requested as { targetTime?: string } | undefined)?.targetTime).toBeTruthy();
    await expect(page.getByRole('alert').filter({ hasText: 'point-in-time within the backup window' })).toBeVisible();
  });
});
