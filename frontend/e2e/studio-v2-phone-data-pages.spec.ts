import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// EXC-762: the data pages a new person opens first must fit a phone under the Studio v2 shell.

async function openAsPhone(page: Page, path: string) {
  await page.setViewportSize({ width: 390, height: 844 });
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.goto(path);
}

test.describe('Studio v2 data pages on a phone', () => {
  test('Tables stacks the list above the rows, and the rows get the full width', async ({ page }) => {
    await openAsPhone(page, '/project/test-project/database/tables');
    await page.getByTestId('table-item-users').click();
    const list = page.getByTestId('tables-list');
    const grid = page.getByTestId('tables-detail');
    await expect(grid.getByText('alice@test.com')).toBeVisible();
    const [listBox, gridBox] = [await list.boundingBox(), await grid.boundingBox()];
    expect(gridBox!.width).toBeGreaterThan(300);
    expect(gridBox!.y).toBeGreaterThanOrEqual(listBox!.y + listBox!.height - 1);
    const main = page.locator('main');
    expect(await main.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  });

  test('Database overview does not scroll sideways', async ({ page }) => {
    await openAsPhone(page, '/project/test-project/database/overview');
    await expect(page.getByText('Provisioning Pipeline')).toBeVisible();
    const main = page.locator('main');
    expect(await main.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  });
});
