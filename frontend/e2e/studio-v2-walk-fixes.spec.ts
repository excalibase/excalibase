import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1035 part A: what a new guest tripped on. Each test takes its picture before it asserts, so the same
// file run against the old code leaves the "before" pictures (STUDIO_SHOTS_DIR).

const SHOTS = process.env.STUDIO_SHOTS_DIR ?? 'test-results/shots';
const PROJECT = {
  projectId: 'p1', projectName: 'desk-pg', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const APP = {
  id: 'api', projectId: 'p1', name: 'web', image: 'ghcr.io/me/web:2.0', port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE',
  version: 1, env: [], url: 'https://web-p1.apps.example.test', createdAt: '2026-10-02T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z',
};
const column = (name: string) => ({ name, dataType: 'text', nullable: true, primaryKey: name === 'id', unique: false, defaultValue: null, ordinalPosition: 1 });

interface World { projects: unknown[]; tables: string[]; posts: string[] }

async function mockWorld(page: Page, world: World) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: () => unknown) => page.route(pattern, (route) => route.fulfill(json(body())));
  await at('**/api/config', () => ({ deploymentMode: 'cloud', appHosting: true, customDomains: true, apiUrl: 'https://api.example.test', features: { credits: true } }));
  await at('**/api/auth/me', () => ({ id: '1', username: 'guest', email: 'guest@example.test', role: 'user' }));
  await at('**/api/notices/active', () => ({ notice: null }));
  await at('**/api/orgs', () => [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await mockOrgAccess(page);
  await at('**/api/orgs/org-1/credits/', () => ({
    orgId: 'org-1', balanceMicros: 0, lots: [], entries: [], burn: { perDayMicros: 0, days: [], runOutAt: null }, metering: false,
    nextExpiry: null, trial: { state: 'pending', amountMicros: 300_000_000, days: 90 }, billedIn: 'USD', termsVersion: 't1', termsUrl: '',
  }));
  await at('**/api/tiers', () => [{ tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', instances: 1, backupEnabled: true }]);
  await at('**/api/postgres/catalog', () => ({ majors: [{ major: '17', available: true, documentDb: true }] }));
  await at('**/api/projects', () => []);
  await page.route('**/api/provision', (route) => {
    if (route.request().method() === 'POST') return route.fulfill(json({ projectId: 'p1', status: 'PROVISIONING', password: 'Shown-Once-Pass-77xQ9' }, 202));
    return route.fulfill(json(world.projects));
  });
  await at('**/api/provision/p1', () => PROJECT);
  await at('**/api/provision/p1/credentials', () => ({ projectId: 'p1', host: 'h', port: 5432, databaseName: 'app', username: 'excalibase_app', sslMode: 'require', connectionUrl: 'postgresql://x' }));
  await at('**/api/projects/p1/db-endpoint', () => ({ projectId: 'p1', publicOffered: true, publicEnabled: false, available: false, host: '', port: 0, requireTls: true, database: 'app', username: 'excalibase_app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', canChange: true }));
  await at('**/api/projects/p1/db-endpoint/allowed-sources', () => ({ projectId: 'p1', access: 'unset', sources: [], max: 20, publicEnabled: false, canChange: true }));
  await at('**/api/schema/p1/backfills*', () => []);
  await page.route('**/api/schema/p1/tables?*', (route) => route.fulfill(json(world.tables.map((name) => ({ name, schema: 'public', type: 'BASE TABLE', comment: null })))));
  await at('**/api/schema/p1/tables/notes/columns*', () => [column('id'), column('body')]);
  await page.route('**/api/schema/p1/check', (route) => route.fulfill(json({})));
  await page.route(/\/api\/schema\/p1\/(query|ddl)$/, (route) => {
    world.tables = ['notes'];
    return route.fulfill(json(route.request().url().endsWith('ddl') ? { success: true } : { columns: [{ name: 'now', dataType: 'TIMESTAMPTZ' }], rows: [['2026-12-20T00:00:00Z']] }));
  });
  await at('**/api/projects/p1/sdk-keys/', () => ({ keys: [] }));
  let apps: unknown[] = [];
  await page.route('**/api/projects/p1/apps/', (route) => {
    if (route.request().method() === 'POST') { apps = [APP]; world.posts.push('create'); return route.fulfill(json(APP)); }
    return route.fulfill(json(apps));
  });
  let deploys: unknown[] = [];
  await page.route('**/api/projects/p1/apps/api/deploy', (route) => {
    world.posts.push('deploy');
    deploys = [{ id: 'd1', appId: 'api', revision: 1, image: APP.image, status: 'rolling', createdAt: '2026-10-02T00:00:00Z' }];
    return route.fulfill(json(deploys[0]));
  });
  await at('**/api/projects/p1/apps/api', () => APP);
  await at('**/api/projects/p1/apps/api/deploys*', () => deploys);
  await at('**/api/projects/p1/apps/api/certificate', () => ({ hostname: 'web-p1.apps.example.test', status: 'issuing' }));
  await at('**/api/projects/p1/apps/api/domains/', () => []);
  await at('**/api/projects/p1/registry-credentials/', () => []);
  await at('**/api/projects/p1/shared-variables/', () => ({ projectId: 'p1', valuesVisible: true, canChange: true, max: 20, variables: [] }));
  await at('**/api/projects/p1/app-templates/', () => []);
  await at('**/api/projects/p1/sites/', () => []);
  await at('**/api/projects/p1/functions', () => []);
  await at('**/api/projects/p1/functions/runtime/status', () => ({ status: 'healthy', healthy: true }));
}

for (const [device, size] of [['desktop', { width: 1366, height: 850 }], ['phone', { width: 390, height: 844 }]] as const) {
  test.describe(`what a new guest sees, ${device}`, () => {
    let world: World;
    const shot = (page: Page, name: string) => page.screenshot({ path: `${SHOTS}/${name}-${device}.png` });
    const noSideScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(size.width);

    test.beforeEach(async ({ page }) => {
      world = { projects: [PROJECT], tables: [], posts: [] };
      await page.setViewportSize(size);
      await mockWorld(page, world);
    });

    test('U3 Home and New project say the sign-up credit is on its way, and show only what is there', async ({ page }) => {
      world.projects = [];
      await page.goto('/');
      const widget = page.getByRole('region', { name: 'Credits & usage' });
      await expect(widget.getByText('Credit balance')).toBeVisible();
      await widget.scrollIntoViewIfNeeded();
      await shot(page, 'u3-home');
      await expect(widget.getByText('Your $300.00 sign-up credit is being added. It is not in the balance yet.')).toBeVisible();
      await page.goto('/provision');
      const summary = page.getByRole('complementary', { name: 'Plan summary' });
      await expect(summary.getByText('Credits left')).toBeVisible();
      await summary.scrollIntoViewIfNeeded();
      await shot(page, 'u3-new-project');
      await expect(summary.getByText('It is not in the balance yet.', { exact: false })).toBeVisible();
      await noSideScroll(page);
    });

    test('U4 closing the password without a copy asks first', async ({ page }) => {
      await page.goto('/provision');
      await page.getByLabel('Project name').fill('desk-pg');
      await page.getByLabel('Postgres version', { exact: true }).selectOption('17');
      await page.getByTestId('provision-submit').click();
      await expect(page.getByTestId('otp-password')).toBeVisible();
      await page.getByRole('button', { name: "I've saved it" }).click();
      await page.waitForTimeout(500);
      await shot(page, 'u4-close');
      await expect(page.getByRole('dialog', { name: 'Close without a copy?' })).toBeVisible();
      await page.getByRole('button', { name: 'Cancel' }).click();
      await expect(page.getByTestId('otp-password')).toBeVisible();
    });

    test('U8 U9 U10 a run shows its answer on screen and the new table in the list', async ({ page }) => {
      await page.goto('/project/p1?service=database&tab=data&view=sql');
      await expect(page.getByTestId('run-query-btn')).toBeEnabled();
      await shot(page, 'u9-editor');
      const editor = page.getByTestId('sql-editor').locator('.cm-content');
      await editor.click();
      await page.keyboard.press('ControlOrMeta+A');
      await page.keyboard.type('create table notes (id int, body text)');
      await page.keyboard.press('ControlOrMeta+Enter');
      await expect(page.getByTestId('query-results')).toBeAttached();
      await page.waitForTimeout(800);
      await shot(page, 'u8-u10-after-run');
      await expect(page.getByTestId('query-results')).toBeInViewport();
      await expect(page.getByTestId('sql-editor-v2-page').locator('option', { hasText: 'notes' })).toHaveCount(1);
      await expect(editor).toBeFocused();
      await noSideScroll(page);
    });

    test('U11 the GraphQL example asks for the table the person made', async ({ page }) => {
      world.tables = ['notes'];
      await page.goto('/project/p1?service=database&tab=connect');
      const code = page.getByTestId('connect-code');
      await expect(code).toContainText('/api/v1/notes');
      await page.waitForTimeout(800);
      await code.evaluate((node) => node.closest('pre')?.scrollIntoView({ block: 'center' }));
      await shot(page, 'u11-connect');
      await expect(code).toContainText('{ publicNotes { id body } }');
      await expect(page.getByTestId('graphql-name-hint')).toBeVisible();
      await noSideScroll(page);
    });

    test('U17 DocumentDB without a version asks for a Postgres version', async ({ page }) => {
      await page.goto('/provision');
      await page.getByLabel('Project name').fill('docs');
      await page.locator('label', { has: page.getByRole('radio', { name: 'DocumentDB' }) }).click();
      await page.getByTestId('provision-submit').click();
      const error = page.getByTestId('version-error');
      await expect(error).toBeVisible();
      await error.evaluate((node) => node.scrollIntoView({ block: 'center' }));
      await shot(page, 'u17-documentdb');
      await expect(error).toHaveText('Choose a Postgres version for DocumentDB.');
    });

    test('U19 "Deploy app" deploys the app', async ({ page }) => {
      await page.goto('/project/p1?add=app');
      await page.getByLabel('Name').fill('web');
      await page.getByRole('button', { name: 'Continue' }).click();
      await page.getByLabel('Image', { exact: true }).fill('ghcr.io/me/web:2.0');
      await page.getByRole('button', { name: 'Deploy app' }).click();
      await expect(page.getByRole('dialog')).toHaveCount(0);
      await expect(page.getByTestId('app-deploys')).toBeVisible();
      await page.waitForTimeout(800);
      await page.getByTestId('app-deploys').evaluate((node) => node.scrollIntoView());
      await shot(page, 'u19-after-deploy-app');
      expect(world.posts).toEqual(['create', 'deploy']);
      await expect(page.getByText('No deploys yet.', { exact: false })).toHaveCount(0);
    });

    test('U21 an address whose certificate is still being issued says so', async ({ page }) => {
      await page.route('**/api/projects/p1/apps/', (route) => route.fulfill({ contentType: 'application/json', body: JSON.stringify([APP]) }));
      await page.goto('/project/p1?service=app%3Aapi&tab=settings');
      const address = page.getByTestId('address-issuing');
      await expect(address).toContainText('Certificate being issued');
      await expect(page.getByRole('link', { name: APP.url })).toHaveCount(0);
      await page.waitForTimeout(800);
      await address.evaluate((node) => node.scrollIntoView({ block: 'center' }));
      await shot(page, 'u21-address');
      await expect(page.getByTestId('host-certificate-wait')).toBeVisible();
      await noSideScroll(page);
    });
  });
}
