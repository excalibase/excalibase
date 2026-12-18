import { test, expect } from '@playwright/test';
import {
  loginAs, mockProject, mockSchemaEndpoints, mockProjectRole, mockPermissionsApi, SHOTS_DIR,
  type PermissionDocumentMock } from './helpers';

function initialDoc(): PermissionDocumentMock {
  return {
    projectId: 'test-project',
    version: 1,
    tables: [
      { table: 'public.orders', role: 'anon', select: { filter: {}, columns: '*' } },
      { table: 'public.orders', role: 'user', select: { filter: { id: { _eq: 'X-Excalibase-User-Id' } }, columns: ['id'] } },
    ],
    functions: [],
    functionPermissions: [],
  };
}

test.describe('Table API permissions', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await mockProjectRole(page, 'developer');
  });


  test('create a table readable by anyone', async ({ page }) => {
    const calls = await mockPermissionsApi(page, initialDoc());
    await page.goto('/project/test-project/database/tables');
    await page.getByTestId('new-table-btn').click();
    await page.getByTestId('table-name-input').fill('notes');
    const anon = page.getByLabel('Anyone can read (anon)');
    await expect(anon).not.toBeChecked();
    await expect(page.getByLabel('Signed-in users can read (user)')).not.toBeChecked();
    await anon.check();
    await page.screenshot({ path: `${SHOTS_DIR}/07-create-table-anon-read.png`, fullPage: true });
    await page.getByTestId('create-table-submit').click();
    await expect(page.getByTestId('sidepanel')).toHaveCount(0);
    expect(calls).toEqual([
      {
        method: 'PUT',
        path: '/api/provision/test-project/permissions/tables/public.notes/roles/anon/select',
        body: { filter: {}, columns: '*' },
      },
    ]);
  });

  test('a viewer cannot open the grid', async ({ page }) => {
    await mockProjectRole(page, 'viewer');
    await mockPermissionsApi(page, initialDoc());
    await page.goto('/project/test-project/database/tables/public/orders/permissions');
    await expect(page.getByText('developers and above')).toBeVisible();
    await expect(page.getByTestId('perm-cell-anon-select')).toHaveCount(0);
  });
});
