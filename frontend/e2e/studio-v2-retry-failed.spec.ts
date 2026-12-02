import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// EXC-762: a failed database can be built again from its Overview, behind studio_v2 and failedretry.

const FAILED = {
  projectId: 'p1', projectName: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'FAILED', currentStage: 'FAILED', failureKind: 'timeout', noDatabase: false,
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};

// The row the server answers with; a retry turns it into a build in progress.
const state = { row: FAILED as Record<string, unknown> };

async function mockWorld(page: Page, features: Record<string, boolean>, retryAnswer: { status: number; body: unknown }, posts: string[]) {
  state.row = FAILED;
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await page.route('**/api/provision', (route) => route.fulfill(json([state.row])));
  await page.route('**/api/provision/p1', (route) => route.fulfill(json(state.row)));
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  for (const kind of ['apps', 'sites', 'functions', 'storage/buckets']) await at(`**/api/projects/p1/${kind}${kind.includes('/') ? '' : '/'}`, []);
  await at('**/api/provision/p1/backup/list', { backupEnabled: true, backups: [] });
  await page.route('**/api/provision/p1/retry', (route) => {
    posts.push(route.request().headers()['prefer'] ?? '');
    if (retryAnswer.status === 202) state.row = { ...FAILED, status: 'PROVISIONING', currentStage: 'VALIDATING', failureKind: undefined };
    return route.fulfill(json(retryAnswer.body, retryAnswer.status));
  });
}

test.describe('Studio v2, a failed database', () => {
  test('Try again asks first, then builds it again and shows the new password once', async ({ page }) => {
    const posts: string[] = [];
    await mockWorld(page, { studio_v2: true, failedretry: true, onetimecredentials: true }, { status: 202, body: { projectId: 'p1', status: 'PROVISIONING', password: 'fresh-pass-0123' } }, posts);
    await page.goto('/project/p1?service=database&tab=overview');
    await page.getByRole('button', { name: /try again/i }).click();
    await expect(page.getByRole('dialog')).toContainText('your connection string changes');
    expect(posts).toHaveLength(0);
    const refetched = page.waitForResponse((r) => r.url().endsWith('/api/provision/p1') && r.request().method() === 'GET');
    await page.getByRole('button', { name: /yes, build it again/i }).click();
    await expect(page.getByText('fresh-pass-0123')).toBeVisible();
    expect(posts).toEqual(['respond-async']);
    // The refetched project is building, no longer failed; the password stays until it is dismissed.
    await refetched;
    await expect(page.getByText('fresh-pass-0123')).toBeVisible();
    await page.getByRole('button', { name: /i have copied it/i }).click();
    await expect(page.getByText('fresh-pass-0123')).toHaveCount(0);
  });

  test('a refusal is shown plainly', async ({ page }) => {
    await mockWorld(page, { studio_v2: true, failedretry: true }, { status: 409, body: { error: 'the cleanup of the failed attempt is still finishing; try again in a few minutes' } }, []);
    await page.goto('/project/p1?service=database&tab=overview');
    await page.getByRole('button', { name: /try again/i }).click();
    await page.getByRole('button', { name: /yes, build it again/i }).click();
    await expect(page.getByRole('alert')).toContainText('still finishing');
  });

  test('without the server flag there is no button', async ({ page }) => {
    await mockWorld(page, { studio_v2: true }, { status: 404, body: {} }, []);
    // The role comes from /api/orgs: wait for it, or the absence below proves nothing.
    const rolesLoaded = page.waitForResponse((response) => response.url().endsWith('/api/orgs'));
    await page.goto('/project/p1?service=database&tab=overview');
    await rolesLoaded;
    await expect(page.getByText('Live state')).toBeVisible();
    await expect(page.getByRole('button', { name: /try again/i })).toHaveCount(0);
  });
});
