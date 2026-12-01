import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints, SHOTS_DIR } from './helpers';

// EXC-762: the Containers, Sites and Host pages under the Studio v2 shell have an h1 and fit a phone.

const USER = { id: '1', username: 'admin', email: 'admin@test.com', role: 'platform_admin' };
const APP = { id: 'a1', projectId: 'test-project', name: 'a-service-with-a-long-name', image: 'ghcr.io/acme/some-long-image-name:1.2.3', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z', url: 'https://a1.example.com' };
const SITE = { id: 's1', projectId: 'test-project', name: 'marketing-site', hostname: 'marketing.example.com', spaFallback: true, kind: 'static', createdBy: '1', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z', url: 'https://marketing.example.com' };
const GIB = 1024 ** 3;
const SAMPLE = { timestamp: '2026-10-29T10:01:00Z', cpuPercent: 37.5, cpuCount: 4, load1: 0.5, load5: 0.4, load15: 0.3, memoryTotalBytes: 16 * GIB, memoryUsedBytes: 4 * GIB, swapTotalBytes: 0, swapUsedBytes: 0, diskTotalBytes: 100 * GIB, diskUsedBytes: 25 * GIB, diskReadBytesPerSec: 1024, diskWriteBytesPerSec: 2048, networkRxBytesPerSec: 4096, networkTxBytesPerSec: 8192, networkSource: 'containers', temperatureMaxCelsius: null, temperatures: [] };
const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });

const SIZES = [
  { name: 'desktop', width: 1280, height: 800 },
  { name: 'phone', width: 390, height: 844 },
];

async function open(page: Page, path: string, size: { width: number; height: number }) {
  await page.setViewportSize(size);
  await loginAs(page, USER);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', appHosting: true, sites: true, features: { studio_v2: true, hostmetrics: true, pipeline: true } })));
  await page.route('**/api/auth/me', (route) => route.fulfill(json(USER)));
  await page.route('**/api/projects/test-project/apps/', (route) => route.fulfill(json([APP])));
  await page.route('**/api/projects/test-project/apps/a1', (route) => route.fulfill(json(APP)));
  await page.route('**/api/projects/test-project/sites/', (route) => route.fulfill(json([SITE])));
  await page.route('**/api/projects/test-project/app-templates/', (route) => route.fulfill(json([])));
  await page.route('**/api/admin/monitoring/**', (route) => {
    const url = new URL(route.request().url());
    if (url.pathname.endsWith('/host')) return route.fulfill(json({ range: '1h', bucketSeconds: 60, current: SAMPLE, points: [SAMPLE] }));
    if (url.pathname.endsWith('/containers')) return route.fulfill(json({ timestamp: SAMPLE.timestamp, containers: [] }));
    return route.fulfill(json({ enabled: true, cpuPercent: 90, memoryPercent: null, diskPercent: null, temperatureCelsius: null, load5: null, networkMbps: null, windowMinutes: 5, downMinutes: 3, emails: [], webhookUrl: '', webhookSet: false }));
  });
  await page.goto(path);
}

const PAGES = [
  { name: 'containers', path: '/project/test-project/containers', h1: 'Containers' },
  { name: 'templates', path: '/project/test-project/containers/templates', h1: 'Templates' },
  { name: 'container-edit', path: '/project/test-project/containers/a1/edit', h1: 'Edit a-service-with-a-long-name' },
  { name: 'sites', path: '/project/test-project/sites', h1: 'Sites' },
  { name: 'host', path: '/admin/host', h1: 'Host' },
];

for (const { name, path, h1 } of PAGES) {
  for (const size of SIZES) {
    test(`${name} at ${size.name}: an h1 and the page does not scroll sideways`, async ({ page }) => {
      await open(page, path, size);
      await expect(page.getByRole('heading', { level: 1, name: h1 })).toBeVisible();
      expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
      await page.screenshot({ path: `${SHOTS_DIR}/${name}-${size.name}.png` });
    });
  }
}
