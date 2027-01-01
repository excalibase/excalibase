import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 3: the database panel's Data tab (tables, row editor, SQL editor, schema, API access),
// Backups, Metrics and Logs. Every test fails on any 4xx/5xx or console error.

const ORGS = [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }];
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', backupRetentionDays: 14, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const COLUMNS = [
  { name: 'id', dataType: 'int4', nullable: false, primaryKey: true, unique: true, defaultValue: "nextval('orders_id_seq')", ordinalPosition: 1, comment: null },
  { name: 'item', dataType: 'text', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 2, comment: null },
  { name: 'amount', dataType: 'numeric', nullable: true, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 3, comment: null },
];
const ROWS = {
  columns: [{ name: 'id', dataType: 'int4' }, { name: 'item', dataType: 'text' }, { name: 'amount', dataType: 'numeric' }],
  rows: [[1, 'coffee', '3.50'], [2, 'book', '12.00'], [3, 'laptop', '899.99']],
  totalCount: 3,
};
const PERMISSIONS = { projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables: [{ table: 'public.orders', role: 'user', select: { filter: {}, columns: '*' } }] };
const BACKUPS = {
  backupEnabled: true, schedule: '0 2 * * *', retentionDays: 14,
  backups: [{ id: 'b1', timestamp: '2026-10-03T02:00:00Z', status: 'COMPLETED', type: 'SCHEDULED', sizeBytes: 2048 }],
};
const CURRENT = {
  metricsAvailable: true, unavailableReason: null, healthStatus: 'HEALTHY', cpuUsageCores: 0.25, cpuLimitCores: 2, instanceCount: 1,
  memoryUsageMB: 512, memoryLimitMB: 2048, storageLimit: '10Gi', databaseSizeBytes: 2048, activeConnections: 3, maxConnections: 50,
};
const HISTORY = {
  projectId: 'p1', totalPoints: 2,
  metrics: [
    { metricsAvailable: true, timestamp: '2026-10-02T01:00:00Z', cpuUsagePercent: 10, memoryUsagePercent: 20, diskUsagePercent: 5, activeConnections: 2 },
    { metricsAvailable: true, timestamp: '2026-10-02T01:01:00Z', cpuUsagePercent: 30, memoryUsagePercent: 25, diskUsagePercent: 6, activeConnections: 3 },
  ],
};
const LOGS = '2026-10-02 LOG: checkpoint complete\n2026-10-02 ERROR: relation "x" does not exist\n';
const SLOW = { enabled: true, canReset: true, canEnable: true, engine: 'postgres', queries: [{ query: 'select * from orders', calls: 12, totalTimeMs: 900, meanTimeMs: 75, rows: 40 }] };

interface World {
  problems: string[];
  patches: unknown[];
  posts: string[];
}

// Anything the page asks for that the world does not answer is a failure, never a silent 404.
async function mockWorld(page: Page): Promise<World> {
  const world: World = { problems: [], patches: [], posts: [] };
  page.on('console', (m) => { if (m.type() === 'error') world.problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => world.problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) world.problems.push(`${r.status()} ${r.url()}`); });
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'https://api.example.test', features: {} });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/orgs', ORGS);
  await mockOrgAccess(page);
  await at('**/api/projects', []);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/schema/p1/backfills*', []);
  await at('**/api/schema/p1/import/runs', []);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/apps/', []);
  await at('**/api/projects/p1/sites/', []);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions', []);
  await at('**/api/projects/p1/containers*', []);
  await at('**/api/projects/p1/metrics-keys', []);
  await at('**/api/provision/p1/cluster', { instances: 1, synchronousReplication: false, canChange: true });
  await at('**/api/schema/p1/tables?*', [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }, { name: 'customers', schema: 'public', type: 'BASE TABLE', comment: null }]);
  await at('**/api/schema/p1/tables/orders/columns*', COLUMNS);
  await at('**/api/schema/p1/tables/customers/columns*', COLUMNS.slice(0, 2));
  await at('**/api/schema/p1/relationships*', []);
  await at('**/api/schema/p1/tables/orders/rows*', ROWS);
  await page.route('**/api/schema/p1/tables/orders/rows', async (route) => {
    const request = route.request();
    if (request.method() === 'PATCH') { world.patches.push(request.postDataJSON()); return route.fulfill(json({})); }
    if (request.method() === 'GET') return route.fulfill(json(ROWS));
    return route.fulfill(json({}));
  });
  await page.route('**/api/schema/p1/check', (route) => route.fulfill(json({ advice: [] })));
  await page.route('**/api/schema/p1/query', (route) => {
    world.posts.push('query');
    return route.fulfill(json({ columns: [{ name: 'n', dataType: 'int4' }], rows: [[1]], command: 'SELECT', affectedRows: 1 }));
  });
  await at('**/api/provision/p1/permissions/', PERMISSIONS);
  await at('**/api/provision/p1/backup/list', BACKUPS);
  await at('**/api/projects/p1/sdk-keys/', { keys: [] });
  await at('**/api/provision/p1/metrics/current', CURRENT);
  await at('**/api/provision/p1/metrics/history*', HISTORY);
  await at('**/api/provision/p1/slow-queries/**', SLOW);
  await at('**/api/provision/p1/logs*', { logs: LOGS });
  await at('**/api/provision/p1/credentials', { projectId: 'p1', host: 'h', port: 5432, databaseName: 'app', username: 'excalibase_app', sslMode: 'require', connectionUrl: 'postgresql://x' });
  await at('**/api/provision/p1/log-drains*', []);
  return world;
}

