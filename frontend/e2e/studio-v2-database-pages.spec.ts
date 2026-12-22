import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 8: the database pages with no tab of their own (extensions, roles, RLS, triggers, types, documents, Mongo users,
// indexes, functions, advisors, migrations, snapshots) live in the database panel's More tab.
// Every test fails on any 4xx/5xx or console error.

const SHOTS = process.env.SHOTS_DIR;
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', backupRetentionDays: 7, deletionProtection: false,
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const TABLES = [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }];

async function mockWorld(page: Page, project: Record<string, unknown> = PROJECT) {
  const problems: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) problems.push(`${r.status()} ${r.url()}`); });
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'https://api.example.test', features: {} });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await at('**/api/orgs/org-1/members', [{ userId: 'ana', username: 'Ana', email: 'ana@test.com', role: 'developer' }]);
  await mockOrgAccess(page);
  await at('**/api/provision', [project]);
  await at('**/api/projects', []);
  await at('**/api/provision/p1/major-upgrade', { engine: 'POSTGRESQL', deploymentMode: 'k8s', currentVersion: '16', targets: ['17'], supported: true, reason: '', blockers: [], downtime: 'The database is offline for a few minutes.', latest: null });
  await at('**/api/provision/p1', project);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  for (const kind of ['apps/', 'sites/', 'functions', 'containers*']) await at(`**/api/projects/p1/${kind}`, []);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/schema/p1/tables*', TABLES);
  await at('**/api/schema/p1/tables/orders/indexes*', [{ name: 'orders_pkey', tableName: 'orders', columns: ['id'], unique: true, type: 'btree' }]);
  await at('**/api/schema/p1/tables/orders/columns*', [{ name: 'id', dataType: 'integer', nullable: false, primaryKey: true }]);
  await at('**/api/schema/p1/extensions*', [{ name: 'pgcrypto', installedVersion: '1.3', defaultVersion: '1.3', schema: 'public', comment: 'crypto', canDisable: true }, { name: 'plpgsql', installedVersion: '1.0', defaultVersion: '1.0', schema: 'pg_catalog', comment: null, canDisable: false }, { name: 'postgis', installedVersion: null, defaultVersion: '3.4', schema: null, comment: null }]);
  await at('**/api/schema/p1/roles*', [{ name: 'reporting', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1 }]);
  await at('**/api/schema/p1/policies*', [{ name: 'own_rows', table: 'orders', command: 'SELECT', roles: 'public', using: 'owner_id = 1', withCheck: null, permissive: true }]);
  await at('**/api/schema/p1/triggers*', [{ name: 'touch', table: 'orders', schema: 'public', event: 'UPDATE', timing: 'BEFORE', forEachRow: true, function: 'set_updated', enabled: true }]);
  await at('**/api/schema/p1/types*', [{ name: 'mood', schema: 'public', type: 'enum', values: ['happy', 'sad'] }]);
  await at('**/api/schema/p1/functions*', [{ name: 'total', schema: 'public', language: 'sql', returnType: 'numeric', argTypes: 'integer', volatility: 'STABLE', definition: 'SELECT 1' }]);
  await at('**/api/provision/p1/permissions/', { tables: [], functions: [], functionPermissions: [] });
  await at('**/api/provision/p1/migrations', [{ id: 'm1', projectId: 'p1', version: 'V1', name: 'init', sql: 'x', status: 'APPLIED', appliedAt: '2026-12-01T10:00:00Z', executionTimeMs: 12, checksum: 'abcdef1234567890', appliedBy: 'ana' }]);
  await at('**/api/provision/p1/metrics/current', { cpuUsagePercent: 12, memoryUsagePercent: 30, diskUsageGB: 1.2, activeConnections: 4, maxConnections: 100 });
  await at('**/api/provision/p1/backup/list', { backups: [] });
  await at('**/api/provision/p1/cluster', { projectId: 'p1', tier: 'FREE', orgTier: 'FREE', storageSize: '10Gi', storageStart: '10Gi', storageLimit: '10Gi', storageUsedBytes: null, canChange: true, instances: 1, maxCopies: 0, readLoginOffered: false, synchronousReplication: false, parameters: {}, tunableParameters: ['work_mem'] });
  await at('**/api/provision/p1/advisors', { performance: [], security: [], skipped: [] });
  return problems;
}

const VIEWS: [string, string, string][] = [
  ['indexes', 'Indexes', 'indexes-page'], ['functions', 'Functions', 'functions-page'], ['triggers', 'Triggers', 'triggers-page'],
  ['types', 'Types', 'types-page'], ['extensions', 'Extensions', 'extensions-page'], ['roles', 'Roles', 'roles-page'],
  ['rls', 'Row-level security', 'rls-page'], ['migrations', 'Migrations', 'migrations-page'], ['snapshots', 'Snapshots', 'snapshots-page'],
];
const panelAt = (view: string) => `/project/p1?service=database&tab=more&view=${view}`;

