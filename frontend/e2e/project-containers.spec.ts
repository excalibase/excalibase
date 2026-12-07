import { test, expect, type Page } from '@playwright/test';
import { loginAs, SHOTS_DIR } from './helpers';

// EXC-943: a project container's page lists its services and adds a database, behind projectcontainers.

const SECRET = 'e2e-one-time-pw-0123';
const container = (services: unknown[], extra: Record<string, unknown> = {}) => ({
  id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'org-1-prj-1', createdAt: '2026-12-01T00:00:00Z', services, ...extra,
});
const web = { kind: 'app', id: 'app-1', name: 'web', status: 'ACTIVE' };

async function mockWorld(page: Page, role: string, state: { row: unknown }, posts: string[]) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { projectcontainers: true } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '9', role }]);
  await page.route('**/api/projects', (route) => route.fulfill(json([state.row])));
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
});
