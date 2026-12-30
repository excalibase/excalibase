import { test, expect, type Page } from '@playwright/test';
import { loginAs, SHOTS_DIR } from './helpers';

// EXC-898: the needs-attention columns scroll inside themselves and read their
// lists a page at a time. The server is stubbed with a keyset-style cursor.

const ADMIN = { id: 'boss', username: 'boss', email: 'boss@test.com', role: 'platform_admin' };
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const TOTAL = 60;
const REASONS = ['Proxy apps refused: the app looked like a VPN or proxy node and was refused at deploy', 'Crypto mining found in the deployed image'];

const suspended = Array.from({ length: TOTAL }, (_, i) => ({
  userId: `u${i}`, email: `suspended-user-${String(i).padStart(2, '0')}@example.test`,
  reason: i < 45 ? REASONS[0] : i < 55 ? REASONS[1] : `Unique reason number ${i} written by an admin`,
  suspendedAt: new Date(Date.now() - i * 3 * 60_000).toISOString(),
}));
const failed = Array.from({ length: 5 }, (_, i) => ({ projectId: `p${i}`, projectName: `broken-${i}`, orgId: 'o1', ownerEmail: `o${i}@example.test`, ownerStatus: 'active', status: 'FAILED', failureReason: 'no capacity' }));

// EXC-1127: an account deletion that cannot finish, 18 days after it was asked.
const stuckAccounts = [{
  userId: 'u-gone', email: 'leaving@example.test', deleteNow: true, requestedAt: new Date(Date.now() - 18 * 24 * 3600_000).toISOString(),
  dueAt: new Date(Date.now() - 18 * 24 * 3600_000).toISOString(), deadlineAt: new Date(Date.now() + 2 * 24 * 3600_000).toISOString(),
  phase: 'deadline_near', daysLeft: 2, holderNotified: true,
  blockers: [{ kind: 'project', projectId: 'prj-shop', projectName: 'Shop', orgId: 'o1', orgName: 'Mine', status: 'FAILED', reason: 'removal failed: namespace stuck terminating' }],
}];

const behaviourReviews = [
  { id: 11, ownerId: 'u-relay', ownerEmail: 'relay-owner@example.test', orgId: 'o1', projectId: 'p-lab', projectName: 'Lab', appId: 'a-relay', appName: 'relay', tier: 'free', level: 'review', signal: 'relay_symmetry', status: 'open', firstSeen: new Date(Date.now() - 3 * 3600_000).toISOString(), lastSeen: new Date().toISOString(), peak: 80, evidence: {} },
  { id: 12, ownerId: 'u-relay', ownerEmail: 'relay-owner@example.test', orgId: 'o1', projectId: 'p-lab', projectName: 'Lab', appId: 'a-relay', appName: 'relay', tier: 'free', level: 'review', signal: 'sustained_egress', status: 'open', firstSeen: new Date(Date.now() - 2 * 3600_000).toISOString(), lastSeen: new Date().toISOString(), peak: 90, evidence: {} },
];

async function stub(page: Page) {
  const asked: (string | null)[] = [];
  await loginAs(page, ADMIN);
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: {} })));
  await page.route('**/api/orgs', (route) => route.fulfill(json([])));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route('**/api/admin/console/overview', (route) => route.fulfill(json({ newlySuspended: [], signups24h: 31, signupDomains: [{ domain: 'gmail.com', count: 20 }, { domain: 'proton.me', count: 11 }], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] })));
  let dismissed = false;
  await page.route('**/api/admin/behaviour/reviews', (route) => route.fulfill(json({
    items: dismissed ? [] : behaviourReviews, total: dismissed ? 0 : 1, muteDays: 14,
    detection: { state: 'partial', unmeasured: 1, unmeasuredApps: [{ projectId: 'p-lab', appId: 'a-quiet', appName: 'quiet', ownerId: 'u-relay' }] },
  })));
  await page.route('**/api/admin/behaviour/reviews/dismiss', (route) => { dismissed = true; return route.fulfill(json({ status: 'dismissed' })); });
  await page.route('**/api/admin/attention/stuck-account-deletions**', (route) => route.fulfill(json({ items: stuckAccounts, total: stuckAccounts.length })));
  await page.route('**/api/admin/attention/failed-projects**', (route) => route.fulfill(json({ items: failed, total: failed.length })));
  await page.route('**/api/admin/attention/suspensions**', async (route) => {
    const params = new URL(route.request().url()).searchParams;
    asked.push(params.get('cursor'));
    const start = Number(params.get('cursor') ?? 0);
    const limit = Number(params.get('limit') ?? 20);
    const items = suspended.slice(start, start + limit);
    const next = start + limit < TOTAL ? String(start + limit) : undefined;
    await new Promise((resolve) => setTimeout(resolve, 150));
    return route.fulfill(json({ items, total: TOTAL, nextCursor: next }));
  });
  return asked;
}

const column = (page: Page) => page.getByRole('list', { name: 'Newly suspended' }).locator('xpath=..');
const pageHeight = (page: Page) => page.evaluate(() => document.documentElement.scrollHeight);

