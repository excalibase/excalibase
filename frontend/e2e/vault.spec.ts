import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// Non-secret placeholder used only by mocked HTTP responses in these tests.
const MOCK_CREDENTIAL_PLACEHOLDER = ['mock', 'fixture', 'value'].join('-');

function mockVaultEndpoints(page: import('@playwright/test').Page) {
  // Vault status
  page.route('**/api/vault/status', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ initialized: true, sealed: false }),
    })
  );

  // The project's secret names
  page.route('**/api/provision/test-project/secrets', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        paths: [
          'projects/test-project/app-a/credentials/admin',
          'projects/test-project/app-a/credentials/auth_admin',
          'projects/test-project/app-a/credentials/excalibase_app',
          'projects/test-project/app-b/credentials/admin',
        ],
      }),
    })
  );

  // Vault secret read
  page.route('**/api/vault/secrets/**', (route) => {
    if (route.request().method() === 'GET') {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          host: 'app-a-postgres-rw.svc.cluster.local',
          port: '5432',
          username: 'admin',
          password: MOCK_CREDENTIAL_PLACEHOLDER,
          database: 'app',
        }),
      });
    }
    if (route.request().method() === 'DELETE') {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({ status: 'ok' }),
      });
    }
    return route.continue();
  });
}

test.describe('Vault Page', () => {
  test.beforeEach(async ({ page }) => {
    // The page is a platform admin's only (EXC-1070).
    await loginAs(page, { id: '1', username: 'admin', email: 'admin@test.com', role: 'platform_admin' });
    await mockProject(page);
    await mockSchemaEndpoints(page);
    await mockVaultEndpoints(page);
  });

  test('renders vault page with secrets list', async ({ page }) => {
    await page.goto('/project/test-project/vault');
    await expect(page.getByTestId('vault-page')).toBeVisible();
    await expect(page.getByTestId('vault-secrets-list')).toBeVisible();
    // Only this project's 4 secrets: other tenants and platform paths are not requested
    const rows = page.locator('[data-testid^="vault-secret-row-"]');
    await expect(rows).toHaveCount(4);
    await expect(page.getByText('other-tenant')).toHaveCount(0);
  });

  test('search filters secrets', async ({ page }) => {
    await page.goto('/project/test-project/vault');
    await page.getByTestId('vault-search').fill('app-b');
    const rows = page.locator('[data-testid^="vault-secret-row-"]');
    await expect(rows).toHaveCount(1);
  });

  test('reveal shows secret values', async ({ page }) => {
    await page.goto('/project/test-project/vault');
    // Click reveal on first secret
    const revealBtn = page.locator('[data-testid^="vault-reveal-"]').first();
    await revealBtn.click();
    // Secret values should be visible
    await expect(page.getByTestId('vault-secret-values')).toBeVisible();
    // Should show host, port, etc.
    await expect(page.getByText('app-a-postgres-rw.svc.cluster.local')).toBeVisible();
  });

  test('hide button hides revealed secret', async ({ page }) => {
    await page.goto('/project/test-project/vault');
    // Reveal
    const revealBtn = page.locator('[data-testid^="vault-reveal-"]').first();
    await revealBtn.click();
    await expect(page.getByTestId('vault-secret-values')).toBeVisible();
    // Click again to hide
    await revealBtn.click();
    await expect(page.getByTestId('vault-secret-values')).not.toBeVisible();
  });

  test('sealed vault redirects to /setup wizard', async ({ page }) => {
    // VaultGuard (added in feat/security-hardening-studio) intercepts at
    // the route level: when vault is sealed, the user is redirected to
    // the /setup wizard's unseal step instead of seeing an inline
    // "Vault is Sealed" message on VaultPage. The new mock must include
    // the threshold/progress fields VaultGuard reads.
    await page.route('**/api/vault/status', (route) =>
      route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          initialized: true,
          sealed: true,
          threshold: 1,
          shares: 1,
          progress: 0,
          type: 'shamir',
        }),
      }),
    );
    await page.goto('/project/test-project/vault');
    await expect(page).toHaveURL(/\/setup$/);
    await expect(page.getByTestId('vault-setup-unseal')).toBeVisible();
  });

  test('password field is masked in revealed view', async ({ page }) => {
    await page.goto('/project/test-project/vault');
    const revealBtn = page.locator('[data-testid^="vault-reveal-"]').first();
    await revealBtn.click();
    await expect(page.getByTestId('vault-secret-values')).toBeVisible();
    // Password should show dots, not actual value
    await expect(page.getByText('••••••••')).toBeVisible();
    // But host should show actual value
    await expect(page.getByText('app-a-postgres-rw.svc.cluster.local')).toBeVisible();
  });
});

// The names are the platform's internals (EXC-1070): a customer finds no entry and no page, and Studio asks for nothing.
test('a project owner finds no Secrets entry, no page and no request for the names', async ({ page }) => {
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await mockVaultEndpoints(page);
  const asked: string[] = [];
  page.on('request', (request) => { if (request.url().includes('/provision/test-project/secrets')) asked.push(request.url()); });
  await page.goto('/project/test-project/vault');
  await expect(page.getByTestId('not-found-page')).toBeVisible();
  await expect(page.getByRole('link', { name: 'Secrets' })).toHaveCount(0);
  expect(asked).toEqual([]);
});
