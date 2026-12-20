import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 5: access keys and the one-time secret, Access (IAM), Organization settings, Account and Usage.
// Every test fails on any 4xx/5xx or console error.

const ME = { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin', emailVerifiedAt: '2026-11-01T00:00:00Z' };
const ORG = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' };
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z', storageSize: '5Gi',
};
const KEY = { id: 'EXCKAAAA1111BBBB', accessKeyId: 'EXCKAAAA1111BBBB', tokenPrefix: 'EXCKAAAA1111BBBB', name: 'ci deploy', scopes: 'read', createdAt: '2026-09-27T01:00:00Z', expiresAt: '2099-01-01T00:00:00Z' };
const SECRET = 'S3cretValue_abcdefghijklmnopqrstuvwxyz0123456';
const CREDITS = {
  balanceMicros: 250_000_000, nextExpiry: null, lots: [], entries: [], metering: true, billedIn: 'UTC', termsUrl: 'https://example.test/terms', termsVersion: '1',
  trial: { state: 'granted', amountMicros: 300_000_000, days: 90 }, zero: null,
  burn: { perDayMicros: 4_000_000, runOutAt: '2027-02-10T00:00:00Z', days: [{ day: '2026-12-10', micros: 3_000_000 }, { day: '2026-12-11', micros: 4_000_000 }] },
};

interface World { tokens: unknown[]; posts: Array<{ method: string; url: string; body: unknown }>; org: typeof ORG }

// The first request for a page makes Vite compile its modules; on a busy machine that outlasts the default wait.
const COLD = { timeout: 45_000 };

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

async function mockWorld(page: Page): Promise<{ problems: string[]; world: World }> {
  const problems: string[] = [];
  const world: World = { tokens: [KEY], posts: [], org: ORG };
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) problems.push(`${r.status()} ${r.url()}`); });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page, ME);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: true, apiUrl: 'https://api.example.test', features: { accesskeys: true, iam: true, credits: true, projectcontainers: true } });
  await at('**/api/auth/me', ME);
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [ORG]);
  await page.route('**/api/orgs/org-1', async (route) => {
    const request = route.request();
    if (request.method() === 'PATCH') {
      const body = request.postDataJSON() as { name?: string };
      world.posts.push({ method: 'PATCH', url: request.url(), body });
      world.org = { ...world.org, ...body };
    }
    return route.fulfill(json(world.org));
  });
  await mockOrgAccess(page);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/projects', []);
  await at('**/api/auth/account/deletion-preview', { soloOrgs: [], sharedOrgs: [], projects: [], protectedProjects: [], unscheduledProjects: [], teamKeys: [], keys: [], suspended: false, lastAdmin: false, canDelete: true, graceDays: 7 });
  await at('**/api/projects/p1/db-read-address', { projectId: 'p1', replicas: 0, canChange: true });
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', maxStorageSize: '10Gi', maxApps: 2, maxProjects: 3 }]);
  await at('**/api/orgs/org-1/credits/', CREDITS);
  await at('**/api/orgs/org-1/members', [{ orgId: 'org-1', userId: '1', role: 'owner', email: 'admin@test.com', username: 'admin' }, { orgId: 'org-1', userId: '2', role: 'developer', email: 'dev@test.com', username: 'dev' }]);
  await at('**/api/orgs/org-1/invites', [{ id: 1, orgId: 'org-1', email: 'wait@test.com', role: 'viewer', invitedBy: '1', expiresAt: '2099-01-01T00:00:00Z' }]);
  await at('**/api/orgs/org-1/iam/policies/', { policies: [{ id: 'ReadOnly', name: 'ReadOnly', managed: true, version: 1, denyBearing: false, document: { version: 1, statements: [] } }] });
  await at('**/api/orgs/org-1/iam/service-accounts/', { serviceAccounts: [{ id: 'sa1', orgId: 'org-1', name: 'examples-ci', createdAt: '2026-12-01T00:00:00Z' }] });
  await at('**/api/orgs/org-1/iam/service-accounts/sa1/keys/', { keys: [] });
  await at('**/api/orgs/org-1/iam/service-accounts/sa1/policies/', { attachments: [] });
  await at('**/api/orgs/org-1/iam/members/*/policies/', { attachments: [{ policy: 'ReadOnly', managed: true, scope: '*', denyBearing: false }] });
  await at('**/api/orgs/org-1/retained-backups', { backups: [], retentionDays: 30 });
  await at('**/api/auth/mfa/', { enabled: false });
  await at('**/api/auth/email-change', { pending: null });
  await at('**/api/auth/email-change/undone*', { undone: null });
  await at('**/api/auth/sessions/', { sessions: [{ id: 'aaaaaaaa-0000-4000-8000-000000000001', method: 'login', createdAt: '2026-12-12T08:00:00Z', current: true }] });
  await page.route('**/api/auth/tokens', (route) => {
    if (route.request().method() === 'POST') {
      world.posts.push({ method: 'POST', url: route.request().url(), body: route.request().postDataJSON() });
      world.tokens = [...world.tokens, { ...KEY, id: 'EXCKNEW0001', accessKeyId: 'EXCKNEW0001', name: 'storefront seed' }];
      return route.fulfill(json({ token: `EXCKNEW0001.${SECRET}`, accessKeyId: 'EXCKNEW0001', secretAccessKey: SECRET, prefix: 'EXCKNEW0001', name: 'storefront seed', scopes: 'read', expiresAt: '2099-01-01T00:00:00Z' }));
    }
    return route.fulfill(json(world.tokens));
  });
  // The project shell, for the walk from an organization into a project.
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/projects/p1/functions/runtime/status', { status: 'healthy', healthy: true });
  await at('**/api/schema/p1/tables*', [{ name: 'orders' }]);
  await at('**/api/schema/p1/tables/orders/columns*', [{ name: 'id' }]);
  await at('**/api/projects/p1/metrics-keys', []);
  await at('**/api/provision/p1/cluster', { instances: 1, synchronousReplication: false, canChange: true });
  await at('**/api/provision/p1/permissions/', { tables: [] });
  await at('**/api/projects/p1/apps/', []);
  await at('**/api/projects/p1/sites/', []);
  await at('**/api/projects/p1/storage/buckets', []);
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
  return { problems, world };
}

