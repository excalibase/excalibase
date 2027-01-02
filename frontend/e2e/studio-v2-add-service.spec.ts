import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 2: the Add service dialog (a database in one step, an app in two, a bucket in one) and the
// first-API-call checklist. Every test fails on any 4xx/5xx or console error.

const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const APP = { id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1.4', port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, env: [], createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' };

interface World { apps: unknown[]; buckets: unknown[]; keys: unknown[]; origins: string[]; reads: string[]; posts: Array<{ url: string; body: string }> }

async function mockWorld(page: Page, world: World) {
  const problems: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) problems.push(`${r.status()} ${r.url()}`); });
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: () => unknown) => page.route(pattern, (route) => {
    if (route.request().method() === 'POST' || route.request().method() === 'PUT') world.posts.push({ url: route.request().url(), body: route.request().postData() ?? '' });
    return route.fulfill(json(body()));
  });
  await at('**/api/config', () => ({ deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'https://api.example.test', features: {} }));
  await at('**/api/auth/me', () => ({ id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' }));
  await at('**/api/notices/active', () => ({ notice: null }));
  await at('**/api/projects/p1/functions/runtime/status', () => ({ status: 'healthy', healthy: true }));
  await at('**/api/schema/p1/tables*', () => [{ name: 'orders', schema: 'public', type: 'table', comment: null }]);
  await at('**/api/schema/p1/tables/orders/columns*', () => [{ name: 'id' }]);
  await at('**/api/projects/p1/metrics-keys', () => []);
  await at('**/api/provision/p1/cluster', () => ({ instances: 1, synchronousReplication: false, canChange: true }));
  await at('**/api/provision/p1/permissions/', () => ({ projectId: 'p1', version: 1, tables: world.reads.map((role) => ({ table: 'public.orders', role, select: { columns: '*' } })), functions: [], functionPermissions: [] }));
  await page.route('**/api/provision/p1/permissions/tables/**', (route) => {
    world.posts.push({ url: route.request().url(), body: route.request().postData() ?? '' });
    if (route.request().method() === 'PUT') world.reads.push('anon');
    return route.fulfill(json({}));
  });
  await at('**/api/orgs', () => [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await at('**/api/orgs/org-1/members', () => []);
  await mockOrgAccess(page);
  await at('**/api/projects', () => []);
  await at('**/api/provision', () => [PROJECT]);
  await at('**/api/provision/p1', () => PROJECT);
  await at('**/api/tiers', () => [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await page.route('**/api/projects/p1/apps/', (route) => {
    if (route.request().method() === 'POST') {
      world.posts.push({ url: route.request().url(), body: route.request().postData() ?? '' });
      world.apps = [APP];
      return route.fulfill(json(APP));
    }
    return route.fulfill(json(world.apps));
  });
  await at('**/api/projects/p1/apps/api', () => APP);
  await at('**/api/projects/p1/apps/api/deploys*', () => []);
  await at('**/api/projects/p1/apps/api/deploy', () => ({ id: 'd1', appId: 'api', revision: 1, image: APP.image, status: 'pending', createdAt: '2026-10-02T00:00:00Z' }));
  await at('**/api/projects/p1/registry-credentials/', () => [{ registry: 'ghcr.io' }]);
  await at('**/api/projects/p1/app-templates/', () => [{ id: 'web', fit: { plan: 'FREE', appCpu: '250m', appMemory: '256Mi' } }]);
  await at('**/api/projects/p1/sites/', () => []);
  await page.route('**/api/projects/p1/storage/buckets', (route) => {
    if (route.request().method() === 'POST') {
      world.posts.push({ url: route.request().url(), body: route.request().postData() ?? '' });
      world.buckets = [{ id: 'b1', projectId: 'p1', name: 'avatars', public: false, createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z' }];
      return route.fulfill(json(world.buckets[0]));
    }
    return route.fulfill(json(world.buckets));
  });
  await at('**/api/projects/p1/storage/buckets/avatars/objects*', () => ({ objects: [] }));
  await at('**/api/projects/p1/functions', () => []);
  await page.route('**/api/projects/p1/sdk-keys/', (route) => {
    if (route.request().method() === 'POST') {
      world.keys = [{ id: 1, keyType: 'publishable', keyPrefix: 'abcd', name: 'web', createdAt: '2026-12-01T00:00:00Z' }];
      return route.fulfill(json({ ...(world.keys[0] as object), plaintext: 'esk_pub_live_abcd_SECRETPART' }));
    }
    return route.fulfill(json({ keys: world.keys }));
  });
  await page.route('**/api/projects/p1/cors', (route) => route.fulfill(json({ allowedOrigins: world.origins, allowWildcard: false })));
  await page.route('**/api/projects/p1/cors/origins', (route) => {
    world.origins = ['http://localhost:5173'];
    return route.fulfill(json({ allowedOrigins: world.origins, allowWildcard: false }));
  });
  await at('**/api/projects/p1/containers*', () => []);
  await at('**/api/provision/p1/credentials', () => ({ projectId: 'p1', host: 'h', port: 5432, databaseName: 'app', username: 'excalibase_app', sslMode: 'require', connectionUrl: 'postgresql://x' }));
  await at('**/api/provision/p1/metrics/current', () => ({ cpuUsagePercent: 12, memoryUsagePercent: 30, diskUsageGB: 1.2, activeConnections: 4, maxConnections: 100 }));
  await at('**/api/provision/p1/backup/list', () => ({ backups: [] }));
  await at('**/api/projects/p1/db-endpoint', () => ({ projectId: 'p1', publicOffered: true, publicEnabled: false, available: false, host: '', port: 0, requireTls: true, database: 'app', username: 'excalibase_app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', canChange: true }));
  await at('**/api/projects/p1/db-endpoint/allowed-sources', () => ({ projectId: 'p1', access: 'unset', sources: [], max: 20, publicEnabled: false, canChange: true, callerAddress: '198.51.100.23' }));
  return problems;
}

const fresh = (over: Partial<World> = {}): World => ({ apps: [], buckets: [], keys: [], origins: [], reads: [], posts: [], ...over });

test.describe('Add service and the first API call', () => {

  test('+ Add service opens the dialog; an app goes through two steps and its panel opens', async ({ page }) => {
    const world = fresh({ apps: [APP] });
    const problems = await mockWorld(page, world);
    await page.goto('/project/p1');
    await expect(page.getByRole('region', { name: 'Services canvas' })).toBeVisible();
    await page.getByRole('link', { name: '+ Add service' }).click();
    const dialog = page.getByRole('dialog', { name: 'Add a service' });
    await expect(dialog.getByRole('radio')).toHaveCount(4);
    await page.screenshot({ path: test.info().outputPath('add-service.png') });
    await dialog.getByRole('radio', { name: /App from an image/ }).check();
    await dialog.getByLabel('Name').fill('web');
    await dialog.getByRole('button', { name: 'Continue' }).click();
    const step2 = page.getByRole('dialog', { name: 'App from an image' });
    await expect(step2.getByText('Step 2 of 2')).toBeVisible();
    await step2.getByLabel('Image').fill('ghcr.io/me/web:2.0');
    await step2.getByLabel('Health check path').fill('/healthz');
    await step2.getByLabel(/Start command/).fill('node server.js');
    await step2.getByLabel('New variable name').fill('DATABASE_URL');
    await step2.getByLabel('Reference').selectOption('DATABASE_URL');
    await expect(step2.getByText('Reference · Database app › DATABASE_URL')).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('add-app.png') });
    await step2.getByRole('button', { name: 'Back', exact: true }).click();
    await expect(dialog.getByLabel('Name', { exact: true })).toHaveValue('web');
    // Step 2 stays in the page with what was typed, but is away for the keyboard and a screen reader.
    await expect(dialog.getByRole('textbox')).toHaveCount(1);
    await expect(dialog.getByRole('button', { name: 'Deploy app' })).toHaveCount(0);
    await page.getByRole('button', { name: 'Continue' }).click();
    await expect(page.getByLabel('Image', { exact: true })).toHaveValue('ghcr.io/me/web:2.0');
    await expect(page.getByLabel('Health check path')).toHaveValue('/healthz');
    await expect(page.getByLabel(/Start command/)).toHaveValue('node server.js');
    await page.getByRole('dialog').getByRole('button', { name: 'Deploy app' }).click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page).toHaveURL(/service=app%3Aapi/);
    await expect(page.getByRole('tablist', { name: 'App' })).toBeVisible();
    const sent = world.posts.find((post) => post.url.endsWith('/apps/'));
    expect(sent?.body).toContain('"args":["node","server.js"]');
    expect(sent?.body).toContain('"healthCheckPath":"/healthz"');
    expect(world.posts.some((post) => post.url.endsWith('/apps/api/deploy'))).toBe(true);
    expect(problems).toEqual([]);
  });

  test('after Back, Tab stays in the dialog while a new database password is on screen', async ({ page }) => {
    const world = fresh();
    const problems = await mockWorld(page, world);
    const bare = { ...PROJECT, noDatabase: true, canAddDatabase: true };
    const json = (body: unknown) => ({ contentType: 'application/json', body: JSON.stringify(body) });
    await page.route('**/api/provision', (route) => route.fulfill(json([bare])));
    await page.route('**/api/provision/p1', (route) => route.fulfill(json(bare)));
    await page.route('**/api/postgres/catalog', (route) => route.fulfill(json({ majors: [{ major: '17', available: true, documentDb: false }] })));
    await page.route('**/api/provision/p1/database', (route) => route.fulfill(json({ ...PROJECT, password: 'not-a-real-password' })));
    await page.goto('/project/p1?add=app');
    const dialog = page.getByRole('dialog', { name: 'Add a service' });
    await dialog.getByLabel('Name').fill('web');
    await dialog.getByRole('button', { name: 'Continue' }).click();
    await page.getByRole('button', { name: 'Back', exact: true }).click();
    await dialog.getByRole('radio', { name: /^Database/ }).check();
    await dialog.getByLabel('Engine and version').selectOption({ index: 1 });
    await dialog.getByRole('button', { name: 'Create database' }).click();
    const copy = dialog.getByRole('button', { name: 'Copy password' });
    const saved = dialog.getByRole('button', { name: "I've saved it" });
    await expect(copy).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(saved).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(copy).toBeFocused();
    expect(problems).toEqual([]);
  });

  test('Escape closes the dialog and the canvas is back; a bucket is made in one step', async ({ page }) => {
    const world = fresh({ apps: [APP] });
    const problems = await mockWorld(page, world);
    await page.goto('/project/p1?add=storage');
    const dialog = page.getByRole('dialog', { name: 'Add a service' });
    await dialog.getByLabel('Name').fill('Bad Name');
    await dialog.getByRole('button', { name: 'Create bucket' }).click();
    await expect(dialog.getByText('Use only lowercase letters, digits and hyphens.')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await page.getByRole('link', { name: '+ Add service' }).click();
    await page.getByRole('radio', { name: /Storage bucket/ }).check();
    await page.getByLabel('Name').fill('avatars');
    await page.getByRole('button', { name: 'Create bucket' }).click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page).toHaveURL(/service=storage%3Aavatars/);
    expect(world.posts.some((post) => post.url.endsWith('/storage/buckets') && post.body.includes('"name":"avatars"'))).toBe(true);
    expect(problems).toEqual([]);
  });

  test('the first-call checklist: access, key, origin; the key lands in the code', async ({ page }) => {
    const world = fresh({ apps: [APP] });
    const problems = await mockWorld(page, world);
    await page.goto('/project/p1/onboarding');
    await expect(page.getByRole('heading', { name: 'Your first API call' })).toBeVisible();
    await expect(page.getByText('Shop · 2 of 6 done')).toBeVisible();
    const tryIt = page.getByRole('complementary', { name: 'Try it' });
    await expect(tryIt.getByRole('button', { name: 'Copy snippet' })).toBeDisabled();
    await page.screenshot({ path: test.info().outputPath('onboarding-start.png') });
    await page.getByRole('button', { name: 'Save access' }).click();
    await expect(page.getByText('Shop · 3 of 6 done')).toBeVisible();
    await page.getByRole('button', { name: 'Create key' }).click();
    await expect(page.getByTestId('new-key')).toContainText('esk_pub_live_abcd_SECRETPART');
    await expect(tryIt.getByTestId('try-code')).toContainText('esk_pub_live_abcd_SECRETPART');
    await expect(tryIt.getByRole('button', { name: 'Copy snippet' })).toBeEnabled();
    await page.getByLabel('Allowed origin').fill('http://localhost:5173');
    await page.getByRole('button', { name: 'Add', exact: true }).click();
    await expect(page.getByText('Shop · 5 of 6 done')).toBeVisible();
    await expect(tryIt.getByText('Waiting for your first request…')).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('onboarding-end.png') });
    await page.getByRole('link', { name: "Skip, I'll explore on my own" }).click();
    await expect(page).toHaveURL(/\/project\/p1$/);
    expect(problems).toEqual([]);
  });
});

// EXC-1214: a project that has a database offers another one, on the page that adds it.
test('another database is offered to an admin and opens its form', async ({ page }) => {
  const world: World = { apps: [], buckets: [], keys: [], origins: [], reads: [], posts: [] };
  const problems = await mockWorld(page, world);
  const container = { id: 'prj-1', orgId: 'org-1', name: 'Shop', status: 'ACTIVE', createdAt: PROJECT.createdAt, services: [{ kind: 'database', id: 'p1', name: 'main', status: 'ACTIVE' }] };
  await page.route('**/api/projects', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify([container]) }));
  await page.route('**/api/postgres/catalog', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ majors: [{ major: '17', available: true, documentDb: false }] }) }));
  await page.goto('/project/p1');
  await page.getByRole('link', { name: '+ Add service' }).click();
  await page.getByRole('radio', { name: /Another database/ }).check();
  await page.getByRole('button', { name: 'Continue' }).click();
  await expect(page).toHaveURL(/\/projects\/prj-1\?add=database$/);
  await expect(page.getByTestId('add-database-form')).toBeVisible();
  await expect(page.getByTestId('add-database-name')).toBeVisible();
  expect(problems).toEqual([]);
});