test.describe('database pages in the panel', () => {

  for (const [view, title, testId] of VIEWS) {
    test(`${view}: opens in the More tab, shell and rail intact, no failed request`, async ({ page }) => {
      const problems = await mockWorld(page);
      await page.goto(panelAt(view));
      const panel = page.getByRole('region', { name: 'Database panel' });
      await expect(panel.getByRole('tab', { name: 'More', selected: true })).toBeVisible();
      await expect(panel.getByTestId(testId)).toBeVisible();
      await expect(panel.getByRole('heading', { level: 3, name: title, exact: true })).toBeVisible();
      await expect(panel.getByRole('navigation', { name: 'More database pages' }).getByRole('link', { name: title, exact: true })).toHaveAttribute('aria-current', 'page');
      expect(await page.getByRole('heading', { level: 1 }).count()).toBe(1);
      await expect(page.getByTestId('icon-rail')).toHaveCount(0);
      if (SHOTS) await page.screenshot({ path: `${SHOTS}/more-${view}.png`, fullPage: true });
      expect(problems).toEqual([]);
    });
  }

  test('the old URLs open the same view', async ({ page }) => {
    const problems = await mockWorld(page);
    for (const [path, view] of [['database/roles', 'roles'], ['operations/migrations', 'migrations'], ['database/advisors', 'advisors']]) {
      await page.goto(`/project/p1/${path}`);
      await expect(page).toHaveURL(new RegExp(`tab=more&view=${view}`));
      await expect(page.getByRole('navigation', { name: 'More database pages' }).locator('a[aria-current=page]')).toBeVisible();
    }
    expect(problems).toEqual([]);
  });

  test('the shell opens the panel, reaches More from the tabs, switches pages and collapses the rail', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1');
    await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /Database/ }).click();
    const panel = page.getByRole('region', { name: 'Database panel' });
    await panel.getByRole('tab', { name: 'More' }).click();
    await expect(panel.getByTestId('indexes-page')).toBeVisible();
    await panel.getByRole('navigation', { name: 'More database pages' }).getByRole('link', { name: 'Roles' }).click();
    await expect(panel.getByTestId('roles-page')).toBeVisible();
    await panel.getByRole('tab', { name: 'Settings' }).click();
    await expect(panel.getByRole('tab', { name: 'Settings', selected: true })).toBeVisible();
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await page.getByRole('button', { name: 'Expand services' }).click();
    expect(problems).toEqual([]);
  });

  test('extensions: Disable only where the project can, and enabling sends the name', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto(panelAt('extensions'));
    await expect(page.getByRole('button', { name: 'Disable pgcrypto' })).toBeVisible();
    await expect(page.getByTestId('ext-plpgsql')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Disable plpgsql' })).toHaveCount(0);
    const sent = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/api/schema/p1/extensions'));
    await page.getByRole('button', { name: 'Enable postgis' }).click();
    expect((await sent).postDataJSON()).toEqual({ name: 'postgis' });
    expect(problems).toEqual([]);
  });

  test('dropping a role asks first, then sends the delete', async ({ page }) => {
    const problems = await mockWorld(page);
    const deletes: string[] = [];
    await page.route('**/api/schema/p1/roles/reporting', (route) => { deletes.push(route.request().method()); return route.fulfill({ status: 200, contentType: 'application/json', body: '{}' }); });
    await page.goto(panelAt('roles'));
    await page.getByRole('button', { name: 'Drop role reporting' }).click();
    expect(deletes).toEqual([]);
    await page.getByRole('dialog').getByRole('button', { name: 'Drop role' }).click();
    await expect.poll(() => deletes).toEqual(['DELETE']);
    expect(problems).toEqual([]);
  });

  test('a MySQL project is offered only indexes, functions and advisors', async ({ page }) => {
    const problems = await mockWorld(page, { ...PROJECT, databaseType: 'MYSQL', mysqlVersion: '8.4', postgresVersion: undefined });
    await page.goto(panelAt('roles'));
    await expect(page.getByText(/PostgreSQL/).first()).toBeVisible();
    const links = page.getByRole('navigation', { name: 'More database pages' }).getByRole('link');
    await expect(links).toHaveText(['Indexes', 'Functions', 'Advisors']);
    expect(problems.filter((p) => !p.includes('/api/schema/'))).toEqual([]);
  });
});