const panelOf = (page: Page) => page.getByRole('region', { name: 'Database panel' });

test.describe('database panel: Data tab', () => {

  test('the tables, a row opened in the side editor and saved with only what changed', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=database&tab=data');
    const panel = panelOf(page);
    await expect(panel.getByText('public · 2 tables')).toBeVisible();
    await panel.getByRole('link', { name: 'orders' }).click();
    await expect(panel.getByTestId('row-count')).toHaveText('3 rows');
    await expect(panel.getByText('API: user can read')).toBeVisible();
    await expect(panel.getByText('anon: no access')).toBeVisible();
    await expect(panel.getByTestId('page-range')).toHaveText('1–3 of 3');
    await page.screenshot({ path: test.info().outputPath('data-table.png') });
    await panel.getByTestId('grid-row-1').click();
    const editor = panel.getByRole('complementary', { name: 'Edit row' });
    await expect(editor.getByText('Edit row 2')).toBeVisible();
    await expect(editor.getByLabel(/^id/)).toBeDisabled();
    await editor.getByLabel(/^item/).fill('novel');
    await page.screenshot({ path: test.info().outputPath('data-edit-row.png') });
    await editor.getByRole('button', { name: 'Save' }).click();
    await expect(editor).toHaveCount(0);
    expect(world.patches).toEqual([{ pk: { column: 'id', value: '2' }, data: { item: 'novel' } }]);
    expect(world.problems).toEqual([]);
  });

  for (const [name, size] of [['a small window', { width: 1400, height: 620 }], ['a phone', { width: 390, height: 700 }]] as const) {
    test(`the buttons of a new row are in the window, and no field hides under them, on ${name}`, async ({ page }) => {
      await page.setViewportSize(size);
      await mockWorld(page);
      await page.goto('/project/p1?service=database&tab=data&table=orders');
      await panelOf(page).getByRole('button', { name: 'Insert row' }).click();
      const editor = panelOf(page).getByRole('complementary', { name: 'Insert row' });
      const insert = editor.getByRole('button', { name: 'Insert', exact: true });
      await editor.getByRole('textbox').first().focus();
      await expect(insert).toBeInViewport({ ratio: 1 });
      const fields = await editor.getByRole('textbox').count();
      for (let i = 1; i < fields; i += 1) await page.keyboard.press('Tab');
      await expect(editor.getByRole('textbox').last()).toBeFocused();
      const [field, bar] = [await editor.getByRole('textbox').last().boundingBox(), await insert.boundingBox()];
      expect(field!.y + field!.height).toBeLessThanOrEqual(bar!.y);
      await expect(insert).toBeInViewport({ ratio: 1 });
    });
  }

  test('ticking rows swaps Sort for Export and Delete', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=database&tab=data&table=orders');
    const panel = panelOf(page);
    await panel.getByRole('checkbox', { name: 'Select all rows' }).check();
    await expect(panel.getByText('3 selected')).toBeVisible();
    await expect(panel.getByRole('button', { name: 'Export' })).toBeVisible();
    await expect(panel.getByLabel('Sort by')).toHaveCount(0);
    await page.screenshot({ path: test.info().outputPath('data-bulk.png') });
    await panel.getByRole('checkbox', { name: 'Select all rows' }).uncheck();
    await expect(panel.getByLabel('Sort by')).toBeVisible();
    expect(world.problems).toEqual([]);
  });

  test('SQL editor, Schema and API access open in the tab, and the rail collapses and expands', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=database&tab=data&table=orders');
    const panel = panelOf(page);
    await panel.getByRole('link', { name: 'SQL editor' }).click();
    await expect(panel.getByText('API access rules do not apply')).toBeVisible();
    await panel.getByTestId('run-query-btn').click();
    await expect(panel.getByText(/1 row/).first()).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('data-sql.png') });
    await panel.getByRole('link', { name: 'Schema' }).click();
    await expect(panel.getByRole('button', { name: 'Diagram' }).or(panel.getByRole('tab', { name: 'Diagram' }))).toBeVisible();
    await panel.getByRole('link', { name: 'API access' }).click();
    await expect(panel.getByRole('checkbox', { name: 'orders user read' })).toBeChecked();
    await expect(panel.getByRole('checkbox', { name: 'orders anon read' })).not.toBeChecked();
    await expect(panel.getByRole('button', { name: 'Save rules' })).toBeDisabled();
    await page.screenshot({ path: test.info().outputPath('data-api-access.png') });
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await expect(page.getByRole('region', { name: 'Services rail' }).getByRole('link', { name: 'Database' })).toBeVisible();
    await page.getByRole('button', { name: 'Expand services' }).click();
    expect(world.problems).toEqual([]);
  });

  test('the old URLs land in the panel: tables, SQL editor, schema, permissions, backups, metrics', async ({ page }) => {
    const world = await mockWorld(page);
    const cases: [string, RegExp][] = [
      ['/project/p1/database/tables', /service=database&tab=data$/],
      ['/project/p1/sql', /service=database&tab=data&view=sql$/],
      ['/project/p1/schema', /service=database&tab=data&view=schema$/],
      ['/project/p1/database/tables/public/orders/permissions', /service=database&tab=data&view=api&table=orders$/],
      ['/project/p1/operations/backups', /service=database&tab=backups$/],
      ['/project/p1/monitoring/metrics', /service=database&tab=metrics$/],
    ];
    for (const [from, to] of cases) {
      await page.goto(from);
      await expect(page).toHaveURL(to);
      await expect(panelOf(page)).toBeVisible();
    }
    expect(world.problems).toEqual([]);
  });
});

