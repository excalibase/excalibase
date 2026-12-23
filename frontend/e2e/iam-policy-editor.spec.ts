import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1140: an IAM policy is written on a Visual tab or a JSON tab, and each shows the other's edits.

const ME = { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin', emailVerifiedAt: '2026-11-01T00:00:00Z' };
const ORG = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' };
const SHOP = {
  id: 'prj-shop', orgId: 'org-1', name: 'Shop', status: 'ACTIVE', namespace: 'n', createdAt: '2026-12-01T00:00:00Z',
  services: [{ kind: 'database', id: 'proj-main', name: 'main', status: 'ACTIVE' }, { kind: 'app', id: 'web', name: 'storefront', status: 'ACTIVE' }],
};
const DEPLOY = 'app:Deploy';
const COLD = { timeout: 45_000 };
test.describe.configure({ timeout: 90_000 });
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

async function openPolicies(page: Page) {
  const problems: string[] = [];
  const saved: unknown[] = [];
  page.on('console', (m) => { if (m.type() === 'error') problems.push(`console: ${m.text()}`); });
  page.on('pageerror', (e) => problems.push(`pageerror: ${e.message}`));
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page, ME);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { iam: true, projectcontainers: true } });
  await at('**/api/auth/me', ME);
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [ORG]);
  await at('**/api/orgs/org-1', ORG);
  await mockOrgAccess(page);
  await at('**/api/provision', []);
  await at('**/api/projects', [SHOP]);
  await at('**/api/orgs/org-1/members', []);
  await at('**/api/orgs/org-1/invites', []);
  await at('**/api/orgs/org-1/iam/actions', { actions: [DEPLOY, 'app:Get', 'database:Get'] });
  await page.route('**/api/orgs/org-1/iam/policies/', (route) => {
    if (route.request().method() !== 'POST') return route.fulfill(json({ policies: [] }));
    saved.push(route.request().postDataJSON());
    return route.fulfill(json({ id: 'pol-1', name: 'deployers' }, 201));
  });
  await page.goto('/orgs/org-1?tab=members');
  await page.getByRole('tab', { name: 'Policies' }).click(COLD);
  await page.getByRole('button', { name: 'New policy' }).click();
  return { problems, saved };
}

test('build a policy visually, edit its JSON, switch back and save', async ({ page }) => {
  const { problems, saved } = await openPolicies(page);
  const first = page.getByRole('group', { name: 'Statement 1' });
  await page.getByLabel('Policy name').fill('deployers');
  await first.getByRole('button', { name: 'Remove project:Get' }).click();
  await first.getByLabel('Service').selectOption('app');
  await first.getByRole('checkbox', { name: DEPLOY }).check();
  await first.getByRole('button', { name: 'Remove *' }).click();
  await first.getByLabel('Add resource').selectOption('project/prj-shop/database/proj-main/app/web');
  await page.screenshot({ path: test.info().outputPath('visual.png'), fullPage: true });

  await page.getByRole('tab', { name: 'JSON' }).click();
  const area = page.getByRole('textbox', { name: 'Policy document' });
  await expect(area).toHaveValue(/"app:Deploy"/);
  await area.fill((await area.inputValue()).replace('"allow"', '"deny"'));
  await page.screenshot({ path: test.info().outputPath('json.png'), fullPage: true });

  await page.getByRole('tab', { name: 'Visual' }).click();
  await expect(first.getByLabel('Effect')).toHaveValue('deny');
  await page.getByRole('button', { name: 'Save policy' }).click();
  await expect.poll(() => saved).toEqual([{
    name: 'deployers',
    document: { version: 1, statements: [{ effect: 'deny', actions: [DEPLOY], resources: ['project/prj-shop/database/proj-main/app/web'] }] },
  }]);
  expect(problems).toEqual([]);
});

test('invalid JSON keeps you on the JSON tab with the reason', async ({ page }) => {
  await openPolicies(page);
  await page.getByRole('tab', { name: 'JSON' }).click();
  await page.getByRole('textbox', { name: 'Policy document' }).fill('{oops');
  await page.getByRole('tab', { name: 'Visual' }).click();
  await expect(page.getByRole('alert')).toContainText('not valid JSON');
  await expect(page.getByRole('tab', { name: 'JSON' })).toHaveAttribute('aria-selected', 'true');
});

test('the editor fits a 390 px screen', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await openPolicies(page);
  await expect(page.getByRole('group', { name: 'Statement 1' }).getByLabel('Service')).toBeVisible();
  const overflow = await page.getByTestId('policy-editor').evaluate((node) => node.scrollWidth - node.clientWidth);
  expect(overflow).toBeLessThanOrEqual(0);
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
  await page.screenshot({ path: test.info().outputPath('phone.png'), fullPage: true });
});
