import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockVaultGuardReady } from './helpers';

// EXC-989: an account's own deletion on the account security page, behind accountdelete.

const USER = { id: 'me', username: 'dev', email: 'dev@test.com', role: 'user' };
const ORG = { id: 'org-team', name: 'Acme team', slug: 'acme', tier: 'FREE', ownerId: 'me', role: 'owner' };
const PASSWORD = ['Acct', '9', 'pass'].join('');
const DUE = '2026-12-19T10:00:00Z';

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

const preview = (shared: boolean) => ({
  soloOrgs: [{ id: 'org-solo', name: 'Side projects', otherMembers: 0 }],
  sharedOrgs: shared ? [{ id: ORG.id, name: ORG.name, otherMembers: 1 }] : [],
  projects: [{ id: 'p-1', name: 'storefront', orgId: 'org-solo', status: 'ACTIVE', deletionProtection: false }],
  protectedProjects: [], unscheduledProjects: [], teamKeys: [], keys: [],
  suspended: false, lastAdmin: false, canDelete: !shared, graceDays: 7,
});

async function mockConfig(page: Page, accountdelete: boolean) {
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: { accountdelete, studio_v2: false } })));
}

// A stateful stand-in: the shared org blocks until it is transferred.
async function mockAccount(page: Page) {
  const calls: string[] = [];
  let shared = true;
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([ORG])));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/auth/me', (route) => route.fulfill(json(USER)));
  await page.route('**/api/auth/mfa/', (route) => route.fulfill(json({ enabled: false })));
  await page.route('**/api/auth/account/deletion-preview', (route) => {
    calls.push('preview');
    return route.fulfill(json(preview(shared)));
  });
  await page.route(`**/api/orgs/${ORG.id}/members`, (route) => route.fulfill(json([
    { orgId: ORG.id, userId: 'me', role: 'owner', email: USER.email, username: 'dev' },
    { orgId: ORG.id, userId: 'u-2', role: 'admin', email: 'bo@test.com', username: 'bo' },
  ])));
  await page.route(`**/api/orgs/${ORG.id}/transfer-ownership`, (route) => {
    calls.push(`transfer ${route.request().postData()}`);
    shared = false;
    return route.fulfill(json({ status: 'transferred', orgId: ORG.id, ownerId: 'u-2' }));
  });
  await page.route('**/api/auth/account/delete', (route) => {
    calls.push(`delete ${route.request().postData()}`);
    return route.fulfill(json({ status: 'pending', dueAt: DUE }, 202));
  });
  return calls;
}

test.describe('Account deletion', () => {
  test('hidden while accountdelete is off', async ({ page }) => {
    await loginAs(page, USER);
    await mockConfig(page, false);
    const calls = await mockAccount(page);
    const config = page.waitForResponse('**/api/config');
    await page.goto('/account/security');
    await config;
    await expect(page.getByRole('button', { name: 'Set up two-step sign-in' })).toBeVisible();
    // Let the gate act on the answered config before asserting that nothing appeared.
    await page.waitForLoadState('networkidle');
    await expect(page.getByTestId('delete-account')).toHaveCount(0);
    expect(calls).toEqual([]);
  });

  test('a shared org is handed over, then the account is deleted and the scheduled page shows the date', async ({ page }) => {
    await loginAs(page, USER);
    await mockConfig(page, true);
    const calls = await mockAccount(page);
    await page.goto('/account/security');

    const zone = page.getByTestId('delete-account');
    const transfer = zone.getByTestId(`transfer-${ORG.id}`);
    await expect(transfer).toContainText(ORG.name);
    await expect(zone.getByRole('button', { name: 'Delete my account' })).toHaveCount(0);
    await transfer.getByLabel('New owner').selectOption('u-2');
    await transfer.getByLabel('Your password').fill(PASSWORD);
    await transfer.getByRole('button', { name: 'Transfer ownership' }).click();

    const button = zone.getByRole('button', { name: 'Delete my account' });
    await expect(button).toBeDisabled();
    await expect(zone).toContainText('7 days');
    await expect(zone).toContainText('storefront');
    await zone.getByLabel('Your password').fill(PASSWORD);
    await zone.getByLabel(/type your email address/i).fill(USER.email);
    await button.click();

    await expect(page).toHaveURL(/\/account\/delete\/scheduled$/);
    await expect(page.getByTestId('deletion-scheduled')).toContainText('cancel link');
    expect(calls).toContain(`transfer ${JSON.stringify({ userId: 'u-2', password: PASSWORD })}`);
    expect(calls).toContain(`delete ${JSON.stringify({ password: PASSWORD, confirm: USER.email })}`);
    expect(await page.evaluate(() => localStorage.getItem('auth_user'))).toBeNull();
  });

  test('the mailed cancel link keeps the account without a session', async ({ page }) => {
    await mockVaultGuardReady(page);
    await mockConfig(page, true);
    const tokens: string[] = [];
    await page.route('**/api/auth/account/delete/cancel', (route) => {
      tokens.push(JSON.parse(route.request().postData() ?? '{}').token);
      return route.fulfill(json({ status: 'restored' }));
    });
    await page.goto('/account/delete/cancel#token=mailed-token');
    await expect(page).toHaveURL(/\/account\/delete\/cancel$/);
    await page.getByRole('button', { name: 'Keep my account' }).click();
    await expect(page.getByTestId('deletion-cancelled')).toContainText('Sign in again');
    expect(tokens).toEqual(['mailed-token']);
  });

  test('the cancel page is not offered while accountdelete is off', async ({ page }) => {
    await mockVaultGuardReady(page);
    await mockConfig(page, false);
    await page.goto('/account/delete/cancel#token=mailed-token');
    await expect(page.getByTestId('feature-unavailable')).toBeVisible();
    await expect(page.getByRole('button', { name: 'Keep my account' })).toHaveCount(0);
  });
});
