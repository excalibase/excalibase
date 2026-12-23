import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1140: a row-level security policy is built on a Visual tab or written as JSON.

test.describe.configure({ timeout: 90_000 });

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

const openForm = async (page: Page) => {
  await page.goto('/project/p1/database/rls');
  await page.getByRole('button', { name: 'New policy' }).click({ timeout: 45_000 });
  return page.getByRole('form', { name: 'New policy' });
};

test('build a condition, edit the policy as JSON, switch back and create it', async ({ page }) => {
  const problems = await mockWorld(page);
  let sent: unknown;
  await page.route('**/api/schema/p1/policies', (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    sent = route.request().postDataJSON();
    return route.fulfill({ status: 201, contentType: 'application/json', body: '{"status":"created"}' });
  });
  const form = await openForm(page);
  await form.getByLabel('Policy name').fill('own_orders');
  await form.getByLabel('Table').selectOption('orders');
  const using = form.getByRole('group', { name: 'USING builder' });
  await using.getByRole('button', { name: 'Add condition' }).click();
  await using.getByLabel('Value type').selectOption('user');
  await expect(form.getByLabel('USING expression')).toHaveValue('"id" = current_user');
  await page.screenshot({ path: test.info().outputPath('visual.png') });

  await form.getByRole('tab', { name: 'JSON' }).click();
  const area = form.getByRole('textbox', { name: 'Policy' });
  await area.fill((await area.inputValue()).replace('"ALL"', '"SELECT"'));
  await form.getByRole('tab', { name: 'Visual' }).click();
  await expect(form.getByLabel('Command')).toHaveValue('SELECT');
  await form.getByRole('button', { name: 'Create policy' }).click();
  await expect.poll(() => sent).toMatchObject({ name: 'own_orders', table: 'orders', command: 'SELECT', using: '"id" = current_user' });
  expect(problems).toEqual([]);
});

test('the builder fits a 390 px screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockWorld(page);
  const form = await openForm(page);
  await form.getByRole('group', { name: 'USING builder' }).getByRole('button', { name: 'Add group' }).click();
  expect(await form.evaluate((node) => node.scrollWidth - node.clientWidth)).toBeLessThanOrEqual(0);
  await page.screenshot({ path: test.info().outputPath('phone.png'), fullPage: true });
});
