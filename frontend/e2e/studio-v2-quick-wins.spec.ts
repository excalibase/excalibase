import { test, expect, type Page } from '@playwright/test';
import { FORCED_V2, loginAs, mockProject, mockSchemaEndpoints } from './helpers';

// Studio v2 quick wins: one name for the project, a calm overview, a first-API-call checklist, readable muted text.

const PROJECT = 'test-project';

async function openV2(page: Page, path: string) {
  await loginAs(page);
  await mockProject(page);
  await mockSchemaEndpoints(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { studio_v2: true } } }));
  await page.route(`**/api/provision/${PROJECT}`, (route) =>
    route.fulfill({
      json: {
        projectId: PROJECT, projectName: 'test1', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE', namespace: 'excalibase-test',
        status: 'ACTIVE', currentStage: 'COMPLETED', host: 'localhost', port: '5432', databaseName: 'testdb', deletionProtection: true,
        createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
      },
    }));
  await page.route(`**/api/projects/${PROJECT}/sdk-keys/`, (route) => route.fulfill({ json: { keys: [] } }));
  await page.route(`**/api/projects/${PROJECT}/cors`, (route) => route.fulfill({ json: { allowedOrigins: [], allowWildcard: false } }));
  await page.goto(path);
}

test.describe('Studio v2 quick wins', () => {
  test.skip(!FORCED_V2, 'needs studio_v2 served on');

  test('the database overview leads with the project name, offers the SQL editor, and has no Delete', async ({ page }) => {
    await openV2(page, `/project/${PROJECT}/database/overview`);
    await expect(page.getByRole('heading', { level: 1, name: 'test1' })).toBeVisible();
    await expect(page.getByTestId('project-id')).toHaveText(PROJECT);
    await expect(page.getByRole('link', { name: 'Open SQL editor' })).toBeVisible();
    await expect(page.getByRole('button', { name: /delete project/i })).toHaveCount(0);
    await expect(page.getByRole('button', { name: /provisioning steps/i })).toHaveAttribute('aria-expanded', 'false');
  });

  test('the API Keys page opens with the three-step checklist', async ({ page }) => {
    await openV2(page, `/project/${PROJECT}/api-keys`);
    const guide = page.getByTestId('first-api-call-guide');
    await expect(guide.getByRole('listitem')).toHaveCount(3);
    await expect(guide.getByRole('link', { name: 'Open Settings' })).toHaveAttribute('href', `/project/${PROJECT}/settings`);
  });

  test('muted text is readable: tertiary text is no darker than AA on the page background', async ({ page }) => {
    await openV2(page, `/project/${PROJECT}/api-keys`);
    const ratio = await page.evaluate(() => {
      const probe = document.createElement('p');
      probe.className = 'text-text-tertiary';
      document.body.append(probe);
      const channels = (css: string) => css.match(/\d+(\.\d+)?/g)!.slice(0, 3).map(Number);
      const lum = (rgb: number[]) => {
        const [r, g, b] = rgb.map((v) => { const c = v / 255; return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; });
        return 0.2126 * r + 0.7152 * g + 0.0722 * b;
      };
      const text = lum(channels(getComputedStyle(probe).color));
      const back = lum(channels(getComputedStyle(document.body).backgroundColor));
      probe.remove();
      return (Math.max(text, back) + 0.05) / (Math.min(text, back) + 0.05);
    });
    expect(ratio).toBeGreaterThanOrEqual(4.5);
  });
});
