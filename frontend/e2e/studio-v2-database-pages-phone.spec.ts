import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// EXC-762 PR 8: the database pages in the panel's More tab fit a phone: the page does not scroll sideways, wide tables scroll inside themselves.

const PHONE = 390;
const TRIGGER = { name: 'audit_users', table: 'users', schema: 'public', event: 'INSERT', timing: 'AFTER', forEachRow: true, function: 'audit_row', enabled: true };
const WIDE_POLICY = {
  name: 'owners_only', table: 'orders', command: 'ALL', roles: 'authenticated', permissive: true,
  using: "((auth.jwt() ->> 'sub'::text) = (owner_id)::text) AND (status = 'open'::text) AND (region = 'ap-southeast-1'::text)",
  withCheck: "((auth.jwt() ->> 'sub'::text) = (owner_id)::text) AND (status = 'open'::text) AND (region = 'ap-southeast-1'::text)",
};

async function open(page: Page, view: string) {
  await page.setViewportSize({ width: PHONE, height: 844 });
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.route('**/api/schema/test-project/triggers*', (route) => route.fulfill({ json: [TRIGGER] }));
  await page.route('**/api/schema/*/policies*', (route) => route.fulfill({ json: [WIDE_POLICY] }));
  await page.goto(`/project/test-project?service=database&tab=more&view=${view}`);
}

const fitsPage = (page: Page) => page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth);
const tableScrollsInside = (page: Page) => page.locator('table').first().evaluate((table) => getComputedStyle(table.closest('.overflow-x-auto')!).overflowX);

for (const { view, title, cell } of [
  { view: 'roles', title: 'Roles', cell: 'excalibase_app' },
  { view: 'types', title: 'Types', cell: 'status_enum' },
  { view: 'triggers', title: 'Triggers', cell: 'audit_users' },
  { view: 'migrations', title: 'Migrations', cell: 'create_users' },
]) {
  test(`${title}: the page does not scroll sideways and the table scrolls inside itself`, async ({ page }) => {
    await open(page, view);
    await expect(page.getByRole('heading', { level: 3, name: title, exact: true })).toBeVisible();
    await expect(page.getByText(cell).first()).toBeVisible();
    expect(await fitsPage(page)).toBe(true);
    expect(await tableScrollsInside(page)).toBe('auto');
  });
}

test('Indexes: the index table scrolls inside its box', async ({ page }) => {
  await open(page, 'indexes');
  await page.getByLabel('Table').selectOption('users');
  await expect(page.getByText('users_email_key')).toBeVisible();
  expect(await fitsPage(page)).toBe(true);
  expect(await tableScrollsInside(page)).toBe('auto');
});

test('Row-level security: a wide policy table scrolls inside its box, not the page', async ({ page }) => {
  await open(page, 'rls');
  const row = page.getByTestId('policy-row-owners_only');
  await expect(row).toBeVisible();
  const box = await row.evaluate((el) => {
    const scroller = el.closest('.overflow-x-auto')!;
    return { scrolls: scroller.scrollWidth > scroller.clientWidth, width: scroller.getBoundingClientRect().width };
  });
  expect(box.scrolls).toBe(true);
  expect(box.width).toBeLessThanOrEqual(PHONE);
  expect(await fitsPage(page)).toBe(true);
});

test('Extensions: the search box and the list fit', async ({ page }) => {
  await open(page, 'extensions');
  const search = await page.getByRole('searchbox', { name: 'Search extensions' }).boundingBox();
  expect(search!.x).toBeGreaterThanOrEqual(0);
  expect(search!.x + search!.width).toBeLessThanOrEqual(PHONE);
  expect(await fitsPage(page)).toBe(true);
});

test('Functions: New function is reachable and fits', async ({ page }) => {
  await open(page, 'functions');
  const button = await page.getByRole('button', { name: 'New function' }).boundingBox();
  expect(button!.x + button!.width).toBeLessThanOrEqual(PHONE);
  expect(await fitsPage(page)).toBe(true);
});

test('Migrations: the form stacks, so Version and Name each get the form width', async ({ page }) => {
  await open(page, 'migrations');
  await page.getByRole('button', { name: 'New migration' }).click();
  const version = await page.getByLabel('Version').boundingBox();
  const name = await page.getByLabel('Name').boundingBox();
  expect(version!.width).toBeGreaterThan(250);
  expect(name!.width).toBeGreaterThan(250);
  expect(name!.y).toBeGreaterThan(version!.y);
  expect(await fitsPage(page)).toBe(true);
});

test('Snapshots: the download button is within the viewport', async ({ page }) => {
  await open(page, 'snapshots');
  const box = await page.getByRole('button', { name: 'Download snapshot' }).boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(PHONE);
  expect(await fitsPage(page)).toBe(true);
});
