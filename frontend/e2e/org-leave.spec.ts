import { test, expect, type Page } from '@playwright/test';
import { loginAs } from './helpers';

// A member leaves an organization on their own, from its Users page.

const ME = { id: 'u-dev', username: 'dev', email: 'dev@test.com', role: 'user' };
const ORG = 'org-team';
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

test('a Developer leaves after the question and lands on an empty list of organizations', async ({ page }) => {
  let member = true;
  const sent: string[] = [];
  const org = { id: ORG, name: 'Acme team', slug: 'acme', tier: 'FREE', ownerId: 'u-boss', role: 'developer' };
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: {} })));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json(member ? [org] : [])));
  await page.route(`**/api/orgs/${ORG}`, (route) => route.fulfill(member ? json(org) : json({ error: 'not found' }, 404)));
  await page.route(`**/api/orgs/${ORG}/my-access`, (route) => route.fulfill(json({ actions: {} })));
  await page.route(`**/api/orgs/${ORG}/invites`, (route) => route.fulfill(json([])));
  await page.route(`**/api/orgs/${ORG}/members`, (route) => route.fulfill(json([{ orgId: ORG, userId: ME.id, role: 'developer', email: ME.email, username: ME.username }])));
  await page.route(`**/api/orgs/${ORG}/members/*`, (route) => {
    sent.push(`${route.request().method()} ${route.request().url().split('/').pop()}`);
    member = false;
    return route.fulfill(json({ status: 'removed' }));
  });
  await loginAs(page, ME);
  await page.route('**/api/auth/me', (route) => route.fulfill(json(ME)));

  await page.goto(`/orgs/${ORG}?tab=members`);
  await page.getByRole('button', { name: 'Leave organization' }).click();
  const question = page.getByRole('dialog', { name: 'Leave organization' });
  await expect(question).toContainText('Your sign-in and own access keys stop working here at once.');
  await expect(question.getByTestId('modal-cancel')).toBeFocused();
  expect(sent).toEqual([]);
  await question.getByRole('button', { name: 'Leave', exact: true }).click();
  await expect(page.getByTestId('left-org')).toHaveText('You left the organization.');
  await expect(page.getByText('No organizations yet.')).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);
  expect(sent).toEqual([`DELETE ${ME.id}`]);
});

test('an accountable owner who is alone is offered an invitation or deletion, and the handover once somebody joined', async ({ page }) => {
  const org = { id: ORG, name: 'Acme team', slug: 'acme', tier: 'FREE', ownerId: ME.id, role: 'owner' };
  const members = [{ orgId: ORG, userId: ME.id, role: 'owner', email: ME.email, username: ME.username }];
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: {} })));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([org])));
  await page.route(`**/api/orgs/${ORG}`, (route) => route.fulfill(json(org)));
  await page.route(`**/api/orgs/${ORG}/my-access`, (route) => route.fulfill(json({ actions: { 'org:Delete': true, 'iam:InviteMember': true } })));
  await page.route(`**/api/orgs/${ORG}/invites`, (route) => route.fulfill(json([])));
  await page.route(`**/api/orgs/${ORG}/members`, (route) => route.fulfill(json(members)));
  await loginAs(page, ME);
  await page.route('**/api/auth/me', (route) => route.fulfill(json(ME)));

  await page.goto('/orgs');
  const row = page.getByRole('listitem').filter({ hasText: 'Acme team' });
  await expect(row).toContainText('Accountable owner, and the only member.');
  await expect(row.getByRole('link', { name: 'hand the organization over' })).toHaveCount(0);
  await row.getByRole('link', { name: 'delete it in its settings' }).click();
  const zone = page.getByRole('region', { name: 'Danger zone' });
  await expect(zone).toContainText('You are the only member, so nobody else loses access.');

  await page.goto('/orgs');
  await row.getByRole('link', { name: 'Invite somebody' }).click();
  await expect(page.getByRole('button', { name: 'Send invite' })).toBeVisible();
  await expect(page.getByRole('row', { name: /dev@test\.com/ })).toContainText('the only member');

  members.push({ orgId: ORG, userId: 'u-next', role: 'admin', email: 'next@test.com', username: 'next' });
  await page.reload();
  await expect(page.getByRole('row', { name: /dev@test\.com/ }).getByRole('link', { name: 'hand the organization over' })).toBeVisible();
});

// The owner who is alone, on the list of organizations: `members` is read at each request, so a test may add to it.
async function ownerAlone(page: Page) {
  const org = { id: ORG, name: 'Acme team', slug: 'acme', tier: 'FREE', ownerId: ME.id, role: 'owner' };
  const members = [{ orgId: ORG, userId: ME.id, role: 'owner', email: ME.email, username: ME.username }];
  await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: {} })));
  await page.route('**/api/provision', (route) => route.fulfill(json([])));
  await page.route(/\/api\/orgs(\?.*)?$/, (route) => route.fulfill(json([org])));
  await page.route(`**/api/orgs/${ORG}`, (route) => route.fulfill(json(org)));
  await page.route(`**/api/orgs/${ORG}/my-access`, (route) => route.fulfill(json({ actions: { 'org:Delete': true } })));
  await page.route(`**/api/orgs/${ORG}/invites`, (route) => route.fulfill(json([])));
  await page.route(`**/api/orgs/${ORG}/members`, (route) => route.fulfill(json(members)));
  await loginAs(page, ME);
  await page.route('**/api/auth/me', (route) => route.fulfill(json(ME)));
  await page.goto('/orgs');
  return { members, row: page.getByRole('listitem').filter({ hasText: 'Acme team' }) };
}

test('somebody who joined after the list was read is named before the organization can be deleted', async ({ page }) => {
  const { members, row } = await ownerAlone(page);
  await expect(row).toContainText('the only member');
  members.push({ orgId: ORG, userId: 'u-next', role: 'admin', email: 'next@test.com', username: 'next' });
  // A click inside the app: what the list read is still in the cache.
  await row.getByRole('link', { name: 'delete it in its settings' }).click();
  const zone = page.getByRole('region', { name: 'Danger zone' });
  await expect(zone).toContainText('1 other person loses access: next@test.com.');
});

test('on a phone the sentence takes its own line under the name', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const { row } = await ownerAlone(page);
  const sentence = row.getByText('the only member');
  await expect(sentence).toBeVisible();
  const name = (await row.getByText('Acme team', { exact: true }).boundingBox())!;
  const told = (await sentence.boundingBox())!;
  expect(name.width).toBeGreaterThan(100);
  expect(told.y).toBeGreaterThan(name.y + name.height);
});
