import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockPermissionsApi, mockProject, mockProjectRole, mockSchemaEndpoints } from './helpers';

// EXC-762: Documents and a table's API permissions under the Studio v2 shell have a title and fit a phone.

const PHONE = 390;
const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify(body) });

async function open(page: Page, path: string) {
  await page.setViewportSize({ width: PHONE, height: 844 });
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await mockProjectRole(page, 'developer');
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: {} })));
  await page.route('**/api/provision/test-project', (route) => route.fulfill(json({ projectId: 'test-project', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE', currentStage: 'COMPLETED', documentDb: true })));
  await page.route('**/api/projects/test-project/documentdb/databases', (route) => route.fulfill(json({ databases: ['shop'] })));
  await page.route('**/api/projects/test-project/documentdb/databases/shop/collections', (route) => route.fulfill(json({ collections: [{ name: 'orders', type: 'collection' }] })));
  await mockPermissionsApi(page, { projectId: 'test-project', version: 1, tables: [{ table: 'public.users', role: 'anon', select: { filter: {}, columns: '*' } }], functions: [], functionPermissions: [] });
  await page.goto(path);
}

test('Documents: in the More tab, and the collections list stacks above the documents on a phone', async ({ page }) => {
  await open(page, '/project/test-project/database/documents');
  await expect(page).toHaveURL(/service=database&tab=more&view=documents$/);
  await expect(page.getByRole('heading', { level: 3, name: 'Documents', exact: true })).toBeVisible();
  const sidebar = await page.getByTestId('collection-sidebar').boundingBox();
  const content = await page.getByText('Choose a collection.').boundingBox();
  expect(sidebar!.width).toBeGreaterThan(300);
  expect(content!.y).toBeGreaterThanOrEqual(sidebar!.y + sidebar!.height - 1);
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});

// The table permissions page is the API access view of the database panel; its old URL opens it there.
test('API access: the old permissions URL opens it, the page does not scroll sideways and the new-role field fits', async ({ page }) => {
  await open(page, '/project/test-project/database/tables/public/users/permissions');
  await expect(page).toHaveURL(/service=database&tab=data&view=api&table=users$/);
  await expect(page.getByLabel('New role')).toBeVisible();
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  const field = await page.getByLabel('New role').boundingBox();
  expect(field!.x + field!.width).toBeLessThanOrEqual(PHONE);
  // Full width of its row, not a fixed-width box.
  const row = await page.getByLabel('New role').locator('xpath=..').boundingBox();
  expect(field!.width).toBeGreaterThanOrEqual(row!.width - 2);
  expect(field!.width).toBeGreaterThan(PHONE - 100);
});

