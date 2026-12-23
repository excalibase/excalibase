import { test, expect } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints, mockProjectRole, mockPermissionsApi } from './helpers';

// EXC-1140: a row filter is built on a Visual tab or written as JSON, and each shows the other's edits.

test.describe.configure({ timeout: 90_000 });

test.beforeEach(async ({ page }) => {
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await mockProjectRole(page, 'developer');
  await page.route(/\/api\/schema\/test-project\/tables\/orders\/columns/, (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify([{ name: 'id', dataType: 'integer' }, { name: 'total', dataType: 'numeric' }]),
  }));
});

const DOC = {
  projectId: 'test-project', version: 1, functions: [], functionPermissions: [],
  tables: [{ table: 'public.orders', role: 'user', select: { filter: {}, columns: '*' } }],
};
const EDIT_RULE = 'Edit read rule of user on orders';

test('build a row filter visually, edit its JSON, switch back and save', async ({ page }) => {
  const calls = await mockPermissionsApi(page, structuredClone(DOC));
  await page.goto('/project/test-project/database/tables/public/orders/permissions');
  await page.getByRole('button', { name: EDIT_RULE }).click({ timeout: 45_000 });
  const panel = page.getByTestId('sidepanel');
  await panel.getByRole('button', { name: 'Add condition' }).click();
  const condition = panel.getByRole('group', { name: 'Condition 1' });
  await condition.getByLabel('Value type').selectOption('session');
  await page.screenshot({ path: test.info().outputPath('visual.png') });

  await panel.getByRole('tab', { name: 'JSON' }).click();
  const area = panel.getByRole('textbox', { name: 'Row filter' });
  await expect(area).toHaveValue(/X-Excalibase-User-Id/);
  await area.fill((await area.inputValue()).replace('_eq', '_neq'));
  await panel.getByRole('tab', { name: 'Visual' }).click();
  await expect(condition.getByLabel('Comparison')).toHaveValue('_neq');
  await panel.getByRole('button', { name: 'Save permission' }).click();
  await expect.poll(() => calls.map((call) => call.body)).toEqual([
    { filter: { id: { _neq: 'X-Excalibase-User-Id' } }, columns: '*', allowAggregations: false },
  ]);
});

test('the builder fits a 390 px screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockPermissionsApi(page, structuredClone(DOC));
  await page.goto('/project/test-project/database/tables/public/orders/permissions');
  await page.getByRole('button', { name: EDIT_RULE }).click({ timeout: 45_000 });
  const panel = page.getByTestId('sidepanel');
  await panel.getByRole('button', { name: 'Add condition' }).click();
  await panel.getByRole('button', { name: 'Add group' }).click();
  // The whole panel is on screen, not only the builder inside it.
  await expect.poll(async () => (await panel.boundingBox())!.x).toBeGreaterThanOrEqual(0);
  await expect(panel.getByRole('group', { name: 'Group' })).toBeVisible();
  const overflow = await panel.getByRole('group', { name: 'Condition 1' }).last().evaluate((node) => node.scrollWidth - node.clientWidth);
  expect(overflow).toBeLessThanOrEqual(0);
  await page.screenshot({ path: test.info().outputPath('phone.png') });
});
