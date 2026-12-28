import { test, expect } from '@playwright/test';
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
