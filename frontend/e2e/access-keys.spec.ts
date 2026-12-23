import { test, expect, type Page } from '@playwright/test';
import { readFileSync } from 'node:fs';
import { loginAs } from './helpers';

// EXC-981: the Access keys page, behind the accesskeys feature, 

const USER = { id: '1', username: 'dev', email: 'dev@test.com', role: 'user' };
const ORG = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' };
const SECRET = 'example-secret-for-the-browser-test';
const KEY_ID = 'EXCKAAAA1111BBBB';
const NEW_ID = 'EXCKNEWNEWNEW0001';

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

const existing = {
  id: KEY_ID, accessKeyId: KEY_ID, tokenPrefix: KEY_ID, name: 'ci deploy', scopes: 'read',
  createdAt: '2026-09-27T01:00:00Z', expiresAt: '2099-01-01T00:00:00Z', lastUsed: '2026-10-01T08:00:00Z',
};
const issued = (name: string) => ({
  token: `${NEW_ID}.${SECRET}`, accessKeyId: NEW_ID, secretAccessKey: SECRET, prefix: NEW_ID, name, scopes: 'read', expiresAt: '2099-01-01T00:00:00Z',
});

async function mockConsole(page: Page, opts: { accesskeys: boolean }) {
  await page.route('**/api/config', (route) => route.fulfill(json({
    deploymentMode: 'cloud', appHosting: true, sites: false, features: { accesskeys: opts.accesskeys },
  })));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([ORG])));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/auth/me', (route) => route.fulfill(json({ ...USER })));
  await page.route('**/api/auth/tokens', (route) => {
    if (route.request().method() === 'GET') return route.fulfill(json([existing]));
    return route.continue();
  });
}

// The create form is in a dialog that turns into the one-time secret screen.
async function startCreate(page: Page) {
  await page.getByRole('button', { name: 'Create access key' }).first().click();
}
const submitCreate = (page: Page) => page.getByRole('button', { name: 'Create key' }).click();
const secretScreen = (page: Page) => page.getByRole('dialog', { name: 'Access key created' });

async function openKeys(page: Page, opts: { accesskeys: boolean }) {
  await loginAs(page, USER);
  await mockConsole(page, opts);
  await page.goto('/account/tokens');
}

