import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// EXC-762: the data pages a new person opens first must fit a phone under the Studio v2 shell.

const PHONE = 390;

async function open(page: Page, path: string, width = PHONE) {
  await page.setViewportSize({ width, height: 844 });
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: {} } }));
  await page.goto(path);
}

const TABLES = '/project/test-project/database/tables';
const OVERVIEW = '/project/test-project/database/overview';

test.describe('Studio v2 data pages on a phone', () => {
  test('Tables stacks the list above the rows, and the rows get the full width', async ({ page }) => {
    await open(page, TABLES);
    await page.getByTestId('table-item-users').click();
    const grid = page.getByTestId('tables-detail');
    await expect(grid.getByText('alice@test.com')).toBeVisible();
    const [listBox, gridBox] = [await page.getByTestId('tables-list').boundingBox(), await grid.boundingBox()];
    expect(gridBox!.width).toBeGreaterThan(300);
    expect(gridBox!.y).toBeGreaterThanOrEqual(listBox!.y + listBox!.height - 1);
    expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  });

  test('every Tables toolbar button can be reached', async ({ page }) => {
    await open(page, TABLES);
    await page.getByTestId('table-item-users').click();
    await expect(page.getByTestId('tables-detail').getByText('alice@test.com')).toBeVisible();
    for (const id of ['refresh-rows-btn', 'insert-row-btn', 'columns-btn']) {
      const box = await page.getByTestId(id).boundingBox();
      expect(box!.x, id).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width, id).toBeLessThanOrEqual(PHONE);
    }
  });

  test('Database overview scrolls its tab bar, not the page, and keeps the active underline whole', async ({ page }) => {
    await open(page, OVERVIEW);
    await expect(page.getByRole('button', { name: /provisioning steps/i })).toBeVisible();
    expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
    const tabs = page.getByTestId('instance-tabs');
    expect(await tabs.evaluate((el) => el.scrollWidth > el.clientWidth)).toBe(true);
    const { vertical, underline } = await tabs.evaluate((el) => {
      const active = el.querySelector('button')!;
      return { vertical: el.scrollHeight - el.clientHeight, underline: parseFloat(getComputedStyle(active).borderBottomWidth) };
    });
    expect(vertical).toBe(0);
    expect(underline).toBe(2);
  });

  for (const width of [1280, PHONE]) {
    test(`the active underline sits on the rule at ${width} px`, async ({ page }) => {
      await open(page, OVERVIEW, width);
      await expect(page.getByRole('button', { name: /provisioning steps/i })).toBeVisible();
      const { buttonBottom, cardRuleBottom } = await page.getByTestId('instance-tabs').evaluate((bar) => {
        const wrapper = bar.parentElement!;
        return { buttonBottom: bar.querySelector('button')!.getBoundingClientRect().bottom, cardRuleBottom: wrapper.getBoundingClientRect().bottom };
      });
      // The underline ends where the grey rule ends,.
      expect(buttonBottom).toBe(cardRuleBottom);
    });
  }
});

