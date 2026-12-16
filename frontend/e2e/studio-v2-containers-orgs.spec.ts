import { test, expect, type Page } from '@playwright/test';
import { loginAs, FORCED_V2, mockOrgAccess } from './helpers';

// EXC-762 PR 9: containers, templates, pipeline, edit, sites, edge functions, organizations, the project container page and the
// older-style v2 pages (users, activity, slow queries, logs) on the canvas. Every test fails on any 4xx/5xx or console error.

const SHOTS = process.env.SHOTS_DIR;
const NOW = '2026-12-01T10:00:00Z';
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', backupRetentionDays: 7, deletionProtection: false, createdAt: NOW, updatedAt: NOW,
};
const APP = { id: 'a1', projectId: 'p1', name: 'web', image: 'ghcr.io/acme/web:1.4.0', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 2, url: 'https://web.p1.example.test', createdAt: NOW, updatedAt: NOW };
const DEPLOY = { id: 'd1', appId: 'a1', projectId: 'p1', revision: 3, image: APP.image, status: 'succeeded', createdBy: 'ana', createdAt: NOW };
const SITE = { id: 's1', projectId: 'p1', name: 'marketing', url: 'https://marketing.p1.example.test', liveDeployId: 'sd1', createdAt: NOW, updatedAt: NOW };
const TEMPLATE = {
  id: 'redis', name: 'Redis', summary: 'A cache', description: 'In-memory store', catalog: false, needsPrivateNetwork: false, needsDatabase: false,
  apps: [{ name: 'redis', image: 'redis:7', port: 6379, internal: true, internalPorts: [6379], env: [] }],
  fit: { plan: 'FREE', appsNeeded: 1, appsHeld: 0, appsAllowed: 3, appCpu: '0.25', appMemory: '256Mi', diskBytes: 0, diskCapBytes: 0, refusals: [], privateNetworkOn: false, canTurnOnPrivateNetwork: true, databaseReady: true },
};

export interface World { problems: string[] }

async function mockWorld(page: Page, opts: { role?: string; orgs?: unknown[] } = {}): Promise<string[]> {
  const problems: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) problems.push(`${r.status()} ${r.url()}`); });
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'https://api.example.test', features: { studio_v2: true, projectcontainers: true, functions: true, queryactivity: true } });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  await at(/\/api\/orgs(\?.*)?$/ as unknown as string, opts.orgs ?? [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: opts.role ?? 'owner' }]);
  await mockOrgAccess(page, opts.role ?? 'owner');
  await at('**/api/orgs/org-1', { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' });
  await at('**/api/orgs/org-1/members', [{ userId: '1', username: 'admin', email: 'admin@test.com', role: 'owner' }]);
  await at('**/api/orgs/org-1/invites', []);
  await at('**/api/projects/p1/db-read-address', { projectId: 'p1', replicas: 0, canChange: true });
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi', maxStorageSize: '10Gi', maxApps: 3 }]);
  await at('**/api/projects/p1/apps/', [APP]);
  await at('**/api/projects/p1/apps/a1', APP);
  await at('**/api/projects/p1/apps/a1/deploys*', [DEPLOY]);
  await at('**/api/projects/p1/apps/a1/logs*', { lines: [{ ts: NOW, text: 'listening on :8080' }] });
  await at('**/api/projects/p1/registry-credentials/', [{ registry: 'ghcr.io' }]);
  await at('**/api/projects/p1/app-templates/', [TEMPLATE]);
  await at('**/api/projects/p1/sites/', [SITE]);
  await at('**/api/projects/p1/sites/limits', { maxSites: 3, maxDeployBytes: 52428800, maxFiles: 5000, maxFileBytes: 10485760, maxDeploysPerHour: 20 });
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions', []);
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/projects/p1/functions/secrets', []);
  await at('**/api/projects', [{ id: 'p1', orgId: 'org-1', name: 'Shop', services: [{ kind: 'database', id: 'p1', name: 'Shop', status: 'ACTIVE' }, { kind: 'app', id: 'a1', name: 'web', status: 'ACTIVE' }] }]);
  await at('**/api/provision/p1/metrics/current', { cpuUsagePercent: 12, memoryUsagePercent: 30, diskUsageGB: 1.2, activeConnections: 4, maxConnections: 100 });
  await at('**/api/provision/p1/credentials', { projectId: 'p1', host: 'db.internal', port: 5432, databaseName: 'app', username: 'excalibase_app', sslMode: 'require', connectionUrl: 'postgresql://excalibase_app:x@db.internal:5432/app' });
  await at('**/api/projects/p1/db-endpoint', { projectId: 'p1', publicOffered: true, publicEnabled: false, available: false, host: '', port: 0, requireTls: true, database: 'app', username: 'excalibase_app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', internal: { host: 'db.internal', port: 5432 }, canChange: true });
  await at('**/api/projects/p1/db-endpoint/allowed-sources', { projectId: 'p1', access: 'unset', sources: [], max: 20, publicEnabled: false, canChange: true, callerAddress: '198.51.100.23' });
  await at('**/api/projects/p1/sdk-keys/', { keys: [] });
  await at('**/api/projects/p1/sites/s1/deploys', []);
  await at('**/api/provision/p1/cluster', { projectId: 'p1', tier: 'FREE', orgTier: 'FREE', storageSize: '10Gi', storageStart: '10Gi', storageLimit: '10Gi', storageUsedBytes: null, canChange: true, instances: 1, maxCopies: 0, readLoginOffered: false, synchronousReplication: false, parameters: {}, tunableParameters: ['work_mem'] });
  await at('**/api/provision/p1/backup/list', { backups: [] });
  await at('**/api/schema/p1/tables*', []);
  await at('**/api/projects/p1/end-users/*', { users: [{ id: 1, email: 'ana@example.test', role: 'authenticated', allowedRoles: ['authenticated', 'admin'] }, { id: 2, email: '', role: 'anon', allowedRoles: ['anon'], isGuest: true }], total: 2 });
  await at('**/api/provision/p1/activity/', { engine: 'postgresql', total: 1, canCancel: true, canExplain: true, locks: [], sessions: [{ pid: 42, backendStart: NOW, role: 'app', state: 'active', durationMs: 1800, statement: 'select * from orders', statementAvailable: true }] });
  await at('**/api/provision/p1/slow-queries/*', { engine: 'postgresql', enabled: true, sort: 'total', canReset: true, canEnable: true, queries: [{ query: 'select * from orders where id = $1', calls: 120, totalTimeMs: 5400, meanTimeMs: 45, rows: 120 }] });
  await at('**/api/provision/p1/logs*', { lines: [{ ts: NOW, level: 'info', msg: 'checkpoint complete' }] });
  return problems;
}

async function shot(page: Page, name: string) {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, fullPage: true });
}

