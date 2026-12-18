import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

test.describe('Roles Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await page.goto('/project/test-project/database/roles');
  });

  test('renders roles table', async ({ page }) => {
    await expect(page.getByTestId('roles-page')).toBeVisible();
    await expect(page.getByTestId('role-row-postgres')).toBeVisible();
    await expect(page.getByTestId('role-row-excalibase_app')).toBeVisible();
  });

});
