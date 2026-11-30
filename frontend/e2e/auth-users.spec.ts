import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockProjectRole, mockSchemaEndpoints } from './helpers';

// The project's end users come from the control plane's end-users route (project admins only).
const END_USERS = {
  users: [
    { id: 1, email: 'alice@test.com', role: 'user', allowedRoles: ['user'] },
    { id: 2, email: 'bob@test.com', role: 'editor', allowedRoles: ['editor'] },
  ],
  total: 2,
};

test.describe('Auth Users Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await page.route('**/api/projects/test-project/end-users/**', (route) =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(END_USERS) }),
    );
  });

  test('an admin sees the end users', async ({ page }) => {
    await mockProjectRole(page, 'admin');
    await page.goto('/project/test-project/auth/users');
    await expect(page.getByTestId('auth-users-page')).toBeVisible();
    await expect(page.getByTestId('end-user-1')).toContainText('alice@test.com');
    await expect(page.getByTestId('end-user-2')).toContainText('bob@test.com');
  });

  test('a developer is told only admins see them', async ({ page }) => {
    await mockProjectRole(page, 'developer');
    await page.goto('/project/test-project/auth/users');
    await expect(page.getByText(/Only project admins and owners/)).toBeVisible();
    await expect(page.getByText('alice@test.com')).toHaveCount(0);
  });

  test('there is no Sessions page to open', async ({ page }) => {
    await mockProjectRole(page, 'admin');
    await page.goto('/project/test-project/auth/users');
    await expect(page.getByTestId('auth-users-page')).toBeVisible();
    await expect(page.getByRole('link', { name: 'Sessions' })).toHaveCount(0);
  });
});
