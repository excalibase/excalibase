import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// EXC-868: a project's shared variables, on the project's Settings page.
const PATH = '**/api/projects/test-project/shared-variables/**';

interface Recorded {
  puts: Array<{ name: string; body: unknown }>;
  deletes: string[];
}

async function mockShared(page: Page, role: 'developer' | 'viewer'): Promise<Recorded> {
  const recorded: Recorded = { puts: [], deletes: [] };
  const stored = new Map([['API_URL', 'https://api.test'], ['STRIPE_KEY', 'sk_live_1']]);
  await page.route('**/api/config', (route) =>
    route.fulfill({
      status: 200, contentType: 'application/json',
      body: JSON.stringify({ deploymentMode: 'cloud', appHosting: true, features: {} }),
    }),
  );
  await page.route(PATH, (route) => {
    const request = route.request();
    const name = decodeURIComponent(new URL(request.url()).pathname.split('/').filter(Boolean).at(-1) ?? '');
    if (request.method() === 'PUT') {
      recorded.puts.push({ name, body: request.postDataJSON() });
      stored.set(name, (request.postDataJSON() as { value: string }).value);
      return route.fulfill({ status: 201, contentType: 'application/json', body: JSON.stringify({ name, created: true }) });
    }
    if (request.method() === 'DELETE') {
      recorded.deletes.push(name);
      stored.delete(name);
      return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ name, deleted: true }) });
    }
    const showValues = role === 'developer';
    const variables = [...stored.entries()].sort().map(([key, value]) => (showValues ? { name: key, value } : { name: key }));
    return route.fulfill({
      status: 200, contentType: 'application/json',
      body: JSON.stringify({ projectId: 'test-project', valuesVisible: showValues, canChange: showValues, max: 100, variables }),
    });
  });
  return recorded;
}

test.describe('Shared variables', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
  });

  test('a developer adds, reveals and removes a shared variable', async ({ page }) => {
    const recorded = await mockShared(page, 'developer');
    await page.goto('/project/test-project/settings');

    const card = page.getByTestId('shared-variables-card');
    await expect(card).toContainText('${{ shared.NAME }}');
    const list = page.getByTestId('shared-variables-list');
    await expect(list).toContainText('STRIPE_KEY');
    await expect(list).not.toContainText('sk_live_1');
    await page.getByRole('button', { name: 'Show STRIPE_KEY' }).click();
    await expect(list).toContainText('sk_live_1');

    await card.getByLabel('Name').fill('REGION');
    await card.getByLabel('Value').fill('eu-west');
    await card.getByRole('button', { name: 'Save variable' }).click();
    await expect(list).toContainText('REGION');
    expect(recorded.puts).toEqual([{ name: 'REGION', body: { value: 'eu-west' } }]);

    await page.getByRole('button', { name: 'Remove API_URL' }).click();
    await expect(page.getByTestId('shared-variables-confirm')).toContainText('fail their next deploy');
    await page.getByRole('button', { name: 'Remove variable' }).click();
    await expect(list).not.toContainText('API_URL');
    expect(recorded.deletes).toEqual(['API_URL']);
  });

  test('a viewer sees the names and nothing else', async ({ page }) => {
    const recorded = await mockShared(page, 'viewer');
    await page.goto('/project/test-project/settings');

    const list = page.getByTestId('shared-variables-list');
    await expect(list).toContainText('STRIPE_KEY');
    await expect(page.getByTestId('shared-variables-names-only')).toBeVisible();
    await expect(list).not.toContainText('sk_live_1');
    await expect(list.getByRole('button')).toHaveCount(0);
    await expect(page.getByTestId('shared-variables-card').getByLabel('Value')).toHaveCount(0);
    expect(recorded.puts).toEqual([]);
  });
});
