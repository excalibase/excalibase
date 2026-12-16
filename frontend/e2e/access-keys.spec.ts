import { test, expect, type Page } from '@playwright/test';
import { readFileSync } from 'node:fs';
import { loginAs, FORCED_V2 } from './helpers';

// EXC-981: the Access keys page, behind the accesskeys feature, in both Studio layouts.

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

async function mockConsole(page: Page, opts: { accesskeys: boolean; v2: boolean }) {
  await page.route('**/api/config', (route) => route.fulfill(json({
    deploymentMode: 'cloud', appHosting: true, sites: false, features: { studio_v2: opts.v2, accesskeys: opts.accesskeys },
  })));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([ORG])));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/auth/me', (route) => route.fulfill(json({ ...USER })));
  await page.route('**/api/auth/tokens', (route) => {
    if (route.request().method() === 'GET') return route.fulfill(json([existing]));
    return route.continue();
  });
}

// The current layout has the create form on the page; studio_v2 has it in a dialog that turns into the one-time secret screen.
async function startCreate(page: Page, v2: boolean) {
  if (v2) await page.getByRole('button', { name: 'Create access key' }).first().click();
}
const submitCreate = (page: Page, v2: boolean) => page.getByRole('button', { name: v2 ? 'Create key' : 'Create access key' }).click();
const secretScreen = (page: Page, v2: boolean) => (v2 ? page.getByRole('dialog', { name: 'Access key created' }) : page.getByTestId('new-access-key'));

async function openKeys(page: Page, opts: { accesskeys: boolean; v2: boolean }) {
  await loginAs(page, USER);
  await mockConsole(page, opts);
  await page.goto('/account/tokens');
}

