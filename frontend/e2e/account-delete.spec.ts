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
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: { accountdelete } })));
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

  test('delete now at the start asks for the words, sends the choice and ends on the page that says it is going', async ({ page }) => {
    await loginAs(page, USER);
    await mockConfig(page, true);
    const calls = await mockAccount(page);
    await page.route('**/api/auth/account/delete', (route) => {
      calls.push(`delete ${route.request().postData()}`);
      return route.fulfill(json({ status: 'deleting', dueAt: DUE }, 202));
    });
    await page.goto('/account/security');
    const zone = page.getByTestId('delete-account');
    await zone.getByTestId('transfer-org-team').getByLabel('New owner').selectOption('u-2');
    await zone.getByTestId('transfer-org-team').getByLabel('Your password').fill(PASSWORD);
    await zone.getByTestId('transfer-org-team').getByRole('button', { name: 'Transfer ownership' }).click();
    await expect(zone.getByTestId('delete-timing-wait')).toBeChecked();

    await zone.getByTestId('delete-timing-now').check();
    const button = zone.getByRole('button', { name: 'Delete my account now' });
    await zone.getByLabel('Your password').fill(PASSWORD);
    await zone.getByLabel(/type your email address/i).fill(USER.email);
    await expect(button).toBeDisabled();
    await zone.getByLabel(/type the words/i).fill('delete now');
    await expect(button).toBeEnabled();
    await button.click();

    await expect(page).toHaveURL(/\/account\/delete\/scheduled$/);
    await expect(page.getByTestId('deletion-now')).toContainText('cannot be undone');
    expect(calls).toContain(`delete ${JSON.stringify({ password: PASSWORD, confirm: USER.email, deleteNow: true, confirmNow: 'delete now' })}`);
  });

  test('the cancel link also offers delete now, with the password checked again', async ({ page }) => {
    await mockVaultGuardReady(page);
    await mockConfig(page, true);
    const bodies: unknown[] = [];
    await page.route('**/api/auth/account/delete/now', (route) => {
      const body = JSON.parse(route.request().postData() ?? '{}');
      bodies.push(body);
      return route.fulfill(json(body.check ? { noMail: false } : { status: 'deleting' }));
    });
    await page.goto('/account/delete/cancel#token=mailed-token');
    await expect(page.getByRole('button', { name: 'Keep my account' })).toBeVisible();
    await page.getByRole('button', { name: 'Delete now instead of waiting' }).click();
    const submit = page.getByRole('button', { name: 'Delete my account now' });
    await expect(submit).toBeDisabled();
    await page.getByLabel('Your password').fill(PASSWORD);
    await page.getByLabel(/type the words/i).fill('delete now');
    await submit.click();
    await expect(page.getByTestId('deletion-now-started')).toContainText('cannot be undone');
    expect(bodies).toContainEqual({ token: 'mailed-token', check: true });
    expect(bodies.at(-1)).toEqual({ token: 'mailed-token', confirmNow: 'delete now', password: PASSWORD });
  });

  test('the second mailed link deletes an account with no password', async ({ page }) => {
    await mockVaultGuardReady(page);
    await mockConfig(page, true);
    const bodies: unknown[] = [];
    await page.route('**/api/auth/account/delete/now', (route) => {
      bodies.push(JSON.parse(route.request().postData() ?? '{}'));
      return route.fulfill(json({ status: 'deleting' }));
    });
    await page.goto('/account/delete/now#token=second-link');
    await expect(page).toHaveURL(/\/account\/delete\/now$/);
    await page.getByRole('button', { name: 'Delete the account now' }).click();
    await expect(page.getByTestId('deletion-now-started')).toBeVisible();
    expect(bodies).toEqual([{ confirmToken: 'second-link' }]);
  });

});
