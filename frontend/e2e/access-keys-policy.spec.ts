import { test, expect, type Page } from '@playwright/test';
import { loginAs, FORCED_V2 } from './helpers';

// EXC-981: an access key carries one custom policy for life: chosen at create, kept on rotate.

const USER = { id: '1', username: 'dev', email: 'dev@test.com', role: 'user' };
const SECRET = 'example-secret-for-the-browser-test';
const KEY_ID = 'EXCKPOLICY000002';
const NEW_ID = 'EXCKNEWNEWNEW0001';
const POLICY = 'pol-deploy';
// With studio_v2 forced on the form is in a dialog and the secret has its own screen.
const V2 = FORCED_V2;
const PICKER = V2 ? 'Narrow with a policy (optional)' : 'Policy';
const openForm = async (page: Page) => { if (V2) await page.getByRole('button', { name: 'Create access key' }).first().click(); };
const secretValue = (page: Page) => page.getByRole('dialog', { name: 'Access key created' }).getByLabel('Secret', { exact: true });

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const org = (id: string, name: string, role: string) => ({ id, name, slug: id, tier: 'FREE', ownerId: '1', role });
const issued = (name: string) => ({
  token: `${NEW_ID}.${SECRET}`, accessKeyId: NEW_ID, secretAccessKey: SECRET, prefix: NEW_ID, name, scopes: 'read',
  expiresAt: '2099-01-01T00:00:00Z', policyId: POLICY,
});
const existing = {
  id: KEY_ID, accessKeyId: KEY_ID, tokenPrefix: KEY_ID, name: 'ci narrow', scopes: 'read',
  createdAt: '2026-09-27T01:00:00Z', expiresAt: '2099-01-01T00:00:00Z', policyId: POLICY,
};

async function openKeys(page: Page, role: string) {
  await loginAs(page, USER);
  await page.route('**/api/config', (route) => route.fulfill(json({
    deploymentMode: 'cloud', appHosting: true, sites: false, features: { accesskeys: true, iam: true, iamenforce: true },
  })));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([org('org-1', 'Acme', role), org('org-2', 'Other', 'viewer')])));
  await page.route('**/api/orgs/org-1/iam/policies/', (route) => route.fulfill(json({
    policies: [{ id: 'AdminAccess', name: 'AdminAccess', managed: true }, { id: POLICY, name: 'Deploy only', managed: false }],
  })));
  await page.route('**/api/provision', (route) => route.fulfill(json([
    { projectId: 'proj-1', projectName: 'storefront', orgId: 'org-1' },
    { projectId: 'proj-2', projectName: 'blog', orgId: 'org-2' },
  ])));
  await page.route('**/api/auth/me', (route) => route.fulfill(json({ ...USER })));
  await page.route('**/api/auth/tokens', (route) => (route.request().method() === 'GET' ? route.fulfill(json([existing])) : route.fallback()));
  await page.goto('/account/tokens');
}

test.describe('Access keys with a policy', () => {
  test('an admin creates a key with a custom policy, and the secret is shown once', async ({ page }) => {
    await openKeys(page, 'admin');
    let body: unknown;
    await page.route('**/api/auth/tokens', (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      body = route.request().postDataJSON();
      return route.fulfill(json(issued('narrow'), 201));
    });
    await openForm(page);
    const picker = page.getByLabel(PICKER, { exact: true });
    await expect(picker.locator('option')).toHaveText(['No policy: your own access', 'Deploy only (Acme)']);
    await picker.selectOption(POLICY);
    await expect(page.getByLabel('Project').locator('option')).toHaveText(['All projects in Acme', 'storefront']);
    await page.getByLabel('Key name').fill('narrow');
    await page.getByRole('button', { name: V2 ? 'Create key' : 'Create access key' }).click();
    if (V2) await expect(secretValue(page)).toHaveValue(SECRET);
    else await expect(page.getByTestId('new-access-key')).toContainText(SECRET);
    expect(body).toMatchObject({ name: 'narrow', policyId: POLICY });
    await expect(page.getByTestId(`access-key-${KEY_ID}`).getByTestId('key-policy')).toHaveText(V2 ? 'Policy: Deploy only' : 'Deploy only');
  });

  test('rotating keeps the policy and sends only the grace', async ({ page }) => {
    await openKeys(page, 'admin');
    let body: unknown;
    await page.route(`**/api/auth/tokens/${KEY_ID}/rotate`, (route) => {
      body = route.request().postDataJSON();
      return route.fulfill(json(issued('ci narrow'), 201));
    });
    await page.getByRole('button', { name: `Rotate ci narrow (${KEY_ID})` }).click();
    await expect(page.getByTestId('confirm-modal')).toContainText('It keeps its policy');
    await page.getByTestId('modal-confirm').click();
    if (V2) await expect(secretValue(page)).toHaveValue(SECRET);
    else await expect(page.getByTestId('new-access-key')).toContainText(SECRET);
    expect(body).toEqual({ graceSeconds: 0 });
  });

  test('revoking a policy key deletes it by its key ID', async ({ page }) => {
    await openKeys(page, 'admin');
    let deleted = '';
    await page.route(`**/api/auth/tokens/${KEY_ID}`, (route) => {
      deleted = `${route.request().method()} ${new URL(route.request().url()).pathname}`;
      return route.fulfill(json({ status: 'revoked' }));
    });
    await page.getByRole('button', { name: `${V2 ? 'Delete' : 'Revoke'} ci narrow (${KEY_ID})` }).click();
    await page.getByTestId('modal-confirm').click();
    await expect.poll(() => deleted).toBe(`DELETE /api/auth/tokens/${KEY_ID}`);
  });

  test('a developer sees the key policy id and no picker', async ({ page }) => {
    await openKeys(page, 'developer');
    await expect(page.getByTestId(`access-key-${KEY_ID}`).getByTestId('key-policy')).toHaveText(V2 ? `Policy: ${POLICY}` : POLICY);
    await openForm(page);
    await expect(page.getByRole('option', { name: 'storefront' })).toBeAttached();
    await expect(page.getByLabel(PICKER, { exact: true })).toHaveCount(0);
  });
});
