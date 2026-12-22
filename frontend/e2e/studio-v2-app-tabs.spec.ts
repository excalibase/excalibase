import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess, SHOTS_DIR } from './helpers';

// EXC-762 PR 4: the app, site, storage and functions panels of the project shell, and the services rail.
// Every test fails on any 4xx/5xx or console error; a route the page asks for that is not mocked is a 404, so it fails too.

const ORGS = [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }];
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const APP = {
  id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1.4', env: [
    { name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'app', variable: 'DATABASE_URL' } },
    { name: 'API_KEY', kind: 'secret', secret: { path: 'p', key: 'API_KEY' } },
    { name: 'LOG_LEVEL', kind: 'literal', value: 'info' },
  ], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 4, url: 'https://api.example.app', internalPorts: [],
  createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z',
};
const SITE = { id: 'web', projectId: 'p1', name: 'web', hostname: 'web.excalibase.app', url: 'https://web.excalibase.app', spaFallback: true, kind: 'static', liveDeployId: 'sd1', createdBy: '1', createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' };
const BUCKET = { id: 'bk1', projectId: 'p1', name: 'avatars', public: false, createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' };
const DEPLOYS = [
  { id: 'd3', appId: 'api', projectId: 'p1', revision: 3, image: 'ghcr.io/me/api:1.5', status: 'failed', failureReason: 'ImagePullBackOff', source: 'api', createdBy: 'ci', createdAt: '2026-10-05T00:00:00Z' },
  { id: 'd2', appId: 'api', projectId: 'p1', revision: 2, image: 'ghcr.io/me/api:1.4', status: 'succeeded', createdBy: 'admin', createdAt: '2026-10-04T00:00:00Z' },
  { id: 'd1', appId: 'api', projectId: 'p1', revision: 1, image: 'ghcr.io/me/api:1.3', status: 'succeeded', createdBy: 'admin', createdAt: '2026-10-03T00:00:00Z' },
];
const SITE_DEPLOYS = [
  { id: 'sd2', siteId: 'web', projectId: 'p1', status: 'FAILED', failureReason: 'the upload was incomplete', fileCount: 1, totalBytes: 10, spaFallback: true, createdBy: '1', createdByName: 'admin', createdAt: '2026-10-05T00:00:00Z', live: false },
  { id: 'sd1', siteId: 'web', projectId: 'p1', status: 'SUCCEEDED', fileCount: 4, totalBytes: 2048, spaFallback: true, createdBy: '1', createdByName: 'admin', createdAt: '2026-10-04T00:00:00Z', live: true },
];
const FUNCTIONS = [{ id: 'hello', projectId: 'p1', name: 'hello', files: [{ path: 'index.ts', content: 'x' }], active: true, version: 2, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' }];
const OBJECTS = { objects: [
  { id: 'o1', bucketId: 'bk1', key: 'logo.png', size: 2048, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' },
  { id: 'o2', bucketId: 'bk1', key: 'docs/a.pdf', size: 4096, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' },
] };

interface World { problems: string[]; posts: Array<{ url: string; body: string | null }>; tokenSecret: string }

async function mockWorld(page: Page): Promise<World> {
  const world: World = { problems: [], posts: [], tokenSecret: 'exs_one_time_secret_value' };
  page.on('console', (m) => { if (m.type() === 'error') world.problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => world.problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) world.problems.push(`${r.status()} ${r.url()}`); });
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'https://api.example.test', features: { s3: true, customdomains: true } });
  await at('**/api/auth/me', { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', ORGS);
  await at('**/api/orgs/org-1/members', []);
  await mockOrgAccess(page);
  await at('**/api/projects', []);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/apps/', [APP]);
  await at('**/api/projects/p1/apps/api', APP);
  await at('**/api/projects/p1/apps/api/deploys*', DEPLOYS);
  await at('**/api/projects/p1/apps/api/domains/', []);
  await at('**/api/projects/p1/apps/api/certificate', { status: 'none' });
  await at('**/api/projects/p1/apps/api/logs*', { lines: [] });
  await at('**/api/projects/p1/apps/api/builds*', []);
  await at('**/api/projects/p1/apps/api/git', { connected: false });
  await at('**/api/projects/p1/shared-variables/', { projectId: 'p1', valuesVisible: true, canChange: true, max: 20, variables: [{ name: 'REGION' }] });
  await at('**/api/projects/p1/registry-credentials/', [{ registry: 'ghcr.io' }]);
  await at('**/api/projects/p1/sites/', [SITE]);
  await at('**/api/projects/p1/sites/web', SITE);
  await at('**/api/projects/p1/sites/web/deploys', SITE_DEPLOYS);
  await at('**/api/projects/p1/sites/web/domains', []);
  await at('**/api/projects/p1/sites/web/git', { connected: false });
  await at('**/api/projects/p1/sites/web/builds', []);
  await at('**/api/projects/p1/sites/limits', { maxSites: 3, maxDeployBytes: 104857600, maxFiles: 5000, maxFileBytes: 26214400, maxDeploysPerHour: 20, maxCustomDomains: 3 });
  await page.route('**/api/projects/p1/sites/web/tokens', (route) => {
    if (route.request().method() === 'POST') {
      world.posts.push({ url: route.request().url(), body: route.request().postData() });
      return route.fulfill(json({ id: 't1', name: 'gha', tokenPrefix: 'exs_one', token: world.tokenSecret, createdAt: '2026-10-06T00:00:00Z', expiresAt: '2027-01-06T00:00:00Z' }));
    }
    return route.fulfill(json([]));
  });
  await at('**/api/projects/p1/storage/buckets', [BUCKET]);
  await at('**/api/projects/p1/storage/buckets/avatars/objects*', OBJECTS);
  await at('**/api/projects/p1/storage/s3-keys', { keys: [{ id: 'k1', name: 'rclone', accessKeyId: 'EXCA0001', buckets: ['avatars'], read: true, write: true, delete: false, createdAt: '2026-10-01T00:00:00Z' }], endpoint: 'https://s3.example.test', region: 'auto' });
  await at('**/api/projects/p1/functions', FUNCTIONS);
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/projects/p1/functions/hello/logs', { logs: [{ level: 'info', msg: 'hello invoked', ts: 1760000000000 }] });
  await at('**/api/projects/p1/functions/secrets', [{ key: 'STRIPE_KEY' }]);
  await at('**/api/projects/p1/functions/egress*', { hosts: [] });
  await at('**/api/projects/p1/metrics-keys', []);
  await at('**/api/provision/p1/cluster', { instances: 1, synchronousReplication: false, canChange: true });
  return world;
}

const cards = (page: Page) => page.getByRole('list', { name: 'Services' });
const shot = (page: Page, name: string) => page.screenshot({ path: `${SHOTS_DIR}/pr4-${name}.png` });

test.describe('Studio v2 app, site, storage and functions panels', () => {
  test('the app panel: Deploys, Variables, Metrics, Logs and Settings open without a failing request', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1');
    await cards(page).getByRole('link', { name: /api/ }).click();
    const tabs = page.getByRole('tablist', { name: 'App' });
    await expect(tabs.getByRole('tab')).toHaveText(['Deploys', 'Variables', 'Metrics', 'Logs', 'Settings']);
    const table = page.getByRole('table').first();
    await expect(table.getByRole('row')).toHaveCount(4);
    await expect(table).toContainText('Failed');
    await expect(page.getByRole('button', { name: 'Roll back revision 1' })).toBeVisible();
    await shot(page, 'app-deploys');
    await page.getByRole('button', { name: 'Roll back revision 1' }).click();
    await expect(page.getByRole('dialog')).toContainText('Runs revision 1 again with the variables it had. Secret variables and references use their current value. To use the current variables, use Deploy.');
    await shot(page, 'app-rollback');
    await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
    await tabs.getByRole('tab', { name: 'Variables' }).click();
    await expect(page.getByRole('table', { name: 'Variables' })).toContainText('Reference: app → DATABASE_URL');
    await expect(page.getByRole('table', { name: 'Variables' })).not.toContainText('Reveal');
    await expect(page.getByRole('form', { name: 'Add a variable' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Shared variables' })).toBeVisible();
    await shot(page, 'app-variables');
    await tabs.getByRole('tab', { name: 'Metrics' }).click();
    await expect(page.getByRole('tabpanel')).toContainText(/metrics/i);
    await tabs.getByRole('tab', { name: 'Logs' }).click();
    await expect(page.getByRole('tabpanel')).toBeVisible();
    await tabs.getByRole('tab', { name: 'Settings' }).click();
    await expect(page.getByRole('form', { name: 'App settings' })).toBeVisible();
    await expect(page.getByText(/Pulls from ghcr\.io with the project's saved login/)).toBeVisible();
    await expect(page.getByRole('button', { name: 'Delete app' })).toBeDisabled();
    await expect(page.getByTestId('app-internal-address')).toHaveText('http://api');
    await expect(page.getByRole('checkbox', { name: 'Persistent disk' })).toBeVisible();
    await shot(page, 'app-settings');
    expect(world.problems).toEqual([]);
  });

  test('adding a secret variable sends the version and the write-only secret, and shows no value after', async ({ page }) => {
    const world = await mockWorld(page);
    const calls: string[] = [];
    await page.route('**/api/projects/p1/apps/api', (route) => {
      if (route.request().method() === 'PATCH') {
        calls.push(`PATCH if-match=${route.request().headers()['if-match']}`);
        return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(APP) });
      }
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(APP) });
    });
    await page.route('**/api/projects/p1/apps/api/secrets/NEW_TOKEN', (route) => { calls.push(`PUT ${route.request().postData()}`); return route.fulfill({ status: 200, contentType: 'application/json', body: '{}' }); });
    await page.goto('/project/p1?service=app:api&tab=variables');
    const form = page.getByRole('form', { name: 'Add a variable' });
    await form.getByLabel('Name').fill('NEW_TOKEN');
    await form.getByLabel('Value', { exact: true }).fill('s3cret-value');
    await form.getByRole('button', { name: 'Add variable' }).click();
    await expect.poll(() => calls.length).toBe(2);
    expect(calls).toContain('PATCH if-match=4');
    expect(calls.some((c) => c.startsWith('PUT') && c.includes('s3cret-value'))).toBe(true);
    await expect(form.getByLabel('Value', { exact: true })).toHaveValue('');
    await expect(page.locator('body')).not.toContainText('s3cret-value');
    expect(world.problems).toEqual([]);
  });

  test('the site panel: Deploys & access and Settings', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1');
    await cards(page).getByRole('link', { name: /web/ }).click();
    const tabs = page.getByRole('tablist', { name: 'Site' });
    await expect(tabs.getByRole('tab')).toHaveText(['Deploys & access', 'Settings']);
    await expect(page.getByText(/The newer deploy failed, so visitors still see this one/)).toBeVisible();
    await expect(page.getByRole('table', { name: 'Deploys' })).toContainText('the upload was incomplete. The previous version stays live.');
    await shot(page, 'site-deploys');
    await tabs.getByRole('tab', { name: 'Settings' }).click();
    await expect(page.getByText('Routing', { exact: true })).toBeVisible();
    await shot(page, 'site-settings');
    expect(world.problems).toEqual([]);
  });

  test('a deploy token is shown once: Escape and Close wait until Done', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=site:web&tab=deploys');
    await page.getByLabel('Deploy token name').fill('gha');
    await page.getByRole('button', { name: 'Create token' }).click();
    await expect(page.getByText(world.tokenSecret)).toBeVisible();
    await page.getByRole('tab', { name: 'Deploys & access' }).focus();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('tablist', { name: 'Site' })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Close panel' })).toBeDisabled();
    await page.getByRole('tab', { name: 'Settings' }).click();
    await page.getByRole('tab', { name: 'Deploys & access' }).click();
    await expect(page.getByText(world.tokenSecret)).toBeVisible();
    await page.getByRole('button', { name: 'Done' }).click();
    await expect(page.getByText(world.tokenSecret)).toHaveCount(0);
    await page.getByRole('button', { name: 'Close panel' }).click();
    await expect(page.getByRole('tablist', { name: 'Site' })).toHaveCount(0);
    expect(world.problems).toEqual([]);
  });

  test('the storage panel: Objects, Access and Settings', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1');
    await cards(page).getByRole('link', { name: /avatars/ }).click();
    const tabs = page.getByRole('tablist', { name: 'Storage' });
    await expect(tabs.getByRole('tab')).toHaveText(['Objects', 'Access', 'Settings']);
    await expect(page.getByTestId('panel-status')).toHaveText('Private');
    await expect(page.getByRole('table', { name: 'Objects' })).toContainText('logo.png');
    await page.getByRole('button', { name: 'docs/' }).click();
    await expect(page.getByRole('table', { name: 'Objects' })).toContainText('a.pdf');
    await shot(page, 'storage-objects');
    await tabs.getByRole('tab', { name: 'Access' }).click();
    await expect(page.getByText('https://s3.example.test/avatars')).toBeVisible();
    await expect(page.getByRole('table', { name: 'Keys for this bucket' })).toContainText('EXCA0001');
    await shot(page, 'storage-access');
    await tabs.getByRole('tab', { name: 'Settings' }).click();
    await expect(page.getByRole('group', { name: 'Who can read objects' })).toBeVisible();
    await shot(page, 'storage-settings');
    expect(world.problems).toEqual([]);
  });

  test('the functions panel: list, detail, recent logs, secrets', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=functions');
    await expect(page.getByRole('table', { name: 'Functions' })).toContainText('hello');
    await expect(page.getByText('https://api.example.test/functions/v1/p1/hello')).toBeVisible();
    await expect(page.getByText('hello invoked')).toBeVisible();
    await expect(page.getByText('STRIPE_KEY')).toBeVisible();
    await shot(page, 'functions');
    await page.getByRole('button', { name: 'Add secret' }).click();
    await expect(page.getByRole('tab', { name: 'Secrets' })).toHaveAttribute('aria-selected', 'true');
    expect(world.problems).toEqual([]);
  });

  test('the services rail collapses to icons and expands again, and a panel stays open through it', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=app:api&tab=deploys');
    await expect(page.getByRole('tablist', { name: 'App' })).toBeVisible();
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await expect(page.getByRole('button', { name: 'Expand services' })).toBeVisible();
    await expect(page.getByRole('tablist', { name: 'App' })).toBeVisible();
    await shot(page, 'rail-collapsed');
    await page.getByRole('button', { name: 'Expand services' }).click();
    await expect(page.getByRole('button', { name: 'Collapse services' })).toBeVisible();
    expect(world.problems).toEqual([]);
  });

  test('old tab links land on the tab that holds that content now', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=app:api&tab=overview');
    await expect(page.getByRole('tab', { name: 'Deploys', selected: true })).toBeVisible();
    await expect(page.getByTestId('app-live-state')).toBeVisible();
    await page.goto('/project/p1?service=site:web&tab=overview');
    await expect(page.getByRole('tab', { name: 'Deploys & access', selected: true })).toBeVisible();
    await expect(page.getByText('Publish a new version')).toBeVisible();
    await page.goto('/project/p1?service=site:web&tab=variables');
    await expect(page.getByRole('tab', { name: 'Settings', selected: true })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Routing' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Variables' })).toBeVisible();
    expect(world.problems).toEqual([]);
  });

  test('leaving a panel that shows a one-time token asks first: declined stays, accepted goes', async ({ page }) => {
    const world = await mockWorld(page);
    await page.goto('/project/p1?service=site:web&tab=deploys');
    await page.getByLabel('Deploy token name').fill('gha');
    await page.getByRole('button', { name: 'Create token' }).click();
    await expect(page.getByText(world.tokenSecret)).toBeVisible();
    const asked: string[] = [];
    page.once('dialog', (dialog) => { asked.push(dialog.message()); void dialog.dismiss(); });
    await cards(page).getByRole('link', { name: /api/ }).click();
    await expect.poll(() => asked.length).toBe(1);
    expect(asked[0]).toContain('shown once');
    await expect(page.getByText(world.tokenSecret)).toBeVisible();
    await expect(page).toHaveURL(/service=site/);
    page.once('dialog', (dialog) => { void dialog.dismiss(); });
    await page.getByRole('link', { name: '+ Add service' }).click();
    await expect(page).not.toHaveURL(/add=/);
    page.once('dialog', (dialog) => { void dialog.accept(); });
    await cards(page).getByRole('link', { name: /api/ }).click();
    await expect(page).toHaveURL(/service=app/);
    await expect(page.getByText(world.tokenSecret)).toHaveCount(0);
    expect(world.problems).toEqual([]);
  });
});
