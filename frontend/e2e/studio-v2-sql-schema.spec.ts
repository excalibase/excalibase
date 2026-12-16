import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// EXC-858, EXC-762: the SQL editor and the schema are views of the database panel's Data tab; their old URLs open them there.

const ORG_ROLE = { current: 'owner' };

const PROJECT = {
  projectId: 'p1', projectName: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};

const column = (name: string, over: object = {}) => ({
  name, dataType: 'integer', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1, comment: null,
  characterMaximumLength: null, numericPrecision: null, numericScale: null, ...over,
});

interface World {
  queries: string[];
  failTables: boolean;
}

async function mockWorld(page: Page, world: World) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { studio_v2: true } });
  await page.route('**/api/orgs', (route) => route.fulfill(json([{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: ORG_ROLE.current }])));
  await at('**/api/projects', []);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/schema/p1/backfills*', []);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await page.route('**/api/schema/p1/tables?*', (route) =>
    route.fulfill(world.failTables ? json({ error: 'the database is paused' }, 409) : json([
      { name: 'users', schema: 'public', type: 'BASE TABLE', comment: null },
      { name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null },
    ])));
  await page.route('**/api/schema/p1/tables/users/columns*', (route) => route.fulfill(json([column('id', { primaryKey: true }), column('email', { dataType: 'text', nullable: true })])));
  await page.route('**/api/schema/p1/tables/orders/columns*', (route) => route.fulfill(json([column('id', { primaryKey: true }), column('user_id')])));
  await page.route('**/api/schema/p1/relationships*', (route) => route.fulfill(json([
    { constraintName: 'fk_user', sourceTable: 'orders', sourceColumn: 'user_id', targetTable: 'users', targetColumn: 'id', onDelete: 'CASCADE', onUpdate: 'NO ACTION' },
  ])));
  await page.route('**/api/schema/p1/query', (route) => {
    world.queries.push(route.request().postDataJSON().query);
    return route.fulfill(json({ columns: [{ name: 'id', dataType: 'INT4' }], rows: [[1], [2], [3]] }));
  });
}

for (const [name, size] of [['desktop', { width: 1280, height: 800 }], ['phone', { width: 390, height: 800 }]] as const) {
  test.describe(`Studio v2 SQL editor and schema, ${name}`, () => {
    let world: World;

    test.beforeEach(async ({ page }) => {
      ORG_ROLE.current = 'owner';
      world = { queries: [], failTables: false };
      await page.setViewportSize(size);
    });

    test('sql: the old URL opens the editor in the panel; run a query, see the rows, find it in History', async ({ page }) => {
      await mockWorld(page, world);
      await page.goto('/project/p1/sql');
      await expect(page).toHaveURL(/service=database&tab=data&view=sql$/);
      await expect(page.getByText('Runs as the database owner')).toBeVisible();
      await page.getByLabel('Start a query from a table').selectOption('users');
      await expect(page.getByTestId('run-query-btn')).toBeEnabled();
      await page.getByTestId('run-query-btn').click();
      await expect(page.getByText('3 rows')).toBeVisible();
      expect(world.queries).toEqual(['SELECT * FROM "users" LIMIT 100;']);
      await page.getByRole('button', { name: 'History' }).click();
      await expect(page.getByRole('list', { name: 'History' }).getByRole('button', { name: 'SELECT * FROM "users" LIMIT 100;' })).toBeVisible();
    });

    test('sql: a viewer can read but not run', async ({ page }) => {
      ORG_ROLE.current = 'viewer';
      await mockWorld(page, world);
      await page.goto('/project/p1/sql');
      await expect(page.getByTestId('sql-readonly')).toContainText('Viewer');
      await expect(page.getByTestId('run-query-btn')).toBeDisabled();
      expect(world.queries).toEqual([]);
    });

    test('sql: a table list that fails shows the reason', async ({ page }) => {
      world.failTables = true;
      await mockWorld(page, world);
      await page.goto('/project/p1/sql');
      await expect(page.getByRole('alert')).toContainText('the database is paused');
    });

    test('schema: the table list shows columns and relationships', async ({ page }) => {
      await mockWorld(page, world);
      await page.goto('/project/p1/schema');
      await expect(page).toHaveURL(/service=database&tab=data&view=schema$/);
      await page.getByRole('tab', { name: 'Tables' }).click();
      const orders = page.getByRole('region', { name: 'orders' });
      await expect(orders.getByText('user_id')).toBeVisible();
      await expect(page.getByRole('region', { name: 'Relationships' })).toContainText('orders.user_id');
    });
  });
}
