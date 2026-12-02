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
  await page.route('**/api/schema/test-project/triggers*', (route) => route.fulfill({ json: [TRIGGER] }));
  await page.goto(path);
}

const TRIGGER = { name: 'audit_users', table: 'users', schema: 'public', event: 'INSERT', timing: 'AFTER', forEachRow: true, function: 'audit_row', enabled: true };

const PAGES = [
  { name: 'Roles', path: '/project/test-project/database/roles', h1: 'Roles', cell: 'excalibase_app' },
  { name: 'Types', path: '/project/test-project/database/types', h1: 'Types', cell: 'status_enum' },
  { name: 'Triggers', path: '/project/test-project/database/triggers', h1: 'Triggers', cell: 'audit_users' },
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

test('Indexes: an h1, and the index table scrolls inside its box', async ({ page }) => {
  await open(page, '/project/test-project/database/indexes');
  await expect(page.getByRole('heading', { level: 1, name: 'Indexes' })).toBeVisible();
  await page.getByTestId('table-selector').selectOption('users');
  await expect(page.getByText('users_email_key')).toBeVisible();
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect(await page.locator('table').evaluate((table) => getComputedStyle(table.parentElement!).overflowX)).toBe('auto');
});

test('Functions: an h1, and the create button wraps below the title and fits', async ({ page }) => {
  await open(page, '/project/test-project/database/functions');
  const heading = await page.getByRole('heading', { level: 1, name: 'Functions' }).boundingBox();
  const button = await page.getByTestId('create-function-btn').boundingBox();
  // The title block and the button do not fit one row at this width, so the row wraps.
  expect(button!.y).toBeGreaterThanOrEqual(heading!.y + heading!.height);
  const description = await page.getByText('Functions and procedures defined in this database.').boundingBox();
  expect(description!.width).toBeGreaterThan(250);
  expect(button!.x).toBeGreaterThanOrEqual(0);
  expect(button!.x + button!.width).toBeLessThanOrEqual(PHONE);
});

test('Migrations: an h1, New Migration reachable and the history scrolls inside its card', async ({ page }) => {
  await open(page, '/project/test-project/operations/migrations');
  await expect(page.getByRole('heading', { level: 1, name: 'Migrations' })).toBeVisible();
  const button = await page.getByRole('button', { name: /New Migration/ }).boundingBox();
  expect(button!.x + button!.width).toBeLessThanOrEqual(PHONE);
  await expect(page.getByText('create_users')).toBeVisible();
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  expect(await page.locator('table').evaluate((table) => getComputedStyle(table.parentElement!).overflowX)).toBe('auto');
});

test('Snapshots: an h1 and the download button within the viewport', async ({ page }) => {
  await open(page, '/project/test-project/operations/snapshots');
  await expect(page.getByRole('heading', { level: 1, name: 'Snapshots' })).toBeVisible();
  const box = await page.getByRole('button', { name: /Download snapshot/ }).boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(PHONE);
});

test('Migrations: the Apply Migration form stacks, so Version and Name each get the form width', async ({ page }) => {
  await open(page, '/project/test-project/operations/migrations');
  await page.getByRole('button', { name: /New Migration/ }).click();
  const version = await page.getByLabel('Version *').boundingBox();
  const name = await page.getByLabel('Name *').boundingBox();
  // Side by side the two fields would each be under half of the 342 px form body.
  expect(version!.width).toBeGreaterThan(250);
  expect(name!.width).toBeGreaterThan(250);
  expect(name!.y).toBeGreaterThan(version!.y);
});
