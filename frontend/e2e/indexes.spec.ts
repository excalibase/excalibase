import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

test.describe('Indexes Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await page.goto('/project/test-project/database/indexes');
  });

  test('renders indexes page', async ({ page }) => {
    await expect(page.getByTestId('indexes-page')).toBeVisible();
  });

});