test.describe('Studio v2 access keys, access, organization, account and usage', () => {
  test('a new key shows its secret once; nothing but "I have saved it" closes it, and leaving asks first', async ({ page }) => {
    const { problems, world } = await mockWorld(page);
    await page.goto('/account/tokens');
    await expect(page.getByRole('heading', { level: 1, name: 'Access keys' })).toBeVisible(COLD);
    await expect(page.getByRole('columnheader')).toHaveText(['Access key ID', 'Owner', 'Status', 'Created', 'Last used', 'Expires', 'Actions']);
    await page.getByRole('button', { name: 'Create access key' }).first().click();
    await page.getByLabel('Key name').fill('storefront seed');
    await page.screenshot({ path: test.info().outputPath('create.png') });
    await page.getByRole('button', { name: 'Create key' }).click();
    const dialog = page.getByRole('dialog', { name: 'Access key created' });
    await expect(dialog).toBeVisible();
    expect(world.posts[0].body).toMatchObject({ name: 'storefront seed', scopes: ['read'], expiresIn: '90d' });
    await expect(dialog.getByLabel('Secret', { exact: true })).toHaveValue(SECRET);
    await expect(dialog.getByLabel('Secret', { exact: true })).toHaveAttribute('type', 'password');
    await page.screenshot({ path: test.info().outputPath('created.png') });
    // Not Escape, not a close button, not a click beside the dialog.
    await page.keyboard.press('Escape');
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole('button', { name: 'Close' })).toHaveCount(0);
    await page.mouse.click(5, 300);
    await expect(dialog).toBeVisible();
    // The rail asks first: dismissed, the page stays; accepted, it goes.
    const asked: string[] = [];
    page.on('dialog', (d) => { asked.push(d.message()); void (asked.length === 1 ? d.dismiss() : d.accept()); });
    await page.getByRole('link', { name: /Usage & credits/ }).dispatchEvent('click');
    await expect(page).toHaveURL(/\/account\/tokens$/);
    await expect(dialog).toBeVisible();
    await page.getByRole('link', { name: /Usage & credits/ }).dispatchEvent('click');
    await expect(page).toHaveURL(/\/usage$/);
    expect(asked).toHaveLength(2);
    expect(asked[0]).toMatch(/shown once/);
    expect(problems).toEqual([]);
  });

  test('browser Back asks first while a key secret is on screen, and a refusal keeps it', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await page.goto('/account');
    await expect(page.getByRole('heading', { level: 1, name: 'Account' })).toBeVisible(COLD);
    await page.getByRole('region', { name: 'Access keys' }).getByRole('link').first().click();
    await expect(page.getByRole('heading', { level: 1, name: 'Access keys' })).toBeVisible(COLD);
    await page.getByRole('button', { name: 'Create access key' }).first().click();
    await page.getByLabel('Key name').fill('storefront seed');
    await page.getByRole('button', { name: 'Create key' }).click();
    const dialog = page.getByRole('dialog', { name: 'Access key created' });
    await expect(dialog).toBeVisible();
    const asked: string[] = [];
    page.on('dialog', (d) => { asked.push(d.message()); void (asked.length === 1 ? d.dismiss() : d.accept()); });
    await page.goBack();
    await expect(page).toHaveURL(/\/account\/tokens$/);
    await expect(dialog.getByLabel('Secret', { exact: true })).toHaveValue(SECRET);
    await page.goBack();
    await expect(page).toHaveURL(/\/account$/);
    expect(asked).toHaveLength(2);
    expect(asked[0]).toMatch(/shown once/);
    expect(problems).toEqual([]);
  });

  test('"I have saved it" ends the screen, lets go of the hold, and the new key is listed', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await page.goto('/account/tokens');
    await page.getByRole('button', { name: 'Create access key' }).first().click();
    await page.getByLabel('Key name').fill('storefront seed');
    await page.getByRole('button', { name: 'Create key' }).click();
    await page.getByRole('button', { name: 'I have saved it' }).click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page.getByTestId('access-key-EXCKNEW0001')).toBeVisible();
    page.on('dialog', () => { throw new Error('nothing is held, so nothing should ask'); });
    await page.getByRole('link', { name: /Usage & credits/ }).click();
    await expect(page).toHaveURL(/\/usage$/);
    expect(problems).toEqual([]);
  });

  test('Account carries the sign-in sections, and the old security address shows the same page', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await page.goto('/account');
    await expect(page.getByRole('heading', { level: 1, name: 'Account' })).toBeVisible(COLD);
    for (const name of ['Profile', 'Email', 'Password', 'Two-step sign-in', 'Sessions', 'Access keys']) await expect(page.getByRole('region', { name })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Set up two-step sign-in' })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('account.png'), fullPage: true });
    await page.goto('/account/security');
    await expect(page.getByTestId('account-page')).toBeVisible(COLD);
    await expect(page.getByRole('region', { name: 'Sessions' })).toBeVisible();
    expect(problems).toEqual([]);
  });

  test('Access (IAM): old links land on the same content and the tabs switch', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await page.goto('/orgs/org-1?tab=members');
    await expect(page.getByRole('heading', { level: 1, name: 'Access (IAM)' })).toBeVisible(COLD);
    await expect(page.getByRole('region', { name: 'Users' })).toBeVisible();
    await expect(page.getByText('wait@test.com')).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('iam-users.png') });
    await page.getByRole('button', { name: 'Edit policies for dev' }).click();
    await expect(page.getByTestId('attachments')).toBeVisible();
    await page.getByRole('tab', { name: 'Service accounts' }).click();
    await expect(page.getByRole('region', { name: 'Service accounts' })).toContainText('examples-ci');
    await page.getByRole('tab', { name: 'Policies' }).click();
    await expect(page.getByRole('region', { name: 'Policies' })).toContainText('ReadOnly');
    await page.goto('/orgs/org-1?tab=access');
    await expect(page.getByRole('tab', { name: 'Policies', selected: true })).toBeVisible();
    expect(problems).toEqual([]);
  });

  test('Access (IAM) for a developer: the people, no invite form, no policy tabs; settings is read-only', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await mockOrgAccess(page, 'developer');
    await page.goto('/orgs/org-1?tab=members');
    await expect(page.getByRole('heading', { level: 1, name: 'Access (IAM)' })).toBeVisible(COLD);
    await expect(page.getByText('dev@test.com')).toBeVisible();
    await expect(page.getByText('wait@test.com')).toBeVisible();
    await expect(page.getByRole('form', { name: 'Invite' })).toHaveCount(0);
    await expect(page.getByRole('tab')).toHaveCount(0);
    await page.goto('/orgs/org-1?tab=settings');
    await expect(page.getByLabel('Organization name')).toHaveAttribute('readonly', '');
    await expect(page.getByRole('button', { name: 'Save' })).toHaveCount(0);
    await expect(page.getByRole('region', { name: 'Danger zone' })).toHaveCount(0);
    expect(problems).toEqual([]);
  });

  test('Access (IAM) invite: the invite goes out with a role and the one-time link is held until Done', async ({ page }) => {
    const { problems } = await mockWorld(page);
    let body: unknown;
    await page.route('**/api/orgs/org-1/members', (route) => {
      if (route.request().method() === 'POST') {
        body = route.request().postDataJSON();
        return route.fulfill(json({ status: 'pending', inviteLink: '/invite/abc', emailed: false }));
      }
      return route.fulfill(json([{ orgId: 'org-1', userId: '1', role: 'owner', email: 'admin@test.com', username: 'admin' }]));
    });
    await page.goto('/orgs/org-1?tab=members');
    await expect(page.getByRole('heading', { level: 1, name: 'Access (IAM)' })).toBeVisible(COLD);
    await page.getByLabel('Email').fill('new@test.com');
    await page.getByLabel('Role', { exact: true }).selectOption('viewer');
    await page.getByRole('button', { name: 'Send invite' }).click();
    await expect(page.getByTestId('invite-link')).toHaveValue(/\/invite\/abc$/);
    expect(body).toEqual({ email: 'new@test.com', role: 'viewer' });
    let asked = 0;
    page.on('dialog', (d) => { asked += 1; void d.dismiss(); });
    await page.getByRole('link', { name: /Usage & credits/ }).click();
    await expect(page).toHaveURL(/tab=members/);
    expect(asked).toBe(1);
    await page.getByRole('button', { name: 'Done' }).click();
    expect(problems).toEqual([]);
  });

  test('Organization settings: the name saves; the delete is refused while a project is left', async ({ page }) => {
    const { problems, world } = await mockWorld(page);
    await page.goto('/orgs/org-1?tab=settings');
    await expect(page.getByRole('heading', { level: 1, name: 'Organization settings' })).toBeVisible(COLD);
    const name = page.getByLabel('Organization name');
    await name.fill('Acme Inc');
    await page.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('Saved')).toBeVisible();
    expect(world.posts.at(-1)?.body).toEqual({ name: 'Acme Inc' });
    const zone = page.getByRole('region', { name: 'Danger zone' });
    await expect(zone.getByText('This organization cannot be deleted yet.')).toBeVisible();
    await expect(zone.getByRole('button', { name: 'Delete organization' })).toBeDisabled();
    await page.screenshot({ path: test.info().outputPath('org-settings.png'), fullPage: true });
    expect(problems).toEqual([]);
  });

  test('Usage shows the credits, the plan and the per-project table', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await page.goto('/usage');
    await expect(page.getByRole('heading', { level: 1, name: 'Usage & credits' })).toBeVisible(COLD);
    await expect(page.getByRole('region', { name: 'Credits' }).getByText('$250.00')).toBeVisible();
    await expect(page.getByRole('region', { name: 'Plan' })).toContainText('0.5 CPU, 512Mi memory per database');
    await expect(page.getByRole('row', { name: /Shop/ })).toBeVisible();
    await page.screenshot({ path: test.info().outputPath('usage.png'), fullPage: true });
    expect(problems).toEqual([]);
  });

  test('from an organization into a project: the canvas opens a service panel, the tabs switch and the rail collapses', async ({ page }) => {
    const { problems } = await mockWorld(page);
    await page.goto('/orgs/org-1');
    await page.getByRole('link', { name: /Shop/ }).click();
    await expect(page).toHaveURL(/\/project\/p1$/);
    await expect(page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /Database/ })).toBeVisible(COLD);
    await page.getByRole('region', { name: 'Services canvas' }).getByRole('link', { name: /Database/ }).click();
    const panel = page.getByRole('region', { name: 'Database panel' });
    await expect(panel.getByRole('tab')).toHaveText(['Overview', 'Connect', 'Data', 'Backups', 'Metrics', 'Logs', 'More', 'Settings']);
    await panel.getByRole('tab', { name: 'Connect' }).click();
    await expect(panel.getByRole('tab', { name: 'Connect', selected: true })).toBeVisible();
    await page.getByRole('button', { name: 'Collapse services' }).click();
    await page.getByRole('button', { name: 'Expand services' }).click();
    expect(problems).toEqual([]);
  });
});
