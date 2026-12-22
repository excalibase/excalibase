import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-762 PR 6: New project, sign-in and sign-up, and the admin console on the canvas.
// Every test fails on a 4xx/5xx answer or a console error.

const SHOTS = process.env.SHOTS_DIR;
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const ORGS = [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }];

function watch(page: Page) {
  const problems: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('requestfailed', (r) => problems.push(`failed: ${r.url()}`));
  page.on('response', (r) => { if (r.status() >= 400 && r.url().includes('/api/')) problems.push(`${r.status()} ${r.url()}`); });
  return problems;
}

async function shot(page: Page, name: string) {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, fullPage: true });
}

// The calls every signed-in page makes; an unanswered one would reach for a server that is not there.
async function session(page: Page, user: object) {
  await page.route('**/api/auth/me', (route) => route.fulfill(json(user)));
  await page.route('**/api/notices/active', (route) => route.fulfill(json([])));
  await page.route('**/api/tiers', (route) => route.fulfill(json([])));
  await page.route('**/api/auth/tokens', (route) => route.fulfill(json([])));
  await page.route('**/api/projects', (route) => route.fulfill(json([])));
  await page.route('**/api/admin/analytics/users', (route) => route.fulfill(json({ windowDays: 30, signups: 0, suspended: 0, activeLast7Days: 0, perDay: [], funnel: [], domains: [] })));
  await page.route('**/api/admin/analytics/abuse', (route) => route.fulfill(json({ windowDays: 30, perDay: [], proxyRefusals: 0, registryRefusals: 0, refusedUsers: 0, refusedStillActive: 0, suspended: 0, latest: [] })));
}

async function config(page: Page, extra: object = {}) {
  await page.route('**/api/config', (route) => route.fulfill(json({
    deploymentMode: 'cloud', appHosting: true, sites: true, mysql: true, features: {}, ...extra,
  })));
}

