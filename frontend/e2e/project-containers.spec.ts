import { test, expect, type Page } from '@playwright/test';
import { FORCED_V2, loginAs, SHOTS_DIR } from './helpers';

// EXC-943: a project container's page lists its services and adds a database, behind projectcontainers.

const SECRET = 'e2e-one-time-pw-0123';
const container = (services: unknown[], extra: Record<string, unknown> = {}) => ({
  id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'org-1-prj-1', createdAt: '2026-12-01T00:00:00Z', services, ...extra,
});
const web = { kind: 'app', id: 'app-1', name: 'web', status: 'ACTIVE' };

async function mockWorld(page: Page, role: string, state: { row: unknown }, posts: string[], extraFeatures: Record<string, boolean> = {}, mysql = false) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', mysql, features: { projectcontainers: true, ...extraFeatures } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '9', role }]);
  await page.route('**/api/projects', (route) => route.fulfill(json([state.row])));
  await at('**/api/mysql/catalog', { defaultVersion: '8.4.10', versions: [{ version: '8.4.10' }] });
  await at('**/api/provision', [{ projectId: 'db-1', projectName: 'main', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', namespace: 'ns', status: 'ACTIVE', currentStage: 'COMPLETED', createdAt: '2026-12-01T00:00:00Z' }]);
  await at('**/api/provision/db-1', { projectId: 'db-1', projectName: 'main', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', namespace: 'ns', status: 'ACTIVE', currentStage: 'COMPLETED', createdAt: '2026-12-01T00:00:00Z' });
  await at('**/api/postgres/catalog', { majors: [{ major: '17', available: true, documentDb: false }] });
  await page.route('**/api/projects/prj-1/databases', (route) => {
    posts.push(route.request().headers()['prefer'] ?? '');
    state.row = container([{ kind: 'database', id: 'db-1', name: 'main', status: 'PROVISIONING' }, web]);
    return route.fulfill(json({ projectId: 'db-1', status: 'PROVISIONING', password: SECRET }, 202));
  });
}

test.describe('project container page', () => {
  test('an owner adds a database, sees the password once, then the build finishes', async ({ page }) => {
    const state = { row: container([web]) };
    const posts: string[] = [];
    await mockWorld(page, 'owner', state, posts);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('service-row')).toHaveCount(1);
    await page.screenshot({ path: `${SHOTS_DIR}/containers-1-services.png` });
    await page.getByRole('button', { name: /add database/i }).click();
    await page.getByTestId('pg-version-17').click();
    await page.getByTestId('add-database-submit').click();
    await expect(page.getByTestId('otp-password')).toHaveText(SECRET);
    await expect(page.getByText(/will not be shown again/i)).toBeVisible();
    await page.screenshot({ path: `${SHOTS_DIR}/containers-2-password.png` });
    expect(posts).toEqual(['respond-async']);
    expect(await page.evaluate(() => JSON.stringify({ ...localStorage }))).not.toContain(SECRET);
    expect(page.url()).not.toContain(SECRET);
    await page.getByRole('button', { name: /saved it/i }).click();
    await expect(page.getByText(SECRET)).toHaveCount(0);
    await expect(page.getByTestId('service-row').first()).toContainText('Provisioning');
    state.row = container([{ kind: 'database', id: 'db-1', name: 'main', status: 'ACTIVE' }, web]);
    await expect(page.getByTestId('service-row').first()).toContainText('Active', { timeout: 15_000 });
    await page.screenshot({ path: `${SHOTS_DIR}/containers-3-active.png` });
  });

  test('a developer sees the button disabled with the reason', async ({ page }) => {
    await mockWorld(page, 'developer', { row: container([web]) }, []);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('service-row')).toHaveCount(1);
    await expect(page.getByRole('button', { name: /add database/i })).toBeDisabled();
    await expect(page.getByText(/only an owner or admin/i)).toBeVisible();
    await page.screenshot({ path: `${SHOTS_DIR}/containers-4-developer.png` });
  });

  test('a failed add shows its reason', async ({ page }) => {
    const failure = { kind: 'no_capacity', message: 'There is no room to run it right now.', at: '2026-12-02T00:00:00Z' };
    await mockWorld(page, 'owner', { row: container([web], { addFailure: failure }) }, []);
    await page.goto('/projects/prj-1');
    await expect(page.getByTestId('add-failure')).toContainText('no room');
    await page.screenshot({ path: `${SHOTS_DIR}/containers-5-failed.png` });
  });

  test('the project list, the switcher and a database page reach the container', async ({ page }) => {
    await mockWorld(page, 'owner', { row: container([{ kind: 'database', id: 'db-1', name: 'main', status: 'ACTIVE' }, web]) }, []);
    await page.goto('/instances');
    const links = page.getByTestId('container-links');
    await expect(links.getByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/prj-1');
    await page.screenshot({ path: `${SHOTS_DIR}/containers-6-nav-list.png` });
    await page.goto('/project/db-1');
    const back = page.getByTestId('container-back-link');
    await expect(back).toHaveText('shop');
    // The two layouts name the switcher and its container entry differently.
    if (FORCED_V2) {
      await page.getByRole('button', { name: /^Project: / }).click();
      await expect(page.getByRole('option', { name: 'Project container: shop' })).toBeVisible();
    } else {
      await page.getByTestId('project-switcher').click();
      await expect(page.getByRole('button', { name: 'Project container: shop' })).toBeVisible();
    }
    await page.screenshot({ path: `${SHOTS_DIR}/containers-7-nav-database.png` });
    await back.click();
    await expect(page.getByTestId('project-container-page')).toBeVisible();
    await expect(page.getByTestId('project-container-page').getByRole('link', { name: /Projects/ })).toHaveAttribute('href', '/instances');
  });

  test('the add form offers MySQL', async ({ page }) => {
    await mockWorld(page, 'owner', { row: container([web]) }, [], {}, true);
    await page.goto('/projects/prj-1');
    await page.getByRole('button', { name: /add database/i }).click();
    await page.getByTestId('add-engine-MYSQL').click();
    await expect(page.getByTestId('mysql-version-8.4.10')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('add-engine-MYSQL')).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByTestId('add-engine-POSTGRESQL')).toHaveAttribute('aria-pressed', 'false');
    await page.mouse.move(0, 0);
    await page.waitForTimeout(400);
    await page.screenshot({ path: `${SHOTS_DIR}/containers-8-form-mysql.png` });
  });

  test('the add form has no MySQL where the server cannot create it', async ({ page }) => {
    await mockWorld(page, 'owner', { row: container([web]) }, []);
    await page.goto('/projects/prj-1');
    await page.getByRole('button', { name: /add database/i }).click();
    await expect(page.getByTestId('pg-version-17')).toBeVisible();
    await expect(page.getByTestId('add-engine-MYSQL')).toHaveCount(0);
  });
});
