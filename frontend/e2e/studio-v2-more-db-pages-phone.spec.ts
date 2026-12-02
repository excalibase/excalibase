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

const EDGE_FUNCTION = {
  id: 'hello',
  projectId: 'test-project',
  name: 'Hello World',
  files: [],
  active: true,
  version: 1,
  createdAt: '2026-01-01T00:00:00Z',
  updatedAt: '2026-01-01T00:00:00Z',
};

const WIDE_POLICY = {
  name: 'owners_only',
  table: 'orders',
  command: 'ALL',
  roles: 'authenticated',
  using: "((auth.jwt() ->> 'sub'::text) = (owner_id)::text) AND (status = 'open'::text) AND (region = 'ap-southeast-1'::text)",
  withCheck: "((auth.jwt() ->> 'sub'::text) = (owner_id)::text) AND (status = 'open'::text) AND (region = 'ap-southeast-1'::text)",
  permissive: true,
};

async function open(page: Page, path: string, size: { width: number; height: number }) {
  await page.setViewportSize(size);
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.route('**/api/schema/*/policies*', (route) => route.fulfill({ json: [WIDE_POLICY] }));
  await page.route('**/api/projects/*/functions', (route) => route.fulfill({ json: [EDGE_FUNCTION] }));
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

test('edge functions at phone: the detail panel gets the width of the page, below the list', async ({ page }) => {
  await open(page, '/project/test-project/edge-functions', WIDTHS[1]);
  const hint = page.getByText('Select a function to view its source, test, and logs');
  await expect(hint).toBeVisible();
  const detail = await hint.evaluate((el) => el.parentElement!.getBoundingClientRect().toJSON());
  const list = await page.getByTestId('fn-item-hello').evaluate((el) => el.closest('div.overflow-hidden')!.getBoundingClientRect().toJSON());
  expect(detail.width).toBeGreaterThan(300);
  expect(detail.top).toBeGreaterThanOrEqual(list.bottom);
});

test('rls at phone: a wide policy table scrolls inside its box, not the page', async ({ page }) => {
  await open(page, '/project/test-project/database/rls', WIDTHS[1]);
  const row = page.getByTestId('policy-row-owners_only');
  await expect(row).toBeVisible();
  const box = await row.evaluate((el) => {
    const scroller = el.closest('div.overflow-x-auto')!;
    return { scrolls: scroller.scrollWidth > scroller.clientWidth, width: scroller.getBoundingClientRect().width };
  });
  expect(box.scrolls).toBe(true);
  expect(box.width).toBeLessThanOrEqual(390);
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