test.describe('PR 9 pages on the canvas', () => {
  test.beforeEach(() => { test.skip(!FORCED_V2, 'needs STUDIO_FORCE_V2=1'); });

  const PAGES: [string, string, string, string][] = [
    ['containers', '/project/p1/containers', 'containers-page', 'Containers'],
    ['templates', '/project/p1/containers/templates', 'container-templates-page', 'Templates'],
    ['pipeline', '/project/p1/containers/a1/pipeline', 'container-pipeline-page', 'web pipeline'],
    ['edit', '/project/p1/containers/a1/edit', 'container-form-page', 'Edit web'],
    ['sites', '/project/p1/sites', 'sites-page', 'Sites'],
    ['edge-functions', '/project/p1/edge-functions', 'edge-functions-page', 'Deploy a function'],
    ['orgs', '/orgs', 'orgs-page', 'Organizations'],
    ['org', '/orgs/org-1', 'org-projects-page', 'Acme'],
    ['project-container', '/projects/p1', 'project-container-page', 'Shop'],
    ['auth-users', '/project/p1/auth/users', 'auth-users-page', 'Users'],
    ['activity', '/project/p1/monitoring/activity', 'query-activity-page', 'Running queries'],
    ['slow-queries', '/project/p1/monitoring/slow-queries', 'slow-queries-page', 'Slow queries'],
    ['logs', '/project/p1/monitoring/logs', 'log-explorer-page', 'Logs'],
  ];

  for (const [name, url, testId, title] of PAGES) {
    test(`${name}: one h1, tokens only, shell intact, no failed request`, async ({ page }) => {
      const problems = await mockWorld(page);
      await page.goto(url);
      await expect(page.getByTestId(testId)).toBeVisible();
      await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
      await expect(page.getByRole('heading', { level: 1 })).toHaveText(title);
      await expect(page.getByTestId('icon-rail')).toHaveCount(0);
      await shot(page, name);
      expect(problems).toEqual([]);
    });
  }

  test('the shell opens a service panel, switches tabs and collapses the rail from the containers page', async ({ page }) => {
    const problems = await mockWorld(page);
    await page.goto('/project/p1/containers');
    await page.getByRole('navigation').getByRole('link', { name: 'Services' }).click();
    await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /Database/ }).click();
    const panel = page.getByRole('region', { name: 'Database panel' });
    await expect(panel.getByRole('tab', { name: 'Overview', selected: true })).toBeVisible();
    // The panel re-renders while its first reads arrive, so a click that lands then is tried again.
    await expect(async () => {
      await panel.getByRole('tab', { name: 'Connect' }).click();
      await expect(panel.getByRole('tab', { name: 'Connect', selected: true })).toBeVisible({ timeout: 1500 });
    }).toPass();
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await page.getByRole('button', { name: 'Expand services' }).click();
    expect(problems).toEqual([]);
  });

  test('deploying a function sends the files, then points at the Functions panel', async ({ page }) => {
    const problems = await mockWorld(page);
    const posts: unknown[] = [];
    await page.route('**/api/projects/p1/functions', (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      posts.push(route.request().postDataJSON());
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ id: 'greet', projectId: 'p1', name: 'Greeter', files: [], active: true, version: 1, createdAt: NOW, updatedAt: NOW }) });
    });
    await page.goto('/project/p1/edge-functions');
    await page.getByLabel('ID (slug)').fill('greet');
    await page.getByLabel('Display name').fill('Greeter');
    await page.getByRole('button', { name: 'Deploy', exact: true }).click();
    await expect(page.getByTestId('deploy-done')).toContainText('Greeter');
    expect(posts).toEqual([expect.objectContaining({ id: 'greet', name: 'Greeter' })]);
    await page.getByRole('link', { name: 'Open it in the Functions panel' }).click();
    await expect(page.getByRole('region', { name: 'Functions panel' })).toBeVisible();
    expect(problems).toEqual([]);
  });

  test('creating an organization validates the slug, posts, and opens the new organization', async ({ page }) => {
    const problems = await mockWorld(page);
    const posts: unknown[] = [];
    await page.route(/\/api\/orgs$/, (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      posts.push(route.request().postDataJSON());
      return route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify({ id: 'org-1', name: 'Beta', slug: 'beta', tier: 'FREE', ownerId: '1', role: 'owner' }) });
    });
    await page.goto('/orgs?new=1');
    await page.getByLabel('Name').fill('Beta');
    await expect(page.getByLabel('Slug')).toHaveValue('beta');
    await page.getByRole('button', { name: 'Create', exact: true }).click();
    await expect(page).toHaveURL(/\/orgs\/org-1$/);
    expect(posts).toEqual([{ name: 'Beta', slug: 'beta' }]);
    expect(problems).toEqual([]);
  });

  test('a failed organizations read is an error with Try again, not an empty list', async ({ page }) => {
    await mockWorld(page);
    let fail = true;
    await page.route(/\/api\/orgs$/, (route) => (fail
      ? route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: 'platform database unavailable' }) })
      : route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify([{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]) })));
    await page.goto('/orgs');
    await expect(page.getByTestId('orgs-page').getByRole('alert')).toContainText('platform database unavailable');
    await expect(page.getByText('No organizations yet.')).toHaveCount(0);
    fail = false;
    await page.getByRole('button', { name: 'Try again' }).click();
    await expect(page.getByRole('link', { name: /Acme/ })).toBeVisible();
  });

  test('on a phone no page scrolls sideways', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 800 });
    const problems = await mockWorld(page);
    for (const [, url, testId] of PAGES) {
      await page.goto(url);
      await expect(page.getByTestId(testId)).toBeVisible();
      const overflow = await page.evaluate(() => {
        const wide = (el: Element | null) => (el ? el.scrollWidth - el.clientWidth : 0);
        return Math.max(wide(document.scrollingElement), wide(document.querySelector('main')));
      });
      expect(overflow, url).toBeLessThanOrEqual(0);
    }
    expect(problems).toEqual([]);
  });

  // EXC-555: a function that answers 401 must show as its answer, not sign the developer out.
  test("a function's 401 is shown as its answer in the Functions panel and keeps the developer signed in", async ({ page }) => {
    const problems = await mockWorld(page);
    const hello = { id: 'hello', projectId: 'p1', name: 'Hello function', files: [{ path: 'index.ts', content: 'x' }], active: true, version: 1, createdAt: NOW, updatedAt: NOW };
    await page.route('**/api/projects/p1/functions', (route) => (route.request().method() === 'GET'
      ? route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify([hello]) }) : route.fallback()));
    await page.route('**/api/projects/p1/functions/hello/logs', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ logs: [] }) }));
    await page.route('**/api/projects/p1/functions/hello/invoke', (route) => route.fulfill({
      status: 401,
      headers: { 'X-Excalibase-Function-Response': '1', 'Access-Control-Expose-Headers': 'X-Excalibase-Function-Response' },
      body: 'nope',
    }));
    await page.goto('/project/p1?service=functions&tab=functions');
    await page.getByRole('button', { name: 'Invoke', exact: true }).click();
    await expect(page.getByTestId('invoke-result')).toHaveText(/401[\s\S]*nope/);
    await expect(page).toHaveURL(/service=functions/);
    expect(problems.filter((p) => !p.includes('/invoke') && !p.includes('401'))).toEqual([]);
  });
});
