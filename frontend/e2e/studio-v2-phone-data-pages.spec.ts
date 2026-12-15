import { test, expect, type Page } from '@playwright/test';
import { FORCED_V2, loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// EXC-762: the data pages a new person opens first must fit a phone under the Studio v2 shell,
// and with studio_v2 off they stay exactly as they were.

const PHONE = 390;

async function open(page: Page, path: string, studioV2: boolean, width = PHONE) {
  await page.setViewportSize({ width, height: 844 });
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } }));
  await page.goto(path);
}

const TABLES = '/project/test-project/database/tables';
const OVERVIEW = '/project/test-project/database/overview';

test.describe('Studio v2 data pages on a phone', () => {
  test('Tables stacks the list above the rows, and the rows get the full width', async ({ page }) => {
    await open(page, TABLES, true);
    await page.getByTestId('table-item-users').click();
    const grid = page.getByTestId('tables-detail');
    await expect(grid.getByText('alice@test.com')).toBeVisible();
    const [listBox, gridBox] = [await page.getByTestId('tables-list').boundingBox(), await grid.boundingBox()];
    expect(gridBox!.width).toBeGreaterThan(300);
    expect(gridBox!.y).toBeGreaterThanOrEqual(listBox!.y + listBox!.height - 1);
    expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  });

  test('every Tables toolbar button can be reached', async ({ page }) => {
    await open(page, TABLES, true);
    await page.getByTestId('table-item-users').click();
    await expect(page.getByTestId('tables-detail').getByText('alice@test.com')).toBeVisible();
    for (const id of ['refresh-rows-btn', 'insert-row-btn', 'export-csv-btn', 'drop-table-btn']) {
      const box = await page.getByTestId(id).boundingBox();
      expect(box!.x, id).toBeGreaterThanOrEqual(0);
      expect(box!.x + box!.width, id).toBeLessThanOrEqual(PHONE);
    }
  });

  test('Database overview scrolls its tab bar, not the page, and keeps the active underline whole', async ({ page }) => {
    await open(page, OVERVIEW, true);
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
      await open(page, OVERVIEW, true, width);
      await expect(page.getByRole('button', { name: /provisioning steps/i })).toBeVisible();
      const { buttonBottom, cardRuleBottom } = await page.getByTestId('instance-tabs').evaluate((bar) => {
        const wrapper = bar.parentElement!;
        return { buttonBottom: bar.querySelector('button')!.getBoundingClientRect().bottom, cardRuleBottom: wrapper.getBoundingClientRect().bottom };
      });
      // The underline ends where the grey rule ends, as it does with the flag off.
      expect(buttonBottom).toBe(cardRuleBottom);
    });
  }
});

test.describe('with studio_v2 off the two pages are as they were', () => {
  test.skip(FORCED_V2, 'a forced-v2 run has no flag-off layout');

  test('Tables keeps the list beside the rows at phone width', async ({ page }) => {
    await open(page, TABLES, false);
    await expect(page.getByTestId('table-item-users')).toBeVisible();
    const { direction, listWidth } = await page.evaluate(() => ({
      direction: getComputedStyle(document.querySelector('[data-testid="tables-page"]')!).flexDirection,
      listWidth: document.querySelector('[data-testid="tables-list"]')!.getBoundingClientRect().width,
    }));
    expect(direction).toBe('row');
    expect(listWidth).toBe(256);
  });

  test('Database overview keeps its tab bar and underline overlap', async ({ page }) => {
    await open(page, OVERVIEW, false, 1280);
    await expect(page.getByText('Provisioning Pipeline')).toBeVisible();
    const tabs = page.getByTestId('instance-tabs');
    const style = await tabs.evaluate((el) => {
      const bar = getComputedStyle(el);
      const button = getComputedStyle(el.querySelector('button')!);
      return { overflowX: bar.overflowX, rule: bar.borderBottomWidth, margin: button.marginBottom };
    });
    expect(style).toEqual({ overflowX: 'visible', rule: '1px', margin: '-1px' });
  });
});
