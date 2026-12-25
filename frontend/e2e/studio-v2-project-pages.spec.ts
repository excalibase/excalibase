import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 7: the project-level pages (Settings, API keys, API, Vault, AI tools, Realtime, Performance,
// Requests, Alerts) on the canvas. Every test fails on any 4xx/5xx or console error.

const SHOTS = process.env.SHOTS_DIR;
const ORGS = [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }];
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', backupRetentionDays: 7, deletionProtection: false,
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};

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
  await at('**/api/orgs', ORGS);
  await mockOrgAccess(page);
  await at('**/api/projects', []);
  await at('**/api/projects/p1/auth-providers', { providers: [] });
  await at('**/api/projects/p1/auth-hooks', { secretSet: false, canChange: true, hooks: [] });
  await at('**/api/projects/p1/db-read-address', { projectId: 'p1', replicas: 0, canChange: true });
  await at('**/api/provision/p1/replicas/', { replicas: [] });
  await at('**/api/provision/p1/major-upgrade', { engine: 'POSTGRESQL', deploymentMode: 'k8s', currentVersion: '16', targets: ['17'], supported: true, reason: '', blockers: [], downtime: 'The database is offline for a few minutes.', latest: null });
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  for (const kind of ['apps/', 'sites/', 'functions', 'containers*']) await at(`**/api/projects/p1/${kind}`, []);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/projects/p1/metrics-keys', []);
  await at('**/api/schema/p1/tables*', [{ name: 'orders' }]);
  await at('**/api/schema/p1/tables/orders/columns*', [{ name: 'id' }]);
  await at('**/api/projects/p1/sdk-keys/', { keys: [{ id: 7, keyPrefix: 'abc12345', keyType: 'publishable', name: 'web app', createdAt: '2026-10-01T00:00:00Z' }] });
  await at('**/api/projects/p1/cors', { allowedOrigins: [], allowWildcard: false, canChange: true });
  await at('**/api/projects/p1/db-endpoint', { projectId: 'p1', publicOffered: true, publicEnabled: false, available: false, host: '', port: 0, requireTls: true, database: 'app', username: 'excalibase_app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', canChange: true });
  await at('**/api/projects/p1/db-endpoint/allowed-sources', { projectId: 'p1', access: 'unset', sources: [], max: 20, publicEnabled: false, canChange: true, callerAddress: '198.51.100.23' });
  await at('**/api/provision/p1/credentials', { projectId: 'p1', host: 'h', port: 5432, databaseName: 'app', username: 'excalibase_app', sslMode: 'require', connectionUrl: 'postgresql://x' });
  await at('**/api/provision/p1/cluster', { projectId: 'p1', tier: 'FREE', orgTier: 'FREE', storageSize: '10Gi', storageStart: '10Gi', storageLimit: '10Gi', storageUsedBytes: null, canChange: true, instances: 1, maxCopies: 0, readLoginOffered: false, synchronousReplication: false, parameters: {}, tunableParameters: ['work_mem'] });
  await at('**/api/projects/p1/app-network', { projectId: 'p1', privateNetwork: false, applied: false, canChange: true });
  await at('**/api/projects/p1/shared-variables/', { projectId: 'p1', valuesVisible: true, canChange: true, max: 50, variables: [] });
  await at('**/api/provision/p1/permissions/', { tables: [] });
  await at('**/api/vault/status', { initialized: true, sealed: false });
  await at('**/api/auth/tokens', []);
  await at('**/api/provision/p1/secrets', { paths: ['projects/p1/credentials/app'] });
  await at('**/api/projects/p1/realtime/tables', [{ schema: 'public', table: 'orders', enabled: true }, { schema: 'public', table: 'users', enabled: false }]);
  await at('**/api/projects/p1/ai-activity**', { calls: [] });
  await at('**/api/provision/p1/performance/summary', { available: true, cacheHitRatio: 99.4, activeConnections: 3, totalConnections: 12, databaseSize: '48 MB', slowQueryCount: 2, avgQueryTimeMs: 12.5 });
  await at('**/api/provision/p1/performance/top-queries*', []);
  await at('**/api/provision/p1/performance/wait-events', []);
  await at('**/api/provision/p1/requests*', { projectId: 'p1', range: '1h', from: '2026-10-25T09:00:00Z', to: '2026-10-25T10:00:00Z', stepSeconds: 60, points: [], totals: [] });
  await at('**/api/alerts/project/p1', [{ id: 'a1', projectId: 'p1', severity: 'WARNING', message: 'CPU high', metric: 'cpu_usage', timestamp: '2026-10-25T09:00:00Z', resolved: false }]);
  await at('**/api/projects/p1/auth-settings', { siteUrl: 'https://app.example.com', requireEmailVerification: false });
  await at('**/api/provision/p1/metrics/current', { cpuUsagePercent: 12, memoryUsagePercent: 30, diskUsageGB: 1.2, activeConnections: 4, maxConnections: 100 });
  await at('**/api/provision/p1/backup/list', { backups: [] });
  return problems;
}