test.describe('needs attention columns', () => {
  test('60 suspensions: the page does not grow, scrolling the column loads more, and it ends', async ({ page }) => {
    const asked = await stub(page);
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/admin');
    await expect(page.getByRole('heading', { name: 'Newly suspended · 60' })).toBeVisible();
    await expect(page.getByText(`${REASONS[0].slice(0, 20)}`).first()).toBeVisible();
    const rows = page.getByRole('button', { name: /suspended-user-/ });
    await expect(rows).toHaveCount(20);
    const heightBefore = await pageHeight(page);
    const box = await column(page).boundingBox();
    expect(box?.height).toBeLessThanOrEqual(22 * 16 + 40);
    await page.screenshot({ path: `${SHOTS_DIR}/needs-attention-1280.png`, fullPage: true });

    for (let i = 0; i < 6 && (await rows.count()) < TOTAL; i++) {
      await column(page).evaluate((el) => el.scrollTo(0, el.scrollHeight));
      await page.waitForTimeout(400);
    }
    await expect(rows).toHaveCount(TOTAL);
    await expect(page.getByText("That's all (60)")).toBeVisible();
    expect(await pageHeight(page)).toBe(heightBefore);
    expect(asked).toEqual([null, '20', '40']);
    await column(page).evaluate((el) => el.scrollTo(0, el.scrollHeight));
    await page.screenshot({ path: `${SHOTS_DIR}/needs-attention-1280-end.png`, fullPage: true });
  });

  test('the Behaviour column lists a review with its owner and signals, and dismisses it with a reason', async ({ page }) => {
    await stub(page);
    await page.goto('/admin');
    await expect(page.getByRole('heading', { name: 'Behaviour · 1' })).toBeVisible();
    const row = page.getByText('Lab / relay').locator('xpath=ancestor::li[1]');
    await expect(row.getByText('relay-owner@example.test')).toBeVisible();
    await expect(row.getByText('relay symmetry, sustained egress')).toBeVisible();
    await expect(page.getByText(/1 running app is not measured: quiet/)).toBeVisible();
    await row.getByRole('button', { name: 'Dismiss' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog.getByRole('button', { name: 'Dismiss' })).toBeDisabled();
    await dialog.getByRole('textbox').fill('a CDN, checked with the owner');
    await dialog.getByRole('button', { name: 'Dismiss' }).click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await expect(page.getByText('Lab / relay')).toHaveCount(0);
    await expect(page.getByRole('heading', { name: 'Behaviour · 0' })).toBeVisible();
  });

  test('a stuck account deletion names its blocker and says the personal data deadline is near', async ({ page }) => {
    await stub(page);
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/admin');
    await expect(page.getByRole('heading', { name: 'Stuck account deletions · 1' })).toBeVisible();
    const row = page.getByText('leaving@example.test').locator('xpath=ancestor::li[1]');
    await expect(row.getByText('Delete now')).toBeVisible();
    await expect(row.getByText(/Personal data deadline in 2 days/)).toBeVisible();
    await expect(row.getByText('Blocked by Shop: removal failed: namespace stuck terminating')).toBeVisible();
    await page.screenshot({ path: `${SHOTS_DIR}/needs-attention-stuck-accounts.png`, fullPage: true });
  });

  test('a row opens to its full reason', async ({ page }) => {
    await stub(page);
    await page.goto('/admin');
    const row = page.getByRole('button', { name: /suspended-user-00/ });
    await row.click();
    await expect(row).toHaveAttribute('aria-expanded', 'true');
    await expect(page.getByRole('list', { name: 'Newly suspended' }).getByRole('paragraph')).toContainText('looked like a VPN or proxy node and was refused at deploy');
  });

  test('on a phone the columns stack, each capped, with no sideways scroll', async ({ page }) => {
    await stub(page);
    await page.setViewportSize({ width: 390, height: 800 });
    await page.goto('/admin');
    await expect(page.getByRole('heading', { name: 'Newly suspended · 60' })).toBeVisible();
    const box = await column(page).boundingBox();
    expect(box?.height).toBeLessThanOrEqual(22 * 16 + 40);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
    await page.screenshot({ path: `${SHOTS_DIR}/needs-attention-phone.png`, fullPage: true });
  });
});

// EXC-1324: a stuck account deletion whose organization somebody else uses is handed over in three clicks.
test('hands an organization that blocks an account deletion to its admin in three clicks', async ({ page }) => {
  await stub(page);
  const sent: unknown[] = [];
  const blocked = { ...stuckAccounts[0], blockers: [{ kind: 'shared_org', orgId: 'o1', orgName: 'Acme', reason: 'the org has other members now' }] };
  await page.route('**/api/admin/attention/stuck-account-deletions**', (route) => route.fulfill(json({ items: sent.length ? [] : [blocked], total: sent.length ? 0 : 1 })));
  await page.route('**/api/admin/attention/stuck-account-deletions/u-gone/orgs/o1/hand-over', (route) => {
    if (route.request().method() === 'GET') return route.fulfill(json({ orgName: 'Acme', plan: 'STANDARD', people: [{ userId: 'u-bo', email: 'bo@example.test', role: 'admin' }] }));
    sent.push(route.request().postDataJSON());
    return route.fulfill(json({ status: 'transferred' }));
  });
  await page.goto('/admin');
  await page.getByRole('button', { name: 'Hand over Acme' }).click();
  await expect(page.getByText(/Plan STANDARD stays with Acme/)).toBeVisible();
  await page.getByRole('button', { name: 'bo@example.test (Admin)' }).click();
  await page.screenshot({ path: `${SHOTS_DIR}/stuck-hand-over.png` });
  await page.getByRole('button', { name: 'Make bo@example.test the owner' }).click();
  await expect(page.getByText('bo@example.test now owns Acme')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Stuck account deletions · 0' })).toBeVisible();
  expect(sent).toEqual([{ toUserId: 'u-bo' }]);
});
