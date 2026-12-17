import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// EXC-1006: the admin console's Credits page. Preview the audience, grant one amount to each org, see the result
// and the campaign list. The two-step code travels in the grant; the server is mocked here.

const ADMIN = { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' };
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const BULK = '**/api/admin/console/credits/bulk-grants';
const CAMPAIGN = 'dec-2026-goodwill';
const ROWS = Array.from({ length: 3 }, (_, i) => ({ orgId: `org-${i}`, ownerId: `u-${i}`, ownerEmail: `owner${i}@example.test` }));
const PROGRESS = { campaign: CAMPAIGN, granted: 3, applied: 2, pending: 1, skippedAlready: 0, skippedIneligible: 0, failed: 0, done: true };
const TOTALS = {
  campaign: CAMPAIGN, amountMicros: 100_000_000, reason: 'December goodwill credit', createdBy: 'boss', createdAt: '2026-12-20T09:00:00Z',
  filter: { createdBefore: '2026-12-20T00:00:00Z', excludeGranted: false }, orgs: 3, applied: 2, pending: 1, appliedMicros: 200_000_000, pendingMicros: 100_000_000,
};

async function stubAdmin(page: Page) {
  await loginAs(page, ADMIN);
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: { studio_v2: true, adminanalytics: true, credits: true } })));
  await page.route('**/api/auth/me', (route) => route.fulfill(json(ADMIN)));
  await page.route('**/api/admin/analytics/**', (route) => route.fulfill(json({ orgsWithCredit: 0, orgsAtZero: 0, orgsWithPausedServices: 0, servicesPaused: 0, signups: 0, refusedStillActive: 0 })));
  await page.route('**/api/admin/console/orgs**', (route) => route.fulfill(json({ items: [], total: 0 })));
}

test('grant to many: preview, confirm with the count and a two-step code, result, history', async ({ page }) => {
  await stubAdmin(page);
  const sent: Record<string, unknown>[] = [];
  await page.route(`${BULK}/preview`, (route) => route.fulfill(json({ count: 3, rows: ROWS, truncated: false })));
  await page.route(BULK, (route) => {
    if (route.request().method() === 'POST') {
      sent.push(route.request().postDataJSON() as Record<string, unknown>);
      return route.fulfill(json(PROGRESS));
    }
    return route.fulfill(json({ campaigns: [TOTALS] }));
  });
  await page.goto('/admin?tab=credits');
  await page.getByRole('button', { name: 'Grant to many' }).click();
  await page.getByLabel('Accounts created before (UTC date)').fill('2026-12-20');
  await page.getByLabel('Campaign key').fill(CAMPAIGN);
  await page.getByRole('button', { name: 'Preview' }).click();
  await expect(page.getByTestId('bulk-preview-count')).toContainText('3 organizations match');
  await page.getByLabel('Amount per organization (dollars)').fill('100');
  await page.getByLabel('Reason', { exact: true }).fill('December goodwill credit');
  await page.getByRole('button', { name: /Grant to 3 organizations/ }).click();
  const dialog = page.getByRole('dialog', { name: 'Confirm bulk grant' });
  const grant = dialog.getByRole('button', { name: 'Grant credit' });
  await dialog.getByLabel('Two-step code').fill('123456');
  await expect(grant).toBeDisabled();
  await dialog.getByLabel(/to confirm/).fill('3');
  await expect(grant).toBeEnabled();
  await grant.click();
  await expect(page.getByRole('region', { name: 'Result' })).toContainText('2 applied now, 1 waiting for terms');
  expect(sent).toEqual([{ filter: { createdBefore: '2026-12-20T00:00:00Z', excludeGranted: false }, amountCents: 10000, reason: 'December goodwill credit', campaign: CAMPAIGN, stepUpCode: '123456' }]);
  await page.getByRole('button', { name: 'Campaigns' }).click();
  await expect(page.getByRole('row', { name: new RegExp(CAMPAIGN) })).toContainText('1 · $100.00');
});
