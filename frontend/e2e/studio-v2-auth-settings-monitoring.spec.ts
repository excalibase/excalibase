import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// EXC-858: auth settings, metrics, logs, slow queries and advisors, behind studio_v2.

const PROJECT = {
  projectId: 'p1', projectName: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};

interface World {
  calls: string[];
  logsFail: boolean;
}

async function mockWorld(page: Page, world: World) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { studio_v2: true } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await at('**/api/projects', []);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await page.route('**/api/projects/p1/auth-settings', (route) => {
    if (route.request().method() === 'PUT') {
      world.calls.push(`PUT auth-settings ${route.request().postData()}`);
      return route.fulfill(json({ siteUrl: 'https://new.example.com', requireEmailVerification: false }));
    }
    return route.fulfill(json({ siteUrl: 'https://app.example.com', requireEmailVerification: false }));
  });
  await at('**/api/provision/p1/metrics/current', { metricsAvailable: true, cpuUsageCores: 0.25, cpuLimitCores: 1, memoryUsageMB: 300, memoryLimitMB: 1024, activeConnections: 4, maxConnections: 100, healthStatus: 'HEALTHY', instanceCount: 1 });
  await at('**/api/provision/p1/metrics/history**', { metrics: [] });
  await page.route('**/api/provision/p1/logs**', (route) =>
    route.fulfill(world.logsFail ? json({ error: 'loki is down' }, 502) : json({ logs: 'INFO started\nERROR boom\n' })));
  await page.route('**/api/provision/p1/slow-queries**', (route) => {
    if (route.request().method() === 'POST') {
      world.calls.push(`POST ${new URL(route.request().url()).pathname}`);
      return route.fulfill(json({}));
    }
    return route.fulfill(json({ enabled: true, canReset: true, canEnable: true, engine: 'postgres', queries: [{ query: 'select * from orders', calls: 12, totalTimeMs: 900, meanTimeMs: 75, rows: 40 }] }));
  });
  await at('**/api/provision/p1/advisors', {
    engine: 'postgres',
    findings: [{ check: 'unused_index', category: 'performance', level: 'warning', object: 'app.items', index: 'items_a', message: 'Index items_a is never used.', fixHint: 'Drop it.', fixSql: 'DROP INDEX items_a;' }],
    checks: [],
  });
}

for (const [name, size] of [['desktop', { width: 1280, height: 800 }], ['phone', { width: 390, height: 800 }]] as const) {
  test.describe(`Studio v2 auth settings and monitoring, ${name}`, () => {
    let world: World;

    test.beforeEach(async ({ page }) => {
      world = { calls: [], logsFail: false };
      await page.setViewportSize(size);
      await mockWorld(page, world);
    });

    test('auth settings: change the site URL and save', async ({ page }) => {
      await page.goto('/project/p1/auth/settings');
      await expect(page.getByRole('heading', { level: 1, name: 'Auth settings' })).toBeVisible();
      const site = page.getByRole('textbox', { name: 'Site URL' });
      await expect(site).toHaveValue('https://app.example.com');
      await site.fill('https://new.example.com');
      await page.getByRole('button', { name: 'Save', exact: true }).click();
      await expect(page.getByTestId('auth-settings-saved')).toBeVisible();
      expect(world.calls[0]).toContain('"siteUrl":"https://new.example.com"');
    });

    test('metrics: the current numbers', async ({ page }) => {
      await page.goto('/project/p1/monitoring/metrics');
      await expect(page).toHaveURL(/service=database&tab=metrics$/);
      await expect(page.getByText('0.25 cores')).toBeVisible();
      await expect(page.getByText('300 MB')).toBeVisible();
    });

    test('logs: coloured lines, narrowed by search', async ({ page }) => {
      await page.goto('/project/p1/monitoring/logs');
      await expect(page.getByRole('heading', { level: 1, name: 'Logs' })).toBeVisible();
      await expect(page.getByText('ERROR boom')).toBeVisible();
      await page.getByRole('searchbox', { name: 'Search logs' }).fill('error');
      await expect(page.getByText('INFO started')).toHaveCount(0);
      await expect(page.getByText('ERROR boom')).toBeVisible();
    });

    test('logs: a failing load shows the reason', async ({ page }) => {
      world.logsFail = true;
      await page.goto('/project/p1/monitoring/logs');
      await expect(page.getByTestId('log-source-database')).toContainText('loki is down');
    });

    test('slow queries: statements, and reset after confirming', async ({ page }) => {
      await page.goto('/project/p1/monitoring/slow-queries');
      await expect(page.getByRole('heading', { level: 1, name: 'Slow queries' })).toBeVisible();
      await expect(page.getByText('select * from orders')).toBeVisible();
      await page.getByRole('button', { name: /Reset statistics/ }).click();
      expect(world.calls).toHaveLength(0);
      await page.getByRole('dialog').getByRole('button', { name: 'Reset' }).click();
      await expect.poll(() => world.calls).toContain('POST /api/provision/p1/slow-queries/reset');
    });

    test('advisors: findings with the suggested fix', async ({ page }) => {
      await page.goto('/project/p1/database/advisors');
      await expect(page).toHaveURL(/service=database&tab=more&view=advisors$/);
      await expect(page.getByRole('heading', { level: 3, name: 'Advisors', exact: true })).toBeVisible();
      await page.getByTestId('tab-performance').click();
      await expect(page.getByText('Index items_a is never used.')).toBeVisible();
      await expect(page.getByTestId('advisor-fix-sql')).toContainText('DROP INDEX items_a;');
    });

    test('no page scrolls sideways', async ({ page }) => {
      await page.goto('/project/p1/monitoring/slow-queries');
      await expect(page.getByText('select * from orders')).toBeVisible();
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      expect(overflow).toBeLessThanOrEqual(0);
    });
  });
}
