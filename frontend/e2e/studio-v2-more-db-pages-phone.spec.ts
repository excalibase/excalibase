import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints, SHOTS_DIR } from './helpers';

// EXC-762: more project pages under the Studio v2 shell have an h1 and fit a phone.

const WIDTHS = [
  { name: 'desktop', width: 1280, height: 800 },
  { name: 'phone', width: 390, height: 844 },
];

const REALTIME_TABLES = [
  { schema: 'public', table: 'a_table_with_a_rather_long_name', enabled: true },
  { schema: 'public', table: 'orders', enabled: false },
];

async function open(page: Page, path: string, size: { width: number; height: number }) {
  await page.setViewportSize(size);
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.route('**/api/projects/*/realtime/tables', (route) => route.fulfill({ json: REALTIME_TABLES }));
  await page.goto(path);
}

const PAGES = [
  { name: 'rls', path: '/project/test-project/database/rls', h1: 'Row-Level Security' },
  { name: 'realtime', path: '/project/test-project/realtime', h1: 'Realtime' },
  { name: 'api', path: '/project/test-project/api', h1: 'API' },
  { name: 'edge-functions', path: '/project/test-project/edge-functions', h1: 'Edge Functions' },
];

for (const { name, path, h1 } of PAGES) {
  for (const size of WIDTHS) {
    test(`${name} at ${size.name}: an h1 and the page does not scroll sideways`, async ({ page }) => {
      await open(page, path, size);
      await expect(page.getByRole('heading', { level: 1, name: h1 })).toBeVisible();
      expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
      await page.screenshot({ path: `${SHOTS_DIR}/${name}-${size.name}.png` });
    });
  }
}