test.describe('database panel: Backups, Metrics, Logs', () => {

  test('Backups: the schedule, the list and the restore card', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=database&tab=backups');
    const panel = panelOf(page);
    await expect(panel.getByText('Nightly backups at 02:00 UTC')).toBeVisible();
    await expect(panel.getByText(/Backups are kept for 14 days/)).toBeVisible();
    await expect(panel.getByRole('button', { name: 'Back up now' })).toBeEnabled();
    await expect(panel.getByRole('columnheader')).toHaveText(['When', 'Type', 'Result', 'Size', '']);
    await panel.getByRole('button', { name: 'Restore b1' }).click();
    await expect(panel.getByText(/Restoring from backup b1/)).toBeVisible();
    await expect(panel.getByRole('button', { name: "Replace this project's data" })).toBeDisabled();
    await panel.getByLabel(/Type p1 to confirm/).fill('p1');
    await expect(panel.getByRole('button', { name: "Replace this project's data" })).toBeEnabled();
    await page.screenshot({ path: test.info().outputPath('backups.png') });
    expect(world.problems).toEqual([]);
  });

  test.describe('in a browser on Vietnam time', () => {
    test.use({ timezoneId: 'Asia/Ho_Chi_Minh' });
    test('a refused restore names its times as the field takes them, and the time typed goes out as the moment named', async ({ page }) => {
      const world = await mockWorld(page);
      const asked: string[] = [];
      await page.route('**/api/provision/p1/backup/restore', (route) => {
        asked.push(route.request().postDataJSON().targetTime);
        return route.fulfill({ status: 400, json: { error: 'no backup was taken before 2027-01-01T09:33:03Z; restore to a later point' } });
      });
      await page.goto('/project/p1?service=database&tab=backups');
      const panel = panelOf(page);
      await panel.getByLabel(/Type p1 to confirm/).fill('p1');
      const field = panel.getByLabel(/^Target Time/);
      await field.fill('2027-01-01T16:00:00');
      await panel.getByRole('button', { name: "Replace this project's data" }).click();
      await expect(panel.getByRole('alert')).toHaveText('no backup was taken before 1/1/2027, 4:33:03 PM GMT+7; restore to a later point');
      await field.fill('2027-01-01T16:33:03');
      await panel.getByRole('button', { name: "Replace this project's data" }).click();
      await expect.poll(() => asked).toEqual(['2027-01-01T09:00:00.000Z', '2027-01-01T09:33:03.000Z']);
      // The browser notes each refused answer; nothing else went wrong.
      expect(world.problems.filter((problem) => !problem.includes('400'))).toEqual([]);
    });
  });

  test('Metrics: four charts, then Performance with the slow statements', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=database&tab=metrics');
    const panel = panelOf(page);
    for (const title of ['CPU', 'Memory', 'Storage', 'Connections']) await expect(panel.getByRole('img', { name: `${title} over time` })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('metrics.png') });
    await panel.getByRole('button', { name: 'Performance' }).click();
    await expect(panel.getByText('select * from orders')).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('metrics-performance.png') });
    expect(world.problems).toEqual([]);
  });

  test('Logs: level filter and live tail', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=database&tab=logs');
    const panel = panelOf(page);
    await expect(panel.getByText('2 lines')).toBeVisible();
    await expect(panel.getByText('Live tail is off')).toBeVisible();
    await panel.getByLabel('Level').selectOption('Error');
    await expect(panel.getByText('1 line', { exact: true })).toBeVisible();
    await expect(panel.getByText(/checkpoint complete/)).toHaveCount(0);
    await panel.getByRole('switch', { name: 'Live tail' }).check();
    await expect(panel.getByText('Live tail is on')).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('logs.png') });
    expect(world.problems).toEqual([]);
  });
});