const PAGES: [string, string, string][] = [
  ['settings', 'Settings', 'settings-page'],
  ['api-keys', 'API keys', 'sdk-keys-page'],
  ['api', 'API', 'api-info-page'],
  ['vault', 'Secrets', 'vault-page'],
  ['ai-tools', 'Connect your AI tool', 'connect-ai-tool-page'],
  ['realtime', 'Realtime', 'realtime-page'],
  ['monitoring/performance', 'Performance', 'performance-page'],
  ['monitoring/requests', 'Requests', 'requests-page'],
  ['monitoring/alerts', 'Alerts', 'alerts-page'],
  ['auth/settings', 'Auth settings', 'auth-settings-page'],
];

test.describe('project pages on the canvas', () => {

  for (const [path, title, testId] of PAGES) {
    test(`${path}: one h1, the page in the project shell, no failed request`, async ({ page }) => {
      const problems = await mockWorld(page);
      await page.goto(`/project/p1/${path}`);
      await expect(page.getByRole('heading', { level: 1, name: title, exact: true })).toBeVisible();
      await expect(page.getByTestId(testId)).toBeVisible();
      await expect(page.getByRole('navigation', { name: 'Project' })).toBeVisible();
      await expect(page.getByTestId('icon-rail')).toHaveCount(0);
      expect(await page.getByRole('heading', { level: 1 }).count()).toBe(1);
      if (SHOTS) await page.screenshot({ path: `${SHOTS}/${path.replace('/', '-')}.png`, fullPage: true });
      expect(problems).toEqual([]);
    });
  }

  test('the shell still opens a service panel, switches tabs and collapses the rail', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1');
    await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /Database/ }).click();
    const panel = page.getByRole('region', { name: 'Database panel' });
    await panel.getByRole('tab', { name: 'Settings' }).click();
    await expect(panel.getByRole('tab', { name: 'Settings', selected: true })).toBeVisible();
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await page.getByRole('button', { name: 'Expand services' }).click();
    await page.goto('/project/p1/settings');
    await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible();
    expect(problems).toEqual([]);
  });

  test('Realtime: a switch turns a table on', async ({ page }) => {
    const problems = await mockWorld(page);
    const puts: string[] = [];
    await page.route('**/api/projects/p1/realtime/tables/public/users', (route) => { puts.push(route.request().method()); return route.fulfill({ status: 200, contentType: 'application/json', body: '{}' }); });
    await page.goto('/project/p1/realtime');
    await page.getByRole('switch', { name: 'public.users' }).click();
    await expect.poll(() => puts).toEqual(['PUT']);
    expect(problems).toEqual([]);
  });

  test('API keys: generating a key shows it once, and leaving asks first', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.route('**/api/projects/p1/sdk-keys/', (route) => (route.request().method() === 'POST'
      ? route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify({ id: 9, keyPrefix: 'new', keyType: 'publishable', name: 'ci', createdAt: '2026-10-01T00:00:00Z', plaintext: 'esk_pub_live_new_PLAINTEXT' }) })
      : route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ keys: [] }) })));
    await page.goto('/project/p1/api-keys');
    await page.getByLabel('Key name').fill('ci');
    await page.getByRole('button', { name: 'Generate key' }).click();
    await expect(page.getByLabel('New key')).toHaveValue('esk_pub_live_new_PLAINTEXT');
    const asked: string[] = [];
    page.on('dialog', (d) => { asked.push(d.message()); void d.dismiss(); });
    await page.getByRole('navigation', { name: 'Project' }).getByRole('link', { name: 'Settings' }).click();
    await expect.poll(() => asked.length).toBeGreaterThan(0);
    await expect(page.getByLabel('New key')).toBeVisible();
    expect(problems).toEqual([]);
  });
});

// A page's vertical spacing once pushed the dim layer down, leaving the top of the header bright.
test('the dim layer behind a dialog covers the whole window', async ({ page }) => {
  await mockWorld(page);
  await page.goto('/project/p1/api-keys');
  await page.getByRole('button', { name: 'Revoke' }).first().click();
  await expect(page.getByRole('dialog')).toBeVisible();
  const box = await page.getByTestId('modal-backdrop').boundingBox();
  expect(box).toMatchObject({ x: 0, y: 0, ...page.viewportSize() });
});
