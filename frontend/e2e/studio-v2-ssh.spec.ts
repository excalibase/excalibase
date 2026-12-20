import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-966: the SSH keys page, the mailed confirm link and the database's SSH tunnel card. Mocked server.
// Every test fails on any unexpected 4xx/5xx or console error.

const ME = { id: '1', username: 'admin', email: 'admin@test.com', role: 'user', emailVerifiedAt: '2026-11-01T00:00:00Z' };
const PUB = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLEexampleEXAMPLEexample0123456789ab';
const PRIVATE = '-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----';
const SIGNATURE = '-----BEGIN SSH SIGNATURE-----\nU1NIU0lH\n-----END SSH SIGNATURE-----';
const KEY = { id: 'sshk_1', name: 'laptop', algorithm: 'ssh-ed25519', fingerprint: 'SHA256:n1Lr0pHc5k0mF0y2c6c7eOJzv6m1d2V3f4g5h6i7j8k', createdAt: '2026-12-01T00:00:00Z', expiresAt: '2099-01-01T00:00:00Z' };
const PROJECT = { projectId: 'proj-abcdefghij', projectName: 'Shop', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE', currentStage: 'COMPLETED', documentDb: true, createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-01T00:00:00Z' };
const ACCESS = {
  status: 'ready', host: '203.0.113.10', port: 2222, user: 'tunnel', hostKeyFingerprint: 'SHA256:hostKeyFingerprintOfTheBastion0123456789abc',
  knownHostsLine: '[203.0.113.10]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLEexampleEXAMPLEexample0123456789ab',
  targets: [{ engine: 'postgres', host: 'proj-abcdefghij', port: 5432 }, { engine: 'documentdb', host: 'proj-abcdefghij', port: 10260 }],
};
const COLD = { timeout: 45_000 };
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

interface World { keys: unknown[]; sent: Array<{ method: string; path: string; body: unknown }> }

async function mockWorld(page: Page, bastion = true): Promise<{ world: World; problems: string[] }> {
  const world: World = { keys: [KEY], sent: [] };
  const problems: string[] = [];
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  page.on('response', (r) => { if (/\/api\//.test(new URL(r.url()).pathname) && r.status() >= 400) problems.push(`${r.status()} ${r.url()}`); });
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({})));
  await loginAs(page, ME);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { sshbastion: bastion } });
  await at('**/api/auth/me', ME);
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await mockOrgAccess(page);
  await at('**/api/auth/mfa/', { enabled: false });
  await at('**/api/auth/email-change', { pending: null });
  await at('**/api/auth/email-change/undone*', { undone: null });
  await at('**/api/auth/sessions/', { sessions: [] });
  await at('**/api/auth/account/deletion-preview', { soloOrgs: [], sharedOrgs: [], projects: [], protectedProjects: [], unscheduledProjects: [], teamKeys: [], keys: [], suspended: false, lastAdmin: false, canDelete: true, graceDays: 7 });
  await at('**/api/projects/proj-abcdefghij/db-read-address', { projectId: PROJECT.projectId, replicas: 0, canChange: true });
  await at('**/api/projects', []);
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', maxStorageSize: '10Gi', maxApps: 2, maxProjects: 3 }]);
  await at('**/api/provision', [PROJECT]);
  await at('**/api/provision/proj-abcdefghij', PROJECT);
  await at('**/api/projects/proj-abcdefghij/db-endpoint', { projectId: PROJECT.projectId, publicEnabled: false, publicOffered: false, available: false, host: '', port: 0, database: 'app', username: 'excalibase_app', caCertificate: '-----BEGIN CERTIFICATE-----', connectionStrings: {} });
  await at('**/api/projects/proj-abcdefghij/ssh-tunnel/', { enabled: true, tunnelIgnoresAllowList: false, canChange: true, access: ACCESS });
  await page.route(/\/api\/auth\/ssh-keys\//, async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    if (request.method() === 'GET') return route.fulfill(json({ keys: world.keys, addConfirmation: 'password' }));
    world.sent.push({ method: request.method(), path, body: request.postDataJSON() });
    if (request.method() === 'DELETE') { world.keys = world.keys.filter((k) => !path.endsWith((k as typeof KEY).id)); return route.fulfill({ status: 204 }); }
    if (path.endsWith('/challenge')) return route.fulfill(json({ challenge: 'excalibase:00ff:u1:1790000000:SHA256:abc', namespace: 'excalibase-ssh-key', fingerprint: 'SHA256:abc', expiresAt: '2099-01-01T00:00:00Z' }));
    const added = { ...KEY, id: 'sshk_2', name: 'work laptop' };
    world.keys = [...world.keys, added];
    return route.fulfill(json(added, path.endsWith('/confirm') ? 200 : 201));
  });
  return { world, problems };
}

