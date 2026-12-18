import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

test.describe('RLS Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await page.goto('/project/test-project/database/rls');
  });

  test('renders policies grouped by table when present', async ({ page }) => {
    // Override with policies
    await page.route('**/api/schema/test-project/policies*', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify([
          { name: 'user_select', table: 'users', command: 'SELECT', roles: 'authenticated', using: 'auth.uid() = id', withCheck: null, permissive: true },
        ]),
      })
    );
    await page.goto('/project/test-project/database/rls');
    await expect(page.getByTestId('policy-row-user_select')).toBeVisible();
  });
});
