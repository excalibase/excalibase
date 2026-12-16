import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

test.describe('Tables Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await page.goto('/project/test-project/database/tables');
  });

  test('renders table list', async ({ page }) => {
    await expect(page.getByTestId('tables-page')).toBeVisible();
    await expect(page.getByTestId('table-item-users')).toBeVisible();
    await expect(page.getByTestId('table-item-orders')).toBeVisible();
  });

  test('new table button opens side panel', async ({ page }) => {
    await page.getByTestId('new-table-btn').click();
    await expect(page.getByTestId('sidepanel')).toBeVisible();
    await expect(page.getByTestId('table-name-input')).toBeVisible();
  });

  test('sidepanel closes on backdrop click', async ({ page }) => {
    await page.getByTestId('new-table-btn').click();
    await expect(page.getByTestId('sidepanel')).toBeVisible();
    await page.getByTestId('sidepanel-backdrop').click();
    await expect(page.getByTestId('sidepanel')).not.toBeVisible();
  });

  test('data view shows insert row button', async ({ page }) => {
    await page.getByTestId('table-item-users').click();
    await expect(page.getByTestId('insert-row-btn')).toBeVisible();
  });

});
