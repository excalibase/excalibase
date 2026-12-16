import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// EXC-762 PR 10: the admin console bodies, the user page, the host page and the account-flow pages on the canvas (studio_v2).
// Every test fails on a 4xx/5xx answer (unless it asked for one) or a console error.

const SHOTS = process.env.SHOTS_DIR;
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const ADMIN = { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' };
const OPERATOR = { ...ADMIN, id: 'op', username: 'op', email: 'op@test.com', role: 'platform_operator' };
const WHEN = new Date(Date.now() - 3_600_000).toISOString();

function watch(page: Page, expected: readonly string[] = []) {
  const problems: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error' && !expected.some((e) => m.text().includes(e))) problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (r.status() >= 400 && r.url().includes('/api/') && !expected.some((e) => r.url().includes(e))) problems.push(`${r.status()} ${r.url()}`); });
  return problems;
}

async function shot(page: Page, name: string) {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, fullPage: true });
}

async function config(page: Page, extra: object = {}) {
  await page.route('**/api/config', (route) => route.fulfill(json({
    deploymentMode: 'cloud', appHosting: true, sites: true, features: { studio_v2: true }, ...extra,
  })));
}

const account = (suspended: boolean) => ({
  profile: { id: 'u1', email: 'cust@example.test', username: 'cust', role: 'user', status: suspended ? 'suspended' : 'active', emailVerified: true, emailVerifiedAt: WHEN, signedUpAt: WHEN, lastLoginAt: WHEN, lastLoginIp: '203.0.113.9',
    trust: { state: 'limited', method: 'github', reason: 'account too young', decidedAt: WHEN } },
  suspension: suspended ? { suspended: true, reason: 'proxy node', reasonCode: 'proxy', suspendedAt: WHEN } : { suspended: false },
  suspensions: [], trustHistory: [], orgs: [{ id: 'o1', name: 'Cust Co', slug: 'cust-co', tier: 'FREE', role: 'owner', owner: true }],
  projects: [{ projectId: 'p1', name: 'shop', orgId: 'o1', orgName: 'Cust Co', status: 'ACTIVE' }],
  signIn: [{ kind: 'provider', provider: 'github', email: 'cust@example.test', linkedAt: WHEN }], audit: [],
});

