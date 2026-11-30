import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// EXC-858: the auth users, auth sessions and storage pages, behind studio_v2.

const ORG_ROLE = { current: 'owner' };

const PROJECT = {
  projectId: 'p1', projectName: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status: 'ACTIVE', currentStage: 'COMPLETED', port: 5432, databaseName: 'app', username: 'excalibase_app',
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z',
};

const USERS = [
  { id: 1, email: 'alice@test.com', full_name: 'Alice A', role: 'user', enabled: true, created_at: '2026-10-01T00:00:00Z', updated_at: '2026-10-01T00:00:00Z', last_login_at: null },
  { id: 2, email: 'bob@test.com', full_name: 'Bob B', role: 'user', enabled: true, created_at: '2026-10-02T00:00:00Z', updated_at: '2026-10-02T00:00:00Z', last_login_at: null },
];

interface World {
  calls: string[];
  storageFails: boolean;
}

async function mockWorld(page: Page, world: World) {
  const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { studio_v2: true } });
  await page.route('**/api/orgs', (route) => route.fulfill(json([{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: ORG_ROLE.current }])));
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/p1', PROJECT);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/auth/users', USERS);
  await page.route('**/api/projects/p1/auth/users/*', (route) => {
    world.calls.push(`${route.request().method()} ${new URL(route.request().url()).pathname}`);
    return route.fulfill(json({}));
  });
  await at('**/api/projects/p1/auth/sessions', [
    { id: 1, user_id: 1, email: 'alice@test.com', expiry_date: '2999-01-01T00:00:00Z', created_at: '2026-11-01T00:00:00Z', revoked: false },
    { id: 2, user_id: 2, email: 'bob@test.com', expiry_date: '2999-01-01T00:00:00Z', created_at: '2026-11-01T00:00:00Z', revoked: true },
  ]);
  await page.route('**/api/projects/p1/end-users*', (route) => route.fulfill(json({ users: [], total: 0 })));
  await page.route('**/api/projects/p1/storage/buckets', (route) =>
    route.fulfill(world.storageFails ? json({ error: 'storage is down' }, 502) : json([{ id: 'b1', name: 'photos', public: false }])));
  await page.route(/\/api\/projects\/p1\/storage\/buckets\/photos\/objects/, (route) => {
    if (route.request().method() === 'DELETE') {
      world.calls.push(`DELETE ${new URL(route.request().url()).pathname}`);
      return route.fulfill(json({}));
    }
    return route.fulfill(json({ objects: [{ id: 'o1', bucketId: 'b1', key: 'cat.png', size: 2048, mimeType: 'image/png', createdAt: '2026-11-01T00:00:00Z', updatedAt: '2026-11-01T00:00:00Z' }] }));
  });
}

for (const [name, size] of [['desktop', { width: 1280, height: 800 }], ['phone', { width: 390, height: 800 }]] as const) {
  test.describe(`Studio v2 auth and storage, ${name}`, () => {
    let world: World;

    test.beforeEach(async ({ page }) => {
      ORG_ROLE.current = 'owner';
      world = { calls: [], storageFails: false };
      await page.setViewportSize(size);
      await mockWorld(page, world);
    });

    test('users: search, then disable one', async ({ page }) => {
      await page.goto('/project/p1/auth/users');
      await expect(page.getByRole('heading', { level: 1, name: 'Users' })).toBeVisible();
      await page.getByRole('searchbox', { name: 'Search users' }).fill('bob');
      await expect(page.getByText('alice@test.com')).toHaveCount(0);
      await page.getByRole('button', { name: 'Disable bob@test.com' }).click();
      await expect.poll(() => world.calls).toContain('PATCH /api/projects/p1/auth/users/2');
    });

    test('users: a developer cannot manage them', async ({ page }) => {
      ORG_ROLE.current = 'developer';
      await page.goto('/project/p1/auth/users');
      await expect(page.getByTestId('auth-users-readonly')).toContainText('Admin');
      await expect(page.getByRole('button', { name: /Disable|Delete/ })).toHaveCount(0);
    });

    test('sessions: active and revoked are told apart', async ({ page }) => {
      await page.goto('/project/p1/auth/sessions');
      await expect(page.getByRole('heading', { level: 2, name: 'Active (1)' })).toBeVisible();
      await expect(page.getByRole('heading', { level: 2, name: 'Expired or revoked (1)' })).toBeVisible();
      await expect(page.getByRole('cell', { name: 'Revoked', exact: true })).toBeVisible();
    });

    test('storage: browse files and delete one after confirming', async ({ page }) => {
      await page.goto('/project/p1/storage');
      await expect(page.getByRole('heading', { level: 1, name: 'Storage' })).toBeVisible();
      await expect(page.getByText('cat.png')).toBeVisible();
      await page.getByRole('button', { name: 'Delete cat.png' }).click();
      await page.getByRole('dialog').getByRole('button', { name: 'Delete file' }).click();
      await expect.poll(() => world.calls).toContain('DELETE /api/projects/p1/storage/buckets/photos/objects/cat.png');
    });

    test('storage: a viewer can browse but not change', async ({ page }) => {
      ORG_ROLE.current = 'viewer';
      await page.goto('/project/p1/storage');
      await expect(page.getByTestId('storage-readonly')).toContainText('Viewer');
      await expect(page.getByText('cat.png')).toBeVisible();
      await expect(page.getByRole('button', { name: /Upload|New bucket|Delete/ })).toHaveCount(0);
    });

    test('storage: a failing bucket list shows the reason', async ({ page }) => {
      world.storageFails = true;
      await page.goto('/project/p1/storage');
      await expect(page.getByRole('alert')).toContainText('storage is down');
    });
  });
}
