import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockProjectRole } from './helpers';

const report = {
  engine: 'postgres',
  findings: [
    { check: 'fk_without_index', category: 'performance', level: 'warning', object: 'public.orders', message: 'Foreign key orders.customer_id has no index.', fixHint: 'Add an index.' },
    { check: 'rls_disabled', category: 'security', level: 'error', object: 'public.users', message: 'Row level security is off on public.users.', fixHint: 'Enable it.' },
  ],
  checks: [],
};

test.describe('Advisors Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockProjectRole(page, 'developer');
    await page.route('**/api/provision/test-project/advisors', (route) =>
      route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(report) }),
    );
    await page.goto('/project/test-project/database/advisors');
  });

  test('renders advisors page', async ({ page }) => {
    await expect(page.getByTestId('advisors-page')).toBeVisible();
  });

  test('shows security findings first and the performance tab after', async ({ page }) => {
    await expect(page.getByTestId('advisor-finding-rls_disabled')).toContainText('public.users');
    await page.getByTestId('tab-performance').click();
    await expect(page.getByTestId('advisor-finding-fk_without_index')).toContainText('public.orders');
  });
});

test.describe('Advisors Page for a Viewer', () => {
  test('explains that advisors need the Developer role', async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockProjectRole(page, 'viewer');
    await page.goto('/project/test-project/database/advisors');
    await expect(page.getByText('Advisors are for Developers and above.')).toBeVisible();
    await expect(page.getByTestId('advisors-page')).toHaveCount(0);
  });
});