for (const v2 of [false, true]) {
  test.describe(`Access keys (${v2 ? 'studio_v2' : 'current layout'})`, () => {
    test.beforeEach(() => {
      test.skip(FORCED_V2 && !v2, 'asserts the current layout; the run forces studio_v2 on');
    });

    test('with the feature off the page is the token page it was', async ({ page }) => {
      await openKeys(page, { accesskeys: false, v2 });
      await expect(page.getByRole('button', { name: 'Create token' })).toBeVisible();
      await expect(page.getByRole('button', { name: 'Create access key' })).toHaveCount(0);
    });

    test('lists the key with its ID, dates and status', async ({ page }) => {
      await openKeys(page, { accesskeys: true, v2 });
      const row = page.getByTestId(`access-key-${KEY_ID}`);
      await expect(row).toContainText(KEY_ID);
      await expect(row).toContainText('ci deploy');
      await expect(row.getByTestId('key-status')).toHaveText('Active');
      await expect(page.getByText('You hold 1 of 2 active access keys.')).toBeVisible();
    });

    test('creating shows the secret once, saves a safe CSV, and forgets the secret', async ({ page }) => {
      await openKeys(page, { accesskeys: true, v2 });
      let body: unknown;
      await page.route('**/api/auth/tokens', (route) => {
        if (route.request().method() !== 'POST') return route.fallback();
        body = route.request().postDataJSON();
        return route.fulfill(json(issued('=HYPERLINK("http://x")'), 201));
      });
      await startCreate(page, v2);
      await page.getByLabel('Key name').fill('=HYPERLINK("http://x")');
      await submitCreate(page, v2);

      const notice = secretScreen(page, v2);
      if (v2) {
        await expect(notice.getByLabel('Key id', { exact: true })).toHaveValue(NEW_ID);
        await expect(notice.getByLabel('Secret', { exact: true })).toHaveValue(SECRET);
      } else {
        await expect(notice).toContainText(NEW_ID);
        await expect(notice).toContainText(SECRET);
        await expect(notice).toBeFocused();
      }
      expect(body).toMatchObject({ name: '=HYPERLINK("http://x")', scopes: ['read'], expiresIn: '90d' });

      const download = page.waitForEvent('download');
      await notice.getByRole('button', { name: v2 ? 'Download .csv' : 'Download CSV' }).click();
      const file = await download;
      expect(file.suggestedFilename()).toBe(`excalibase-access-key-${NEW_ID}.csv`);
      const csv = readFileSync(await file.path(), 'utf8');
      expect(csv).toContain(`"${SECRET}"`);
      expect(csv).toContain(`"'=HYPERLINK(""http://x"")"`);

      await notice.getByRole('button', { name: 'I have saved it' }).click();
      await expect(page.getByText(SECRET)).toHaveCount(0);
      if (v2) await expect(page.getByRole('button', { name: 'Create access key' }).first()).toBeFocused();
      else await expect(page.getByLabel('Key name')).toBeFocused();
      expect(page.url()).not.toContain(SECRET);
      const stored = await page.evaluate(() => JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage }));
      expect(stored).not.toContain(SECRET);
      expect(await page.content()).not.toContain(SECRET);
    });

    test('a third key is refused with the server reason', async ({ page }) => {
      await openKeys(page, { accesskeys: true, v2 });
      await page.route('**/api/auth/tokens', (route) => {
        if (route.request().method() !== 'POST') return route.fallback();
        return route.fulfill(json({ error: 'you already hold 2 active access keys: revoke one, then create another' }, 409));
      });
      await startCreate(page, v2);
      await page.getByLabel('Key name').fill('third');
      await submitCreate(page, v2);
      await expect(page.getByRole('alert')).toContainText('revoke one, then create another');
      await expect(secretScreen(page, v2)).toHaveCount(0);
    });

    test('rotating with a grace sends it and shows the new secret', async ({ page }) => {
      await openKeys(page, { accesskeys: true, v2 });
      let body: unknown;
      await page.route(`**/api/auth/tokens/${KEY_ID}/rotate`, (route) => {
        body = route.request().postDataJSON();
        return route.fulfill(json(issued('ci deploy'), 201));
      });
      await page.getByRole('button', { name: `Rotate ci deploy (${KEY_ID})` }).click();
      await page.getByRole('radio', { name: 'Keep the old key for 15 minutes' }).check();
      await page.getByTestId('modal-confirm').click();
      if (v2) await expect(secretScreen(page, v2).getByLabel('Secret', { exact: true })).toHaveValue(SECRET);
      else await expect(secretScreen(page, v2)).toContainText(SECRET);
      expect(body).toEqual({ graceSeconds: 900 });
    });

    test('revoking names the key and deletes by its ID', async ({ page }) => {
      await openKeys(page, { accesskeys: true, v2 });
      let deleted = '';
      await page.route(`**/api/auth/tokens/${KEY_ID}`, (route) => {
        deleted = `${route.request().method()} ${new URL(route.request().url()).pathname}`;
        return route.fulfill(json({ status: 'revoked' }));
      });
      await page.getByRole('button', { name: `${v2 ? 'Delete' : 'Revoke'} ci deploy (${KEY_ID})` }).click();
      await expect(page.getByTestId('confirm-modal')).toContainText(`"ci deploy" (${KEY_ID})`);
      await page.getByTestId('modal-confirm').click();
      await expect.poll(() => deleted).toBe(`DELETE /api/auth/tokens/${KEY_ID}`);
    });

    test('works from the keyboard and on a phone-width screen', async ({ page }) => {
      await page.setViewportSize({ width: 375, height: 700 });
      await openKeys(page, { accesskeys: true, v2 });
      await expect(page.getByTestId(`access-key-${KEY_ID}`)).toBeVisible();
      // The shell clips the page and <main> scrolls on its own, so main is measured as well as the page.
      const pageOverflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      // The current layout's own header is wider than a phone; only the new layout is held to the page check.
      if (v2) expect(pageOverflow).toBeLessThanOrEqual(0);
      const main = await page.locator('main').evaluate((el) => el.scrollWidth - el.clientWidth);
      expect(main).toBeLessThanOrEqual(0);
      const scroller = page.getByTestId('access-keys-scroll');
      expect(await scroller.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);

      await page.route('**/api/auth/tokens', (route) => {
        if (route.request().method() !== 'POST') return route.fallback();
        return route.fulfill(json(issued('kb'), 201));
      });
      if (v2) {
        await page.getByRole('button', { name: 'Create access key' }).first().focus();
        await page.keyboard.press('Enter');
        // The dialog puts focus on its first field.
        await expect(page.getByLabel('Key name')).toBeFocused();
      } else {
        await page.getByLabel('Key name').focus();
      }
      await page.keyboard.type('kb');
      await page.keyboard.press('Enter');
      if (v2) {
        await expect(page.getByLabel('Key id', { exact: true })).toBeFocused();
        await page.keyboard.press('Tab');
        await expect(page.getByRole('button', { name: 'Copy key id' })).toBeFocused();
      } else {
        await expect(page.getByTestId('new-access-key')).toBeFocused();
        await page.keyboard.press('Tab');
        await expect(page.getByRole('button', { name: 'Copy key ID' })).toBeFocused();
      }
    });
  });
}
