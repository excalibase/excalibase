import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 1: the project shell. A canvas of services with arrowed lines, a side panel per
// service with tabs, a services rail that collapses to icons. Every test fails on any 4xx/5xx or console error.

const ORGS = [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }];
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const APP = {
  id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1.4', port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1,
  env: [{ name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: '', variable: 'DATABASE_URL' } }],
  createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z',
};
const DEPLOY = { id: 'd1', appId: 'api', projectId: 'p1', revision: 1, image: 'ghcr.io/me/api:1.4', status: 'succeeded', createdBy: '1', createdAt: '2026-10-03T00:00:00Z' };
const BUCKET = { id: 'bk1', projectId: 'p1', name: 'avatars', public: false, createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' };

// Anything the page asks for that the world does not answer is a failure, never a silent 404.
async function mockWorld(page: Page) {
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
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/schema/p1/tables*', [{ name: 'orders' }]);
  await at('**/api/schema/p1/import/runs', []);
  await at('**/api/schema/p1/tables/orders/columns*', [{ name: 'id' }]);
  await at('**/api/projects/p1/metrics-keys', []);
  await at('**/api/provision/p1/cluster', { instances: 1, synchronousReplication: false, canChange: true });
  await at('**/api/provision/p1/permissions/', { tables: [] });
  await at('**/api/orgs', ORGS);
  await mockOrgAccess(page);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/projects', []);
  await at('**/api/projects/p1/db-read-address', { projectId: 'p1', replicas: 0, canChange: true });
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/apps/', [APP]);
  await at('**/api/projects/p1/apps/api/deploys*', [DEPLOY]);
  await at('**/api/projects/p1/sites/', []);
  await at('**/api/projects/p1/storage/buckets', [BUCKET]);
  await at('**/api/projects/p1/functions', []);
  await at('**/api/projects/p1/sdk-keys/', { keys: [] });
  await at('**/api/projects/p1/containers*', []);
  await at('**/api/provision/p1/credentials', { projectId: 'p1', host: 'h', port: 5432, databaseName: 'app', username: 'excalibase_app', sslMode: 'require', connectionUrl: 'postgresql://x' });
  await at('**/api/projects/p1/db-endpoint', {
    projectId: 'p1', publicOffered: true, publicEnabled: false, available: false, host: '', port: 0, requireTls: true,
    database: 'app', username: 'excalibase_app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', canChange: true,
  });
  await at('**/api/projects/p1/db-endpoint/allowed-sources', { projectId: 'p1', access: 'unset', sources: [], max: 20, publicEnabled: false, canChange: true, callerAddress: '198.51.100.23' });
  await at('**/api/provision/p1/metrics/current', { cpuUsagePercent: 12, memoryUsagePercent: 30, diskUsageGB: 1.2, activeConnections: 4, maxConnections: 100 });
  await at('**/api/provision/p1/backup/list', { backups: [] });
  return problems;
}

test.describe('project shell and services canvas', () => {

  test('the canvas shows cards and an arrow from the app to the database, and no icon rail', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1');
    const canvas = page.getByRole('region', { name: 'Services canvas' });
    await expect(canvas).toBeVisible();
    await expect(canvas.getByRole('link')).toHaveCount(4);
    await expect(canvas.locator('[data-edge="app:api>database"]')).toHaveCount(1);
    await expect(canvas.locator('marker#canvas-arrow')).toHaveCount(1);
    await expect(page.getByTestId('icon-rail')).toHaveCount(0);
    await expect(page.getByTestId('sub-nav')).toHaveCount(0);
    await page.screenshot({ path: test.info().outputPath('canvas.png') });
    expect(problems).toEqual([]);
  });

  test('a card opens the service in a side panel; the tabs switch; the rail collapses and expands', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1');
    await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /Database/ }).click();
    const panel = page.getByRole('region', { name: 'Database panel' });
    await expect(panel).toBeVisible();
    await expect(panel.getByRole('tab')).toHaveText(['Overview', 'Connect', 'Data', 'Backups', 'Metrics', 'Logs', 'More', 'Settings']);
    await panel.getByRole('tab', { name: 'Connect' }).click();
    await expect(panel.getByRole('heading', { name: 'API: GraphQL and REST' })).toBeVisible();
    await expect(panel.getByText('https://api.example.test/p1/graphql', { exact: true })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('connect.png') });
    for (const tab of ['Backups', 'Metrics', 'Overview']) {
      await panel.getByRole('tab', { name: tab }).click();
      await expect(panel.getByRole('tab', { name: tab, selected: true })).toBeVisible();
    }
    const rail = page.getByRole('region', { name: 'Services rail' });
    await expect(rail.getByText('ghcr.io/me/api:1.4', { exact: false })).toBeVisible();
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await expect(rail.getByText('ghcr.io/me/api:1.4', { exact: false })).toHaveCount(0);
    await expect(rail.getByRole('link', { name: 'api' })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('collapsed.png') });
    await page.getByRole('button', { name: 'Expand services' }).click();
    await expect(rail.getByText('ghcr.io/me/api:1.4', { exact: false })).toBeVisible();
    await panel.getByRole('button', { name: 'Close panel' }).click();
    await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
    expect(problems).toEqual([]);
  });

  test('the old database URLs redirect into the panel', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1/database/tables');
    await expect(page).toHaveURL(/\/project\/p1\?service=database&tab=data$/);
    await expect(page.getByRole('tab', { name: 'Data', selected: true })).toBeVisible();
    await page.goto('/project/p1/containers/api');
    await expect(page).toHaveURL(/service=app%3Aapi/);
    expect(problems).toEqual([]);
  });

  test('the project tabs link every project page, Realtime and AI Tools included', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1');
    const tabs = page.getByRole('navigation', { name: 'Project' });
    await expect(tabs.getByRole('link')).toHaveText(['Services', 'Shared variables', 'Logs', 'Authentication', 'Realtime', 'AI Tools', 'Settings']);
    expect(problems).toEqual([]);
  });
});
