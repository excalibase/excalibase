import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

test.describe('Settings Page', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
    // Deleting names what goes with the project, so the page reads the project's services first.
    await page.route('**/api/projects', (route) => route.fulfill({
      status: 200, contentType: 'application/json',
      body: JSON.stringify([{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-01-01T00:00:00Z', services: [{ kind: 'database', id: 'test-project', name: 'main', status: 'ACTIVE' }] }]),
    }));
    await page.route('**/api/projects/prj-1/apps/', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: '[]' }));
    await page.goto('/project/test-project/settings');
  });

  test('renders project settings', async ({ page }) => {
    await expect(page.getByTestId('settings-page')).toBeVisible();
    // The project ref appears in multiple connection/code blocks, so
    // the loose text query is ambiguous. Pin to the connect-section
    // block which is the page's primary identity surface.
    await expect(
      page.getByTestId('connect-section').getByText('test-project', { exact: true }),
    ).toBeVisible();
    const settingsPage = page.getByTestId('settings-page');
    // Exact: "PostgreSQL Version" also appears on the page.
    await expect(settingsPage.getByText('PostgreSQL', { exact: true })).toBeVisible();
    await expect(settingsPage.getByText('FREE', { exact: true })).toBeVisible();
  });

  test('shows danger zone with delete button', async ({ page }) => {
    await expect(page.getByText('Danger Zone')).toBeVisible();
    await expect(page.getByTestId('delete-project-btn')).toBeVisible();
  });

  test('delete project shows confirm modal with type confirmation', async ({ page }) => {
    await page.getByTestId('delete-project-btn').click();
    await expect(page.getByTestId('confirm-modal')).toBeVisible();
    await expect(page.getByTestId('confirm-input')).toBeVisible();
    // Must type project name
    await expect(page.getByTestId('modal-confirm')).toBeDisabled();
    await page.getByTestId('confirm-input').fill('test-project');
    await expect(page.getByTestId('modal-confirm')).toBeEnabled();
  });
});