async function stubAdmin(page: Page, user = ADMIN) {
  await loginAs(page, user);
  await config(page, { adminHost: 'localhost', features: { studio_v2: true, hostmetrics: true, adminanalytics: true, attackview: true } });
  await page.route('**/api/auth/me', (route) => route.fulfill(json(user)));
  await page.route('**/api/notices/**', (route) => route.fulfill(json({ notice: null })));
  await page.route('**/api/tiers', (route) => route.fulfill(json([])));
  await page.route('**/api/orgs', (route) => route.fulfill(json([])));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/admin/**', (route) => route.fulfill(json([])));
  for (const list of ['console/users?**', 'console/orgs?**', 'projects?**', 'audit/**', 'attention/**', 'notices']) {
    await page.route(`**/api/admin/${list}`, (route) => route.fulfill(json(list === 'notices' ? [] : { items: [], total: 0 })));
  }
  await page.route('**/api/admin/console/notices', (route) => route.fulfill(json({ notices: [] })));
  await page.route('**/api/capacity', (route) => route.fulfill(json({ usableCpuMilli: 4000, requestedCpuMilli: 1000, usableMemBytes: 8e9, requestedMemBytes: 2e9, headroomPercent: 20, projects: { total: 1, byTier: {} }, tiers: {} })));
  await page.route('**/api/admin/console/overview', (route) => route.fulfill(json({ newlySuspended: [], signups24h: 4, signupDomains: [{ domain: 'gmail.com', count: 4 }], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] })));
  await page.route('**/api/admin/behaviour/reviews', (route) => route.fulfill(json({ items: [], total: 0, muteDays: 7, detection: { state: 'ok', unmeasured: 0, unmeasuredApps: [] } })));
  await page.route('**/api/admin/storage', (route) => route.fulfill(json({ enabled: false })));
  await page.route('**/api/admin/monitoring/host**', (route) => route.fulfill(json({ current: null, points: [] })));
  await page.route('**/api/admin/monitoring/containers', (route) => route.fulfill(json({ timestamp: WHEN, containers: [] })));
  await page.route('**/api/admin/monitoring/alert-settings', (route) => route.fulfill(json({ enabled: false, cpuPercent: 90, memoryPercent: 85, diskPercent: null, temperatureCelsius: null, load5: null, networkMbps: null, windowMinutes: 5, downMinutes: 3, emails: [], webhookUrl: '', webhookSet: false })));
  await page.route('**/api/admin/signing-key/status', (route) => route.fulfill(json({ current: { kid: 'k1', at: WHEN }, authPods: [], warnings: [] })));
  await page.route('**/api/admin/accounts/u1', (route) => route.fulfill(json(account(false))));
}

test.describe('Admin console bodies', () => {
  const TABS = ['Needs attention', 'Users', 'Organizations', 'Projects', 'Capacity', 'Tiers', 'Sign-in providers', 'Audit log', 'Notice', 'Signing key'];

  test('every section has one h1, a title that is the tab, and no failed call', async ({ page }) => {
    const problems = watch(page);
    await stubAdmin(page);
    await page.goto('/admin');
    await expect(page.getByRole('heading', { level: 1, name: 'Needs attention' })).toBeVisible();
    await expect(page.getByText(/\d+ open/)).toBeVisible();
    await shot(page, 'last-admin-attention');
    for (const name of TABS) {
      await page.getByRole('tab', { name, exact: true }).click();
      await expect(page.getByRole('heading', { level: 1, name })).toBeVisible();
      await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
    }
    await shot(page, 'last-admin-signing-key');
    expect(problems).toEqual([]);
  });

  test('a failed read says why and Try again reads again', async ({ page }) => {
    const problems = watch(page, ['/api/admin/console/overview', 'status of 500']);
    await stubAdmin(page);
    // One suspension is open, so a count that ignored the lists (a false zero) cannot pass.
    await page.route('**/api/admin/attention/suspensions**', (route) => route.fulfill(json({ items: [{ userId: 'u9', email: 'bad@x.test', reason: 'proxy', suspendedAt: WHEN }], total: 1 })));
    let failing = true;
    await page.route('**/api/admin/console/overview', (route) => {
      return failing
        ? route.fulfill(json({ error: 'the overview query timed out' }, 500))
        : route.fulfill(json({ newlySuspended: [], signups24h: 0, signupDomains: [], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] }));
    });
    await page.goto('/admin');
    const alert = page.getByRole('alert').filter({ hasText: 'could not be loaded' });
    await expect(alert).toContainText('the overview query timed out');
    await shot(page, 'last-admin-error');
    failing = false;
    await alert.getByRole('button', { name: 'Try again' }).click();
    await expect(page.getByText('1 open')).toBeVisible();
    await expect(page.getByText('0 open')).toHaveCount(0);
    expect(problems).toEqual([]);
  });

  test('an operator sees only the sections it saw before', async ({ page }) => {
    const problems = watch(page);
    await stubAdmin(page, OPERATOR);
    await page.goto('/admin');
    await expect(page.getByRole('tab', { name: 'Projects' })).toBeVisible();
    const names = await page.getByRole('tab').allInnerTexts();
    expect(names.map((n) => n.trim())).toEqual(['Projects', 'Capacity', 'Tiers']);
    expect(problems).toEqual([]);
  });
});

test.describe('Admin account page and host page', () => {
  test('suspend asks for a reason, targets the account on the page, and shows a refusal', async ({ page }) => {
    const problems = watch(page, ['/suspend', 'status of 409']);
    await stubAdmin(page);
    const posted: string[] = [];
    await page.route('**/api/admin/console/users/*/suspend', (route) => {
      posted.push(new URL(route.request().url()).pathname);
      return route.fulfill(json({ error: 'the account is staff' }, 409));
    });
    await page.goto('/admin/users/u1');
    await expect(page.getByRole('heading', { level: 1, name: 'cust@example.test' })).toBeVisible();
    await shot(page, 'last-admin-user');
    await page.getByRole('button', { name: 'Suspend account' }).click();
    const dialog = page.getByRole('dialog', { name: 'Suspend cust@example.test' });
    await dialog.getByRole('textbox', { name: 'Reason' }).fill('running a proxy node');
    await dialog.getByRole('button', { name: 'Suspend', exact: true }).click();
    await expect(dialog.getByRole('alert')).toContainText('the account is staff');
    expect(posted).toEqual(['/api/admin/console/users/u1/suspend']);
    expect(problems).toEqual([]);
  });

  test('the host page loads under the shell with one h1', async ({ page }) => {
    const problems = watch(page);
    await stubAdmin(page);
    await page.goto('/admin/host');
    await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
    await shot(page, 'last-admin-host');
    expect(problems).toEqual([]);
  });
});

test.describe('Account-flow pages in the sign-in card', () => {
  async function anonymous(page: Page) {
    await config(page, { features: { studio_v2: true, accountdelete: true } });
    await page.route('**/api/vault/status', (route) => route.fulfill(json({ initialized: true, sealed: false, threshold: 1, shares: 1, progress: 0, type: 'shamir' })));
    await page.route('**/api/auth/setup-status', (route) => route.fulfill(json({ hasAdmin: true })));
  }

  for (const [name, path, title] of [
    ['cancel deletion', '/account/delete/cancel#token=t', 'Keep your account'],
    ['deletion scheduled', '/account/delete/scheduled', 'Account deletion scheduled'],
    ['undo email change', '/email-change/revert#token=t', 'Undo the change of address'],
  ] as const) {
    test(`${name}: one h1 in the card, no failed call`, async ({ page }) => {
      const problems = watch(page);
      await page.route('**/api/auth/**', (route) => route.fulfill(json({})));
      await anonymous(page);
      await page.goto(path);
      await expect(page.getByRole('heading', { level: 1, name: title })).toBeVisible();
      await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
      await shot(page, `last-${name.replace(/ /g, '-')}`);
      expect(problems).toEqual([]);
    });
  }

  test('setup of an unsealed install with no admin shows one h1', async ({ page }) => {
    const problems = watch(page);
    await config(page);
    await page.route('**/api/vault/status', (route) => route.fulfill(json({ initialized: false, sealed: true, threshold: 1, shares: 1, progress: 0 })));
    await page.route('**/api/auth/setup-status', (route) => route.fulfill(json({ hasAdmin: false })));
    await page.goto('/setup');
    await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
    await shot(page, 'last-setup');
    expect(problems).toEqual([]);
  });

  test('/account/security shows the Account page when signed in', async ({ page }) => {
    const problems = watch(page);
    await loginAs(page);
    await config(page);
    await page.route('**/api/auth/me', (route) => route.fulfill(json({ id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' })));
    await page.route('**/api/notices/active', (route) => route.fulfill(json([])));
    await page.route('**/api/tiers', (route) => route.fulfill(json([])));
    await page.route('**/api/orgs', (route) => route.fulfill(json([])));
    await page.route('**/api/auth/**', (route) => route.fulfill(json([])));
    await page.goto('/account/security');
    await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
    expect(problems).toEqual([]);
  });
});
