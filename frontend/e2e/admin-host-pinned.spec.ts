import { test, expect, type Page, type Route } from '@playwright/test';
import { loginAs } from './helpers';

// The console is pinned to its own host. There the server answers only the console's API
// (see server-go/internal/adminaccess/gate.go); every other /api path is a 404. Each tab
// must load without one bad response and without a console error.

const ADMIN = { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' };
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const ADMIN_HOST_API = ['/api/admin/', '/api/auth/', '/api/config', '/api/capacity', '/api/vault/status', '/healthz'];
const ADMIN_TABS = ['Needs attention', 'Users', 'Organizations', 'Projects', 'Capacity', 'Tiers', 'Sign-in providers', 'Audit log', 'Credits', 'Sign-ups', 'Abuse', 'Traffic', 'Storage', 'Credit usage', 'Network', 'Notice', 'Signing key'];

const EMPTY_LIST = { items: [], total: 0 };
const TIER = { tier: 'FREE', version: 1, maxProjects: 1, instances: 1, storageSize: '1Gi', maxStorageSize: '2Gi', memory: '256Mi', cpu: '250m', backupEnabled: false };
const ADMIN_REPLIES: Record<string, unknown> = {
  '/api/admin/console/overview': { newlySuspended: [], signups24h: 0, signupDomains: [], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] },
  '/api/admin/tiers': [TIER],
  '/api/admin/storage': { enabled: false },
  '/api/admin/sso-providers': [],
  '/api/admin/console/notices': { notices: [] },
  '/api/admin/behaviour/reviews': { items: [], total: 0, muteDays: 14, detection: { state: 'on', unmeasured: 0, unmeasuredApps: [] } },
  '/api/admin/audit/': { items: [], total: 0 },
  '/api/admin/analytics/users': { windowDays: 30, signups: 0, suspended: 0, activeLast7Days: 0, perDay: [], funnel: [], domains: [] },
  '/api/admin/analytics/abuse': { windowDays: 30, proxyRefusals: 0, registryRefusals: 0, refusedUsers: 0, refusedStillActive: 0, suspended: 0, perDay: [], latest: [] },
  '/api/admin/analytics/traffic': { windowDays: 7, peakConnections: 0, peakConnectionsPerDay: [], requests: 0, requestsCollected: true, requestsPerDay: [], egressBytes: 0, egressCollected: true, egressBytesPerDay: [] },
  '/api/admin/analytics/storage': { windowDays: 30, databaseBytes: 0, projectsMeasured: 0, objectBytes: 0, largest: [], backups: { total: 0, completed: 0, failed: 0, inProgress: 0, perDay: [] } },
  '/api/admin/analytics/credits': { orgsWithCredit: 0, orgsAtZero: 0, orgsWithPausedServices: 0, servicesPaused: 0 },
  '/api/admin/network/attacks': { mode: 'cluster', window: '1h', generatedAt: '2026-12-15T00:00:00Z', sources: { hubbleFlows: true }, databases: [], sharedSources: [], unattributedSeries: 0 },
  '/api/admin/signing-key/status': { current: { kid: 'k1', at: '2026-12-01T00:00:00Z' }, authPods: [], warnings: [] },
  '/api/admin/db-isolation': { mode: 'cluster', available: true, isolated: [] },
};

function adminReply(path: string): unknown {
  if (path in ADMIN_REPLIES) return ADMIN_REPLIES[path];
  return EMPTY_LIST;
}

// Mirrors the server's fence: a path outside the console's own API is a 404.
async function pinToAdminHost(page: Page) {
  await page.route(/\/api\//, (route: Route) => {
    const { pathname } = new URL(route.request().url());
    // Vite serves its own modules from /src/api/; only the server's /api is fenced.
    if (!pathname.startsWith('/api/') || ADMIN_HOST_API.some((prefix) => pathname.startsWith(prefix))) return route.fallback();
    return route.fulfill({ status: 404, contentType: 'text/plain', body: '404 page not found' });
  });
}

async function stubConsole(page: Page, config: Record<string, unknown>) {
  await loginAs(page, ADMIN);
  await page.route('**/api/config', (route) => route.fulfill(json({
    deploymentMode: 'cloud', adminHost: 'localhost', adminConsole: true,
    features: { studio_v2: true, adminanalytics: true, credits: true, attackview: true }, ...config,
  })));
  await page.route('**/api/auth/me', (route) => route.fulfill(json(ADMIN)));
  await page.route('**/api/capacity', (route) => route.fulfill(json({
    usableCpuMilli: 4000, requestedCpuMilli: 1000, usableMemBytes: 8 * 1024 ** 3, requestedMemBytes: 2 * 1024 ** 3,
    headroomPercent: 20, projects: { total: 0 }, tiers: {},
  })));
  await page.route('**/api/admin/**', (route) => route.fulfill(json(adminReply(new URL(route.request().url()).pathname))));
  await pinToAdminHost(page);
}

function watchForTrouble(page: Page) {
  const trouble: string[] = [];
  page.on('response', (response) => {
    if (response.status() >= 400) trouble.push(`${response.status()} ${response.request().method()} ${new URL(response.url()).pathname}`);
  });
  page.on('console', (message) => { if (message.type() === 'error') trouble.push(`console: ${message.text()}`); });
  page.on('requestfailed', (request) => trouble.push(`failed ${request.method()} ${request.url()}`));
  page.on('pageerror', (error) => trouble.push(`page error: ${error.message}`));
  return trouble;
}

async function visitEveryTab(page: Page) {
  await page.goto('/admin');
  await expect(page.getByTestId('admin-console-v2')).toBeVisible();
  for (const name of ADMIN_TABS) {
    const tab = page.getByRole('tab', { name: new RegExp(`^${name}`) });
    await expect(tab).toBeVisible();
    await tab.click();
    await expect(tab).toHaveAttribute('aria-selected', 'true');
    await page.waitForLoadState('networkidle');
  }
}

test.describe('admin console on its pinned host', () => {
  test('every tab loads with no failed request and no console error', async ({ page }) => {
    await stubConsole(page, { singleHost: false });
    const trouble = watchForTrouble(page);
    await visitEveryTab(page);
    expect(trouble).toEqual([]);
  });

  test('a single host asks for the containers that still hold NET_RAW, and gets an answer', async ({ page }) => {
    await stubConsole(page, { singleHost: true });
    let asked = 0;
    await page.route('**/api/admin/tenant-containers/net-raw', (route) => { asked += 1; return route.fulfill(json({ count: 0, containers: [] })); });
    const trouble = watchForTrouble(page);
    await visitEveryTab(page);
    expect(asked).toBeGreaterThan(0);
    expect(trouble).toEqual([]);
  });

  test('without a single host the net-raw list is never asked for', async ({ page }) => {
    await stubConsole(page, { singleHost: false });
    const asked: string[] = [];
    page.on('request', (request) => { if (request.url().includes('/tenant-containers/')) asked.push(request.url()); });
    await page.goto('/admin');
    await page.getByRole('tab', { name: /^Needs attention/ }).click();
    await expect(page.getByRole('tab', { name: /^Needs attention/ })).toHaveAttribute('aria-selected', 'true');
    await page.waitForLoadState('networkidle');
    expect(asked).toEqual([]);
  });
});
