import { test, expect, type Page } from '@playwright/test';
import { screensWorld } from './screensWorld';

// EXC-1035: screen problems a new guest met, checked on a desktop and on a phone.
const SIZES = { desktop: { width: 1366, height: 850 }, phone: { width: 390, height: 844 } };
const PHONE_HEADER_MAX = 130;

const contentTop = async (page: Page) => (await page.locator('main').boundingBox())?.y ?? Number.POSITIVE_INFINITY;

async function expectNoSidewaysScroll(page: Page, selector: string) {
  const { scroll, client } = await page.locator(selector).first().evaluate((el) => ({ scroll: el.scrollWidth, client: el.clientWidth }));
  expect(scroll).toBeLessThanOrEqual(client);
}

test.describe('the header on a phone', () => {
  test.use({ viewport: SIZES.phone });

  test('a project page keeps most of the screen for its content, with every tab in reach', async ({ page }) => {
    await screensWorld(page);
    await page.goto('/project/p1');
    const tabs = page.getByRole('navigation', { name: 'Project' });
    for (const name of ['Services', 'Shared variables', 'Logs', 'Settings']) {
      await expect(tabs.getByRole('link', { name })).toBeInViewport({ ratio: 1 });
    }
    // Realtime and AI Tools do not fit that row; the menu has them (EXC-1214).
    await page.getByRole('button', { name: 'Menu', exact: true }).click();
    for (const name of ['Realtime', 'AI Tools']) await expect(page.getByRole('dialog', { name: 'Project navigation' }).getByRole('link', { name })).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('button', { name: 'Project: desk-pg' })).toBeInViewport({ ratio: 1 });
    expect(await contentTop(page)).toBeLessThanOrEqual(PHONE_HEADER_MAX);
    await expectNoSidewaysScroll(page, 'header');
  });

  test('the home page shows the four main pages in one strip', async ({ page }) => {
    await screensWorld(page);
    await page.goto('/');
    const nav = page.getByRole('navigation', { name: 'Main' });
    for (const name of ['Home', 'Projects', 'Organizations', 'Usage & credits']) {
      await expect(nav.getByRole('link', { name })).toBeInViewport({ ratio: 1 });
    }
    expect(await contentTop(page)).toBeLessThanOrEqual(PHONE_HEADER_MAX);
    await expectNoSidewaysScroll(page, 'header');
  });

  test('help, search and the project list stay reachable', async ({ page }) => {
    await screensWorld(page);
    await page.goto('/project/p1');
    await page.getByRole('button', { name: 'Project: desk-pg' }).click();
    await expect(page.getByRole('listbox', { name: 'Projects' })).toBeInViewport({ ratio: 1 });
    await page.getByRole('button', { name: 'Account menu' }).click();
    await expect(page.getByRole('menuitem', { name: 'Help and docs' })).toBeInViewport({ ratio: 1 });
    await page.keyboard.press('Escape');
    await page.getByRole('button', { name: 'Search', exact: true }).click();
    await expect(page.getByRole('dialog', { name: 'Search' })).toBeVisible();
  });
});

for (const [size, viewport] of Object.entries(SIZES)) {
  test.describe(`screens on a ${size}`, () => {
    test.use({ viewport });

    test('a project that does not exist is one not-found page', async ({ page }) => {
      await screensWorld(page);
      await page.goto('/project/proj-doesnotexist');
      await expect(page.getByRole('heading', { name: 'Project not found' })).toBeVisible();
      await expect(page.getByRole('navigation', { name: 'Project' })).toHaveCount(0);
      await expect(page.getByRole('button', { name: 'Try again' })).toHaveCount(0);
      // It stays: the page polls the project and must not flicker back to a shell.
      await page.waitForTimeout(4000);
      await expect(page.getByRole('heading', { name: 'Project not found' })).toBeVisible();
      await expect(page.getByRole('navigation', { name: 'Project' })).toHaveCount(0);
    });

    test('/projects typed by hand opens the projects list', async ({ page }) => {
      await screensWorld(page);
      await page.goto('/projects');
      await expect(page).toHaveURL(/\/instances$/);
      await expect(page.getByRole('heading', { name: 'Projects', exact: true })).toBeVisible();
    });

    test('a new project says its functions are starting, and storage it has not got is not asked for', async ({ page }) => {
      const { calls } = await screensWorld(page, { status: 'PROVISIONING' });
      await page.goto('/project/p1');
      await expect(page.getByRole('main').getByText('Starting').last()).toBeVisible();
      await expect(page.getByText(/Runtime unavailable/)).toHaveCount(0);
      expect(calls.filter((path) => path.startsWith('/api/') && path.includes('/storage/'))).toEqual([]);
    });

    test('a deploy names the person who made it', async ({ page }) => {
      await screensWorld(page);
      await page.goto('/project/p1?service=app%3Aapi&tab=deploys');
      await expect(page.getByRole('cell', { name: 'mai', exact: true })).toBeVisible();
      await expect(page.getByText('4a387d4644aec2c9921250fd6d63b6c9')).toHaveCount(0);
    });

    test('an invite opened while signed in joins this account and says so', async ({ page }) => {
      await screensWorld(page);
      await page.goto('/register?invite=tok');
      await expect(page.getByTestId('invite-signed-in')).toContainText('guest@example.com');
      await page.getByRole('button', { name: 'Accept invite' }).click();
      await expect(page).toHaveURL(/\/orgs$/);
      await expect(page.getByTestId('joined-org')).toHaveText("You joined guestdesk's organization as owner.");
    });

    test('replacing the data of a project asks for its ID, as deleting it does', async ({ page }) => {
      await screensWorld(page);
      await page.goto('/project/p1?service=database&tab=backups');
      await page.getByRole('button', { name: 'Restore b1' }).click();
      const replace = page.getByRole('button', { name: "Replace this project's data" });
      await page.getByLabel(/Type p1 to confirm/).fill('desk-pg');
      await expect(replace).toBeDisabled();
      await page.getByLabel(/Type p1 to confirm/).fill('p1');
      await expect(replace).toBeEnabled();
    });
  });
}
