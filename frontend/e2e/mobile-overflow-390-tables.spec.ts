import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// Follow-up to MOB-1..4 (mobile-overflow-390.spec.ts): an `sr-only` element is position:absolute, so inside an
// `overflow-x-auto` box with no positioned ancestor it is not clipped by the box. In a right-hand column it sits past the
// edge of the screen and the whole page scrolls sideways. These are the other tables with that pattern.

const WIDTH = 390;
const ADMIN = { id: '1', username: 'admin', email: 'admin@test.com', role: 'platform_admin' };
const PROJECT = {
  projectId: 'p1', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  backupEnabled: true, backupSchedule: '0 2 * * *', backupRetentionDays: 7, deletionProtection: false,
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};
const LONG_KEY = 'exports/2026/12/a-rather-long-file-name-for-a-report-that-keeps-going-on-and-on.csv';
const GIB = 1024 ** 3;

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

async function mockWorld(page: Page, user = { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin' }) {
  await page.setViewportSize({ width: WIDTH, height: 844 });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page, user);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'selfhosted', appHosting: true, sites: true, features: { iam: true, hostmetrics: true } });
  await at('**/api/auth/me', user);
  await at('**/api/notices/active', { notice: null });
  const org = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' };
  await at('**/api/orgs', [org]);
  await at('**/api/orgs/org-1', org);
  await mockOrgAccess(page);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/projects', []);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
}

// The page must not scroll sideways, and every sr-only element inside a scrolling box must be positioned against that box.
async function expectFits(page: Page) {
  const found = await page.evaluate((width) => {
    const doc = document.documentElement;
    const loose = Array.from(document.querySelectorAll<HTMLElement>('.overflow-x-auto .sr-only'))
      .filter((el) => { const box = el.closest('.overflow-x-auto'); return !(box && el.offsetParent && box.contains(el.offsetParent) || el.offsetParent === box); })
      .map((el) => `${el.tagName}.${el.className} "${el.textContent}"`.slice(0, 80));
    return { page: Math.max(doc.scrollWidth, document.body.scrollWidth), loose, width };
  }, WIDTH);
  expect(found.page, 'the page scrolls sideways').toBeLessThanOrEqual(WIDTH);
  expect(found.loose, 'sr-only elements not contained by their scrolling box').toEqual([]);
}

test.describe('at 390 px, tables with sr-only text', () => {
  test('Access (IAM) > Service accounts: the table scrolls inside its own box', async ({ page }) => {
    await mockWorld(page);
    await page.route('**/api/orgs/org-1/members', (route) => route.fulfill(json([])));
    await page.route('**/api/orgs/org-1/invites', (route) => route.fulfill(json([])));
    await page.route('**/api/orgs/org-1/iam/service-accounts/', (route) => route.fulfill(json({ serviceAccounts: [{ id: 'sa1', orgId: 'org-1', name: 'examples-ci', createdAt: '2026-12-01T00:00:00Z' }] })));
    await page.route('**/api/orgs/org-1/iam/policies/', (route) => route.fulfill(json({ policies: [] })));
    await page.goto('/orgs/org-1?tab=members');
    await page.getByRole('tab', { name: 'Service accounts' }).click();
    await expect(page.getByRole('region', { name: 'Service accounts' })).toContainText('examples-ci');
    await expectFits(page);
  });

  test('Host: the containers table scrolls inside its own box', async ({ page }) => {
    await mockWorld(page, ADMIN);
    const container = (name: string, projectId: string) => ({
      name, projectId, component: projectId ? 'database' : 'platform', state: 'running', health: 'healthy', timestamp: '2026-10-29T10:00:00Z',
      cpuCores: 0.5, cpuPercent: 12.5, memoryBytes: 512 * 1024 ** 2, memoryLimitBytes: GIB, networkRxBytesPerSec: 100, networkTxBytesPerSec: 200,
    });
    const sample = { timestamp: '2026-10-29T10:01:00Z', cpuPercent: 37.5, cpuCount: 4, load1: 0.5, load5: 0.4, load15: 0.3, memoryTotalBytes: 16 * GIB, memoryUsedBytes: 4 * GIB, swapTotalBytes: 0, swapUsedBytes: 0, diskTotalBytes: 100 * GIB, diskUsedBytes: 25 * GIB, diskReadBytesPerSec: 1, diskWriteBytesPerSec: 2, networkRxBytesPerSec: 3, networkTxBytesPerSec: 4, networkSource: 'containers', temperatureMaxCelsius: null, temperatures: [] };
    await page.route('**/api/admin/monitoring/**', (route) => {
      const path = new URL(route.request().url()).pathname.replace('/api/admin/monitoring', '');
      if (path === '/host') return route.fulfill(json({ range: '1h', bucketSeconds: 60, current: sample, points: [sample] }));
      if (path === '/containers') return route.fulfill(json({ timestamp: '2026-10-29T10:00:00Z', containers: [container('excalibase-provisioning', ''), container('excalibase-db-shop', 'shop')] }));
      if (path === '/alert-settings') return route.fulfill(json({ enabled: false, cpuPercent: null, memoryPercent: null, diskPercent: null, temperatureCelsius: null, load5: null, networkMbps: null, windowMinutes: 5, downMinutes: 3, emails: [], webhookUrl: null, webhookSet: false }));
      return route.fulfill(json({}));
    });
    await page.goto('/admin/host');
    await expect(page.getByTestId('containers-table')).toBeVisible();
    await expectFits(page);
  });

  test('Storage: the files table scrolls inside its own box when a file name is long', async ({ page }) => {
    await mockWorld(page);
    await page.route('**/api/projects/p1/storage/buckets', (route) => route.fulfill(json([{ id: 'b1', name: 'photos', public: false }])));
    await page.route(/\/api\/projects\/p1\/storage\/buckets\/photos\/objects/, (route) => route.fulfill(json({ objects: [{ id: 'o1', bucketId: 'b1', key: LONG_KEY, size: 2048, mimeType: 'text/csv', createdAt: '2026-11-01T00:00:00Z', updatedAt: '2026-11-01T00:00:00Z' }] })));
    await page.goto('/project/p1/storage');
    await expect(page.getByRole('button', { name: `Download ${LONG_KEY}` })).toBeAttached();
    await expectFits(page);
  });
});