test.describe('New project', () => {
  test('the canvas form creates a project with Postgres and opens it', async ({ page }) => {
    const problems = watch(page);
    await loginAs(page);
    await session(page, { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' });
    await config(page);
    let sent: unknown;
    await page.route('**/api/orgs', (route) => route.fulfill(json(ORGS)));
    await page.route('**/api/provision', (route) => {
      if (route.request().method() === 'POST') { sent = route.request().postDataJSON(); return route.fulfill(json({ projectId: 'proj-1' })); }
      return route.fulfill(json([]));
    });
    await page.route('**/api/postgres/catalog', (route) => route.fulfill(json({ documentDbRef: 'x', majors: [{ major: '16', available: true, documentDb: true }] })));
    await page.route('**/api/mysql/catalog', (route) => route.fulfill(json({ defaultVersion: '8.4', versions: [{ version: '8.4' }] })));
    await page.route('**/api/tiers', (route) => route.fulfill(json([])));
    await page.route('**/api/provision/proj-1**', (route) => route.fulfill(json({ projectId: 'proj-1', orgId: 'org-1', status: 'PROVISIONING', tier: 'FREE' })));
    await page.goto('/provision');
    await expect(page.getByRole('heading', { level: 1, name: 'New project' })).toBeVisible();
    for (const name of ['Empty project', 'Postgres', 'MySQL', 'DocumentDB', 'Deploy an image', 'Static site']) {
      await expect(page.getByRole('radio', { name })).toBeAttached();
    }
    await expect(page.getByRole('complementary', { name: 'Plan summary' })).toContainText('Acme');
    await shot(page, 'new-project');
    await page.getByLabel('Postgres version').selectOption('16');
    await page.getByLabel('Project name').fill('reading-list');
    await page.getByTestId('provision-submit').click();
    await expect(page).toHaveURL(/\/project\/proj-1/);
    expect(sent).toMatchObject({ projectName: 'reading-list', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '16' });
    expect(problems.filter((p) => !p.includes('/api/provision/proj-1'))).toEqual([]);
  });
});

test.describe('Sign in and sign up', () => {
  async function anonymous(page: Page) {
    await config(page);
    await page.route('**/api/vault/status', (route) => route.fulfill(json({ initialized: true, sealed: false, threshold: 1, shares: 1, progress: 0, type: 'shamir' })));
    await page.route('**/api/auth/setup-status', (route) => route.fulfill(json({ hasAdmin: true })));
    await page.route('**/api/auth/oauth/providers', (route) => route.fulfill(json({ providers: ['google', 'github'] })));
  }

  test('sign in: the canvas card, providers first, a password sign-in lands home', async ({ page }) => {
    const problems = watch(page);
    await anonymous(page);
    await session(page, { id: '1', username: 'admin', email: 'a@x.test', role: 'user' });
    await page.route('**/api/auth/login', (route) => route.fulfill(json({ user: { id: '1', username: 'admin', email: 'a@x.test', role: 'user' } })));
    await page.route('**/api/orgs', (route) => route.fulfill(json(ORGS)));
    await page.route('**/api/provision', (route) => route.fulfill(json([])));
    await mockOrgAccess(page);
    await page.goto('/login');
    await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
    await expect(page.getByRole('link', { name: 'Continue with Google' })).toBeVisible();
    await expect(page.getByText('or use your email')).toBeVisible();
    await shot(page, 'sign-in');
    await page.getByLabel('Username or e-mail').fill('a@x.test');
    await page.getByLabel('Password').fill('Passw0rdOk!');
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page.getByRole('heading', { name: 'Home' })).toBeVisible();
    expect(problems).toEqual([]);
  });

  test('sign up: Step 1, then Step 2 asks to check the email', async ({ page }) => {
    const problems = watch(page);
    await anonymous(page);
    await page.route('**/api/auth/register', (route) => route.fulfill(json({ status: 'verification_required', email: 'a@x.test' })));
    await page.goto('/register');
    await expect(page.getByText('Step 1 of 2')).toBeVisible();
    await shot(page, 'sign-up');
    await page.getByLabel('Username').fill('alice');
    await page.getByLabel('Email').fill('a@x.test');
    await page.getByLabel('Password', { exact: true }).fill('Passw0rdOk!');
    await page.getByLabel('Confirm password').fill('Passw0rdOk!');
    await page.getByRole('button', { name: 'Create account' }).click();
    await expect(page.getByText('Step 2 of 2')).toBeVisible();
    await shot(page, 'sign-up-check-email');
    expect(problems).toEqual([]);
  });
});

test.describe('Admin console', () => {
  test('the operator header, the sidebar sections, and the old Platform address landing on Capacity', async ({ page }) => {
    const problems = watch(page);
    await loginAs(page, { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' });
    await session(page, { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' });
    await config(page, { adminHost: 'localhost' });
    await page.route('**/api/capacity', (route) => route.fulfill(json({ usableCpuMilli: 4000, requestedCpuMilli: 1000, usableMemBytes: 8e9, requestedMemBytes: 2e9, headroomPercent: 20, projects: { total: 1, byTier: {} }, tiers: {} })));
    await page.route('**/api/admin/tiers', (route) => route.fulfill(json([])));
    await page.route('**/api/admin/attention/**', (route) => route.fulfill(json({ items: [], total: 0 })));
    await page.route('**/api/admin/behaviour/reviews', (route) => route.fulfill(json({ items: [], total: 0, muteDays: 7, detection: { state: 'ok', unmeasured: 0, unmeasuredApps: [] } })));
    await page.route('**/api/admin/storage', (route) => route.fulfill(json({ enabled: false })));
    await page.route('**/api/admin/tiers/**', (route) => route.fulfill(json([])));
    await page.route('**/api/admin/sso-providers**', (route) => route.fulfill(json([])));
    await page.route('**/api/admin/console/**', (route) => route.fulfill(json({ items: [], total: 0, signups24h: 0, signupDomains: [], failedProjects: [], topCpu: [], topMemory: [], topEgress: [], newlySuspended: [] })));
    await page.route('**/api/admin/projects?**', (route) => route.fulfill(json({ items: [], total: 0 })));
    await page.goto('/admin?tab=platform');
    await expect(page.getByText('Operator view · every action is logged with a reason')).toBeVisible();
    await expect(page.getByRole('tab', { name: 'Capacity' })).toHaveAttribute('aria-selected', 'true');
    await expect(page.getByRole('heading', { level: 1, name: 'Capacity' })).toBeVisible();
    await shot(page, 'admin-capacity');
    for (const name of ['Tiers', 'Sign-in providers', 'Projects', 'Users', 'Organizations', 'Needs attention']) {
      await page.getByRole('tab', { name }).click();
      await expect(page.getByRole('heading', { level: 1, name })).toBeVisible();
    }
    await shot(page, 'admin-attention');
    expect(problems).toEqual([]);
  });
});
