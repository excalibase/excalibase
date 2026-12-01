import { test, expect } from '@playwright/test';
import { loginAs, mockProject } from './helpers';

// EXC-762: Backups under the Studio v2 shell has a page title and fits a phone.

const PROJECT = 'test-project';
const PHONE = 390;

test('Backups has an h1, stacks its status cards and keeps Trigger Backup reachable on a phone', async ({ page }) => {
  await page.setViewportSize({ width: PHONE, height: 844 });
  await loginAs(page);
  await mockProject(page, PROJECT);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.route(`**/api/provision/${PROJECT}/backup/list*`, (route) =>
    route.fulfill({ json: { backups: [], backupEnabled: true, schedule: '0 2 * * *', retentionDays: 7 } }));
  await page.goto(`/project/${PROJECT}/operations/backups`);

  await expect(page.getByRole('heading', { level: 1, name: 'Backups' })).toBeVisible();
  const cards = page.getByText('Backup Status').locator('xpath=ancestor::div[contains(@class,"rounded-xl")][1]');
  const retention = page.getByText('Retention').locator('xpath=ancestor::div[contains(@class,"rounded-xl")][1]');
  const [first, last] = [await cards.boundingBox(), await retention.boundingBox()];
  expect(last!.y).toBeGreaterThan(first!.y);
  expect(first!.width).toBeGreaterThan(PHONE - 80);
  const trigger = await page.getByRole('button', { name: /Trigger Backup/ }).boundingBox();
  expect(trigger!.x + trigger!.width).toBeLessThanOrEqual(PHONE);
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
