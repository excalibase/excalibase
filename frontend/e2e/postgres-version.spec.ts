import { test, expect, Page } from '@playwright/test';
import { loginAs, mockInstances, mockSchemaEndpoints } from './helpers';

const PROJECT_ID = 'test-project';
// The dev server compiles lazy routes on first request, which is slow when
// several workers ask at once.
const FIRST_RENDER = 20_000;

const CATALOG = {
  documentDbRef: 'v0.117-0',
  majors: [
    { major: '14', available: true, documentDb: false, documentDbUnavailableReason: 'PostgreSQL 14 cannot carry DocumentDB.' },
    { major: '16', available: false, documentDb: true },
    { major: '17', available: true, documentDb: true },
  ],
};

const CREDENTIALS = {
  projectId: PROJECT_ID,
  host: 'test-project-postgres-rw.org-1.svc.cluster.local',
  port: 5432,
  databaseName: 'app',
  username: 'excalibase_app',
  sslMode: 'require',
  connectionUrl: '',
};

const PROVISION_HOST = 'test-project-postgres-rw.org-1.svc.cluster.local';

async function json(page: Page, pattern: string | RegExp, body: unknown) {
  await page.route(pattern, (route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) }),
  );
}

async function mockSettingsProject(page: Page, documentDb: boolean) {
  await mockInstances(page, PROJECT_ID);
  await mockSchemaEndpoints(page, PROJECT_ID);
  await json(page, '**/api/postgres/catalog', CATALOG);
  // The caller's role in the project's org: Studio turns writes on from it.
  await json(page, /\/api\/orgs(\?.*)?$/, [{ id: 'org-1', name: 'Org One', slug: 'org-one', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await json(page, `**/api/provision/${PROJECT_ID}`, {
    projectId: PROJECT_ID, orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', namespace: 'org-1-test-project',
    status: 'ACTIVE', currentStage: 'COMPLETED', host: PROVISION_HOST, port: 5432, databaseName: 'app',
    postgresVersion: '17', documentDb, backupEnabled: false, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
  });
  await json(page, `**/api/provision/${PROJECT_ID}/credentials`, CREDENTIALS);
  await json(page, `**/api/projects/${PROJECT_ID}/db-endpoint`, {
    projectId: PROJECT_ID, publicEnabled: true, available: true, host: 'test-project.db.example.com', port: 30100,
    requireTls: true, database: 'app', username: 'excalibase_app',
    connectionStrings: { requireTls: '', allowPlaintext: '' },
    caCertificate: '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n',
    ...(documentDb ? { mongoPort: 30101, mongoAvailable: true } : {}),
  });
}

test.describe('Postgres version picker', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await json(page, '**/api/postgres/catalog', CATALOG);
    // Every org carries its plan: the form shows it as the project's tier.
    await json(page, /\/api\/orgs(\?.*)?$/, [{ id: 'org-1', name: 'Org One', slug: 'org-one', tier: 'FREE', ownerId: '1' }]);
    await page.goto('/provision');
    await expect(page.getByTestId('pg-version-selector')).toBeVisible({ timeout: FIRST_RENDER });
  });

});

test.describe('Project connection strings and minor upgrade', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
  });

  test('shows the Mongo strings of a DocumentDB project, and the DATABASE_URL note for its apps', async ({ page }) => {
    await mockSettingsProject(page, true);
    await json(page, '**/api/config', { deploymentMode: 'cloud', appHosting: true, features: {} });
    await json(page, `**/api/projects/${PROJECT_ID}/apps/`, [{ id: 'a1', name: 'web' }]);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('connection-strings')).toBeVisible({ timeout: FIRST_RENDER });
    await expect(page.getByTestId('conn-postgres-public')).toContainText('@test-project.db.example.com:30100/app');
    await expect(page.getByTestId('conn-mongo-public')).toContainText('@test-project.db.example.com:30101/?tls=true');
    await expect(page.getByTestId('conn-mongo-public')).toContainText('directConnection=true&retryWrites=false');
    await expect(page.getByTestId('apps-database-url-note').first()).toContainText('only when one of its variables refers to it');
    await expect(page.getByTestId('conn-mongo-internal')).toHaveCount(0);
    await expect(page.getByTestId('connection-strings')).not.toContainText('svc.cluster.local');
  });

  // EXC-1387: what is copied names the certificate file the page offers, on a phone too.
  test('copies the MongoDB lines with the certificate file named', async ({ page, context }) => {
    await context.grantPermissions(['clipboard-read', 'clipboard-write']);
    await page.setViewportSize({ width: 390, height: 844 });
    await mockSettingsProject(page, true);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('conn-mongo-line-Python')).toBeVisible({ timeout: FIRST_RENDER });
    for (const name of ['mongosh', 'Node.js', 'Python']) {
      await page.getByRole('button', { name: `Copy ${name} line` }).click();
      await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toContain(`&tlsCAFile=${PROJECT_ID}-ca.crt`);
    }
    const download = page.getByTestId('conn-mongo-section').getByTestId('conn-ca-download');
    await expect(download).toHaveAttribute('download', `${PROJECT_ID}-ca.crt`);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  });

  test('shows no note and no internal address on a project that hosts no apps', async ({ page }) => {
    await mockSettingsProject(page, true);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('conn-mongo-public')).toBeVisible({ timeout: FIRST_RENDER });
    await expect(page.getByTestId('conn-mongo-internal')).toHaveCount(0);
    await expect(page.getByTestId('conn-postgres-internal')).toHaveCount(0);
    await expect(page.getByTestId('apps-database-url-note')).toHaveCount(0);
    await expect(page.getByTestId('connection-strings')).not.toContainText('svc.cluster.local');
    await expect(page.getByTestId('conn-postgres-public')).toContainText(':<password>@');
  });

  test('offers nothing Mongo-shaped for a project created without DocumentDB', async ({ page }) => {
    await mockSettingsProject(page, false);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('connection-strings')).toBeVisible({ timeout: FIRST_RENDER });
    await expect(page.getByTestId('conn-postgres-public')).toBeVisible();
    await expect(page.getByTestId('conn-mongo-section')).toHaveCount(0);
  });

  test('requests a minor upgrade and reports what the server answered', async ({ page }) => {
    await mockSettingsProject(page, false);
    await page.route(`**/api/provision/${PROJECT_ID}/upgrade`, (route) =>
      route.fulfill({
        status: 200, contentType: 'application/json',
        body: JSON.stringify({ projectId: PROJECT_ID, status: 'ACTIVE', currentStage: 'COMPLETED', postgresVersion: '17' }),
      }),
    );
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('connection-strings')).toBeVisible({ timeout: FIRST_RENDER });
    await page.getByTestId('minor-upgrade-btn').click();
    await page.getByTestId('modal-confirm').click();
    await expect(page.getByTestId('minor-upgrade-result')).toContainText('PostgreSQL 17');
  });
});
