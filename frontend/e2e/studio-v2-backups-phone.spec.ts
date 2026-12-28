import { test, expect } from '@playwright/test';
import { loginAs, mockProject } from './helpers';

// EXC-762: Backups, the database panel's tab under the Studio v2 shell, fits a phone: no sideways scroll of the page,
// the list scrolls inside its own box, and Back up now stays reachable.

const PROJECT = 'test-project';
const PHONE = 390;

test('Backups stacks its cards, keeps Back up now reachable and scrolls the list inside its box on a phone', async ({ page }) => {
  await page.setViewportSize({ width: PHONE, height: 844 });
  await loginAs(page);
  await mockProject(page, PROJECT);
  await page.route('**/api/orgs', (route) => route.fulfill({ json: [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }] }));
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: {} } }));
  await page.route(`**/api/provision/${PROJECT}/backup/list*`, (route) =>
    route.fulfill({ json: { backups: [{ id: 'backup-001', projectId: PROJECT, timestamp: '2026-05-04T10:00:00Z', type: 'MANUAL', status: 'COMPLETED', sizeBytes: 125829120 }], backupEnabled: true, schedule: '0 2 * * *', retentionDays: 7 } }));
  await page.goto(`/project/${PROJECT}/operations/backups`);

  await expect(page).toHaveURL(/service=database&tab=backups$/);
  const trigger = page.getByRole('button', { name: 'Back up now' });
  await expect(trigger).toBeVisible();
  const box = await trigger.boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(PHONE);
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);

  // The list scrolls inside its own box, and scrolling reveals the Size column.
  const list = page.getByTestId('backup-row-backup-001').locator('xpath=ancestor::div[contains(@class,"overflow-x-auto")][1]');
  expect(await list.evaluate((el) => getComputedStyle(el).overflowX)).toBe('auto');
  await list.evaluate((el) => { el.scrollLeft = el.scrollWidth; });
  const restore = await page.getByRole('button', { name: 'Restore backup-001' }).boundingBox();
  expect(restore!.x + restore!.width).toBeLessThanOrEqual(PHONE);
});

// EXC-1335: the warning that no backup has finished fits a phone and leaves Back up now in reach.
test('Backups says on a phone that none has finished for more than a day', async ({ page }) => {
  await page.setViewportSize({ width: PHONE, height: 844 });
  await loginAs(page);
  await mockProject(page, PROJECT);
  await page.route('**/api/orgs', (route) => route.fulfill({ json: [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }] }));
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: {} } }));
  await page.route(`**/api/provision/${PROJECT}/backup/list*`, (route) =>
    route.fulfill({ json: { backups: [{ id: 'backup-002', projectId: PROJECT, timestamp: '2026-05-04T02:00:00Z', type: 'SCHEDULED', status: 'FAILED' }], backupEnabled: true, schedule: '0 2 * * *', retentionDays: 7, backupStanding: 'overdue' } }));
  await page.goto(`/project/${PROJECT}/operations/backups`);

  const warning = page.getByTestId('backup-overdue');
  await expect(warning).toContainText('No backup has finished for more than a day.');
  const box = await warning.boundingBox();
  expect(box!.x + box!.width).toBeLessThanOrEqual(PHONE);
  await expect(page.getByRole('button', { name: 'Back up now' })).toBeVisible();
  expect(await page.locator('main').evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});