test.describe('Access keys', () => {
  test('lists the key with its ID, dates and status', async ({ page }) => {
    await openKeys(page, { accesskeys: true });
    const row = page.getByTestId(`access-key-${KEY_ID}`);
    await expect(row).toContainText(KEY_ID);
    await expect(row).toContainText('ci deploy');
    await expect(row.getByTestId('key-status')).toHaveText('Active');
    await expect(page.getByText('You hold 1 of 2 active access keys.')).toBeVisible();
  });

  test('creating shows the secret once, saves a safe CSV, and forgets the secret', async ({ page }) => {
    await openKeys(page, { accesskeys: true });
    let body: unknown;
    await page.route('**/api/auth/tokens', (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      body = route.request().postDataJSON();
      return route.fulfill(json(issued('=HYPERLINK("http://x")'), 201));
    });
    await startCreate(page);
    await page.getByLabel('Key name').fill('=HYPERLINK("http://x")');
    await submitCreate(page);

    const notice = secretScreen(page);
    await expect(notice.getByLabel('Key id', { exact: true })).toHaveValue(NEW_ID);
    await expect(notice.getByLabel('Secret', { exact: true })).toHaveValue(SECRET);
    expect(body).toMatchObject({ name: '=HYPERLINK("http://x")', scopes: ['read'], expiresIn: '90d' });

    const download = page.waitForEvent('download');
    await notice.getByRole('button', { name: 'Download .csv' }).click();
    const file = await download;
    expect(file.suggestedFilename()).toBe(`excalibase-access-key-${NEW_ID}.csv`);
    const csv = readFileSync(await file.path(), 'utf8');
    expect(csv).toContain(`"${SECRET}"`);
    expect(csv).toContain(`"'=HYPERLINK(""http://x"")"`);

    await notice.getByRole('button', { name: 'I have saved it' }).click();
    await expect(page.getByText(SECRET)).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Create access key' }).first()).toBeFocused();
    expect(page.url()).not.toContain(SECRET);
    const stored = await page.evaluate(() => JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage }));
    expect(stored).not.toContain(SECRET);
    expect(await page.content()).not.toContain(SECRET);
  });

  test('a third key is refused with the server reason', async ({ page }) => {
    await openKeys(page, { accesskeys: true });
    await page.route('**/api/auth/tokens', (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      return route.fulfill(json({ error: 'you already hold 2 active access keys: revoke one, then create another' }, 409));
    });
    await startCreate(page);
    await page.getByLabel('Key name').fill('third');
    await submitCreate(page);
    await expect(page.getByRole('alert')).toContainText('revoke one, then create another');
    await expect(secretScreen(page)).toHaveCount(0);
  });

  test('rotating with a grace sends it and shows the new secret', async ({ page }) => {
    await openKeys(page, { accesskeys: true });
    let body: unknown;
    await page.route(`**/api/auth/tokens/${KEY_ID}/rotate`, (route) => {
      body = route.request().postDataJSON();
      return route.fulfill(json(issued('ci deploy'), 201));
    });
    await page.getByRole('button', { name: `Rotate ci deploy (${KEY_ID})` }).click();
    await page.getByRole('radio', { name: 'Keep the old key for 15 minutes' }).check();
    await page.getByTestId('modal-confirm').click();
    await expect(secretScreen(page).getByLabel('Secret', { exact: true })).toHaveValue(SECRET);
    expect(body).toEqual({ graceSeconds: 900 });
  });

  test('expiring a key asks first and ends it by its ID, one second from now', async ({ page }) => {
    await openKeys(page, { accesskeys: true });
    let sent: { path: string; body: unknown } | undefined;
    await page.route(`**/api/auth/tokens/${KEY_ID}/expire`, (route) => {
      sent = { path: new URL(route.request().url()).pathname, body: route.request().postDataJSON() };
      return route.fulfill(json({ expiresAt: '2026-12-19T10:00:01Z', changed: true }));
    });
    await page.getByRole('button', { name: `Expire ci deploy (${KEY_ID})` }).click();
    expect(sent).toBeUndefined();
    await expect(page.getByTestId('confirm-modal')).toContainText(`"ci deploy" (${KEY_ID})`);
    await expect(page.getByRole('radio', { name: 'Expire now' })).toBeChecked();
    await page.getByTestId('modal-confirm').click();
    await expect.poll(() => sent).toEqual({ path: `/api/auth/tokens/${KEY_ID}/expire`, body: { expiresInSeconds: 1 } });
  });

  test('revoking names the key and deletes by its ID', async ({ page }) => {
    await openKeys(page, { accesskeys: true });
    let deleted = '';
    await page.route(`**/api/auth/tokens/${KEY_ID}`, (route) => {
      deleted = `${route.request().method()} ${new URL(route.request().url()).pathname}`;
      return route.fulfill(json({ status: 'revoked' }));
    });
    await page.getByRole('button', { name: `Delete ci deploy (${KEY_ID})` }).click();
    await expect(page.getByTestId('confirm-modal')).toContainText(`"ci deploy" (${KEY_ID})`);
    await page.getByTestId('modal-confirm').click();
    await expect.poll(() => deleted).toBe(`DELETE /api/auth/tokens/${KEY_ID}`);
  });

  test('works from the keyboard and on a phone-width screen', async ({ page }) => {
    await page.setViewportSize({ width: 375, height: 700 });
    await openKeys(page, { accesskeys: true });
    await expect(page.getByTestId(`access-key-${KEY_ID}`)).toBeVisible();
    // The shell clips the page and <main> scrolls on its own, so main is measured as well as the page.
    const pageOverflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    // The current layout's own header is wider than a phone; only the new layout is held to the page check.
    expect(pageOverflow).toBeLessThanOrEqual(0);
    const main = await page.locator('main').evaluate((el) => el.scrollWidth - el.clientWidth);
    expect(main).toBeLessThanOrEqual(0);
    const scroller = page.getByTestId('access-keys-scroll');
    expect(await scroller.evaluate((el) => el.scrollWidth - el.clientWidth)).toBeLessThanOrEqual(0);
    await expect(page.getByRole('button', { name: `Delete ci deploy (${KEY_ID})` })).toBeInViewport({ ratio: 1 });

    await page.route('**/api/auth/tokens', (route) => {
      if (route.request().method() !== 'POST') return route.fallback();
      return route.fulfill(json(issued('kb'), 201));
    });
    await page.getByRole('button', { name: 'Create access key' }).first().focus();
    await page.keyboard.press('Enter');
    // The dialog puts focus on its first field.
    await expect(page.getByLabel('Key name')).toBeFocused();
    await page.keyboard.type('kb');
    await page.keyboard.press('Enter');
    await expect(page.getByLabel('Key id', { exact: true })).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(page.getByRole('button', { name: 'Copy key id' })).toBeFocused();
  });
});
