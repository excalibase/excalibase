import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// EXC-762: database pages under the Studio v2 shell have a title and their wide tables scroll inside themselves on a phone.

const PHONE = 390;

async function open(page: Page, path: string) {
  await page.setViewportSize({ width: PHONE, height: 844 });
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.goto(path);
}

const PAGES = [
  { name: 'Roles', path: '/project/test-project/database/roles', h1: 'Roles', cell: 'excalibase_app' },
  { name: 'Types', path: '/project/test-project/database/types', h1: 'Types', cell: 'status_enum' },
];

for (const { name, path, h1, cell } of PAGES) {
  test(`${name}: an h1, the page does not scroll sideways and the table scrolls inside itself`, async ({ page }) => {
    await open(page, path);
    await expect(page.getByRole('heading', { level: 1, name: h1 })).toBeVisible();
    await expect(page.getByText(cell)).toBeVisible();
    expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    const overflowX = await page.locator('table').evaluate((table) => getComputedStyle(table.parentElement!).overflowX);
    expect(overflowX).toBe('auto');
  });
}

test('Extensions: an h1, and the search box wraps below the title and fits', async ({ page }) => {
  await open(page, '/project/test-project/database/extensions');
  const heading = await page.getByRole('heading', { level: 1, name: 'Extensions' }).boundingBox();
  const search = await page.getByTestId('ext-search').boundingBox();
  // The title block and the 256 px search box do not fit one row at this width, so the row wraps.
  expect(search!.y).toBeGreaterThanOrEqual(heading!.y + heading!.height);
  // Wrapped, the title block keeps the row's width; unwrapped it would be squeezed beside the box.
  const description = await page.getByText('Postgres extensions installed in this database').boundingBox();
  expect(description!.width).toBeGreaterThan(250);
  expect(search!.x).toBeGreaterThanOrEqual(0);
  expect(search!.x + search!.width).toBeLessThanOrEqual(PHONE);
});