const fitsTheScreen = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth);

test('adds a key without ever sending a private one, then removes it', async ({ page }) => {
  const { world, problems } = await mockWorld(page);
  await page.goto('/account');
  await page.getByRole('link', { name: 'Manage SSH keys' }).click(COLD);
  await page.getByRole('button', { name: 'Add SSH key' }).click(COLD);
  await page.getByLabel('Name for this key').fill('work laptop');
  await page.getByLabel('Your public key').fill(PRIVATE);
  await expect(page.getByRole('alert')).toContainText('private key');
  await expect(page.getByLabel('Your public key')).toHaveValue('');
  expect(world.sent).toEqual([]);
  await page.getByLabel('Your public key').fill(`${PUB} me@host`);
  await page.getByRole('button', { name: 'Continue' }).click();
  await expect(page.getByTestId('sign-command')).toBeVisible();
  await page.getByLabel('The signature it printed').fill(SIGNATURE);
  await page.getByLabel('Your password').fill('pw-1');
  await page.getByRole('button', { name: 'Add key' }).click();
  await expect(page.getByText('Key added.')).toBeVisible();
  await expect(page.getByText('work laptop')).toBeVisible();
  await page.getByRole('button', { name: 'Remove work laptop' }).click();
  await page.getByRole('button', { name: 'Remove key' }).click();
  await expect(page.getByText('work laptop')).toHaveCount(0);
  expect(world.sent.map((s) => `${s.method} ${s.path}`)).toEqual([
    'POST /api/auth/ssh-keys/challenge', 'POST /api/auth/ssh-keys/', 'DELETE /api/auth/ssh-keys/sshk_2',
  ]);
  expect(JSON.stringify(world.sent)).not.toContain('PRIVATE');
  expect(problems).toEqual([]);
});

test('the mailed link adds the key only after the button', async ({ page }) => {
  const { world, problems } = await mockWorld(page);
  await page.goto('/account/ssh-keys/confirm#token=mailed-token');
  const button = page.getByRole('button', { name: 'Yes, add this key' });
  await expect(button).toBeVisible(COLD);
  await expect(page).toHaveURL(/\/account\/ssh-keys\/confirm$/);
  expect(world.sent).toEqual([]);
  await button.click();
  await expect(page.getByTestId('ssh-key-confirmed')).toContainText('work laptop');
  expect(world.sent).toEqual([{ method: 'POST', path: '/api/auth/ssh-keys/confirm', body: { token: 'mailed-token' } }]);
  expect(problems).toEqual([]);
});

test('with the bastion off there is no page, no link and no request', async ({ page }) => {
  const { world } = await mockWorld(page, false);
  const asked: string[] = [];
  page.on('request', (r) => { const path = new URL(r.url()).pathname; if (path.startsWith('/api/') && path.includes('ssh')) asked.push(path); });
  await page.goto('/account/ssh-keys');
  await expect(page.getByRole('heading', { name: 'Page not found' })).toBeVisible(COLD);
  await page.goto('/account');
  await expect(page.getByTestId('account-page')).toBeVisible(COLD);
  await expect(page.getByRole('link', { name: 'Manage SSH keys' })).toHaveCount(0);
  await page.goto('/project/proj-abcdefghij?service=database&tab=connect');
  await expect(page.getByTestId('db-connect')).toBeVisible(COLD);
  await expect(page.getByRole('region', { name: 'SSH tunnel' })).toHaveCount(0);
  expect(asked).toEqual([]);
  expect(world.sent).toEqual([]);
});

test('both screens fit 390 px', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockWorld(page);
  await page.goto('/account/ssh-keys');
  await page.getByRole('button', { name: 'Add SSH key' }).click(COLD);
  expect(await fitsTheScreen(page)).toBe(true);
  await page.getByLabel('Name for this key').fill('phone');
  await page.getByLabel('Your public key').fill(PUB);
  await page.getByRole('button', { name: 'Continue' }).click();
  await expect(page.getByTestId('sign-command')).toBeVisible();
  expect(await fitsTheScreen(page)).toBe(true);
  await page.screenshot({ path: 'test-results/ssh-keys-390.png', fullPage: true });
  await page.goto('/project/proj-abcdefghij?service=database&tab=connect');
  const card = page.getByRole('region', { name: 'SSH tunnel' });
  await expect(card.getByTestId('tunnel-command').first()).toContainText('-L 127.0.0.1:15432:proj-abcdefghij:5432 -p 2222 tunnel@203.0.113.10', COLD);
  await card.getByText('Settings for a GUI tool').first().click();
  expect(await fitsTheScreen(page)).toBe(true);
  await card.screenshot({ path: 'test-results/ssh-card-390.png' });
});
