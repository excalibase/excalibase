import { test, expect, Page } from '@playwright/test';
import { loginAs, mockInstances, mockSchemaEndpoints } from './helpers';

// EXC-902: users see when their database is updated and can move or switch off the window.

const PROJECT_ID = 'test-project';
const FIRST_RENDER = 20_000;
const WINDOW_URL = `**/api/provision/${PROJECT_ID}/maintenance-window`;
const WINDOW = { window: 'sunday 02:00', durationMinutes: 120, autoMinorVersionUpgrade: true, nextRunAt: '2026-12-13T02:00:00Z' };

async function json(page: Page, pattern: string | RegExp, body: unknown, status = 200) {
  await page.route(pattern, (route) =>
    route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) }),
  );
}

async function mockProject(page: Page, role: string, maintenanceupdates = true) {
  await json(page, '**/api/config', { deploymentMode: 'cloud', features: { maintenanceupdates } });
  await mockInstances(page, PROJECT_ID);
  await mockSchemaEndpoints(page, PROJECT_ID);
  await json(page, /\/api\/orgs(\?.*)?$/, [{ id: 'org-1', name: 'Org One', slug: 'org-one', tier: 'FREE', ownerId: '1', role }]);
  await json(page, `**/api/provision/${PROJECT_ID}`, {
    projectId: PROJECT_ID, projectName: 'shop', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE',
    namespace: 'org-1-test-project', status: 'ACTIVE', currentStage: 'COMPLETED', host: 'localhost', port: 5432,
    databaseName: 'app', postgresVersion: '16', backupEnabled: false,
    createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
  });
}

test.describe('Maintenance window', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page, { id: '1', username: 'dev', email: 'dev@test.com', role: 'user' });
  });

  test('shows the window and the next run', async ({ page }) => {
    await mockProject(page, 'viewer');
    await json(page, WINDOW_URL, WINDOW);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const card = page.getByTestId('maintenance-card');
    await expect(card).toContainText('Sunday 02:00 UTC for 120 minutes', { timeout: FIRST_RENDER });
    await expect(card).toContainText('13 Dec 2026, 02:00 UTC');
    await expect(card).toContainText('Only an Admin can change');
    await expect(card.getByRole('button', { name: 'Save' })).toHaveCount(0);
  });

  test('the fields use the dark input surface, not the browser white', async ({ page }) => {
    await mockProject(page, 'admin');
    await json(page, WINDOW_URL, WINDOW);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const field = page.getByTestId('maintenance-card').getByLabel('Length (minutes)');
    await expect(field).toBeVisible({ timeout: FIRST_RENDER });
    const brightness = await field.evaluate((el) => getComputedStyle(el).backgroundColor.match(/\d+/g)!.slice(0, 3).map(Number).reduce((a, b) => a + b, 0));
    expect(brightness).toBeLessThan(300);
  });

  test('an admin moves the window to another day and time', async ({ page }) => {
    await mockProject(page, 'admin');
    const puts: unknown[] = [];
    let current = WINDOW;
    await page.route(WINDOW_URL, (route) => {
      if (route.request().method() === 'PUT') {
        const change = route.request().postDataJSON();
        puts.push(change);
        current = { ...current, ...change, nextRunAt: '2026-12-16T04:30:00Z' };
        return route.fulfill({ status: 204 });
      }
      return route.fulfill({ json: current });
    });
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const card = page.getByTestId('maintenance-card');
    await expect(card.getByLabel('Day')).toHaveValue('sunday', { timeout: FIRST_RENDER });
    await card.getByLabel('Day').selectOption('wednesday');
    await card.getByLabel('Start time (UTC)').fill('04:30');
    await card.getByRole('button', { name: 'Save' }).click();
    await expect(card).toContainText('Wednesday 04:30 UTC for 120 minutes');
    await expect(card).toContainText('16 Dec 2026, 04:30 UTC');
    expect(puts).toEqual([{ window: 'wednesday 04:30', durationMinutes: 120, autoMinorVersionUpgrade: true }]);
  });

  test('an admin switches the automatic updates off', async ({ page }) => {
    await mockProject(page, 'admin');
    const puts: unknown[] = [];
    let current: Record<string, unknown> = WINDOW;
    await page.route(WINDOW_URL, (route) => {
      if (route.request().method() === 'PUT') {
        const change = route.request().postDataJSON();
        puts.push(change);
        current = { window: change.window, durationMinutes: change.durationMinutes, autoMinorVersionUpgrade: false };
        return route.fulfill({ status: 204 });
      }
      return route.fulfill({ json: current });
    });
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const card = page.getByTestId('maintenance-card');
    await card.getByLabel('Automatic minor updates').uncheck({ timeout: FIRST_RENDER });
    await card.getByRole('button', { name: 'Save' }).click();
    await expect(card).toContainText('No update is planned while automatic updates are off');
    expect(puts).toEqual([{ window: 'sunday 02:00', durationMinutes: 120, autoMinorVersionUpgrade: false }]);
  });

  test('a refused change shows the server message', async ({ page }) => {
    await mockProject(page, 'admin');
    await page.route(WINDOW_URL, (route) =>
      route.request().method() === 'PUT'
        ? route.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: 'invalid maintenance window' }) })
        : route.fulfill({ json: WINDOW }));
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const card = page.getByTestId('maintenance-card');
    await card.getByLabel('Length (minutes)').fill('90');
    await card.getByRole('button', { name: 'Save' }).click();
    await expect(card).toContainText('invalid maintenance window');
  });

  test('no card where the platform does not run the updates', async ({ page }) => {
    await mockProject(page, 'admin', false);
    await json(page, WINDOW_URL, WINDOW);
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('minor-upgrade-card')).toBeVisible({ timeout: FIRST_RENDER });
    await expect(page.getByTestId('maintenance-card')).toHaveCount(0);
  });
});
