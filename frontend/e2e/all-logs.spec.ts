import { test, expect, type Page } from '@playwright/test';
import { FORCED_V2, loginAs, mockProjectRole, mockSchemaEndpoints } from './helpers';

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const ago = (seconds: number) => new Date(Date.now() - seconds * 1000).toISOString();
const SHOTS = process.env.STUDIO_SHOTS_DIR;

async function mockLogs(page: Page, { refuseApps = false } = {}) {
  await page.route('**/api/projects/test-project/**', (route) => route.fulfill(json([])));
  await page.route('**/api/provision/test-project/logs**', (route) => route.fulfill(json({
    logs: `${ago(300)} UTC [1] LOG: database system is ready\nplain line without a time\n`,
    retentionHours: 24,
  })));
  await page.route('**/api/projects/test-project/functions', (route) => route.fulfill(json([{ id: 'hello' }])));
  await page.route('**/api/projects/test-project/functions/hello/logs', (route) => route.fulfill(json({
    logs: [{ level: 'error', msg: 'hello failed <b>not bold</b>', ts: Date.now() - 120_000 }],
  })));
  await page.route('**/api/projects/test-project/apps/', (route) => (refuseApps
    ? route.fulfill(json({ error: 'forbidden' }, 403))
    : route.fulfill(json([{ id: 'web', name: 'Web', projectId: 'test-project' }]))));
  await page.route('**/api/projects/test-project/apps/web/logs**', (route) => route.fulfill(json({
    lines: [{ pod: 'web-1', time: ago(60), text: 'GET /health 200' }],
  })));
}

test.describe('All logs (studio v2)', () => {
  test.skip(!FORCED_V2, 'the merged Logs page is Studio v2 only; run with STUDIO_FORCE_V2=1');

  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await page.route('**/api/config', (route) => route.fulfill(json({ deploymentMode: 'cloud', features: { studio_v2: true } })));
    await mockProjectRole(page, 'developer');
    await mockSchemaEndpoints(page);
  });

  test('one list with the source on each line, untimed lines apart, a refused source named', async ({ page }) => {
    await mockLogs(page, { refuseApps: true });
    await page.goto('/project/test-project/monitoring/logs');
    const lines = page.getByTestId('log-lines');
    await expect(lines).toContainText('database system is ready');
    await expect(lines).toContainText('hello failed <b>not bold</b>');
    await expect(lines.locator('b')).toHaveCount(0);
    await expect(page.getByTestId('log-untimed')).toContainText('plain line without a time');
    await expect(page.getByTestId('log-source-apps')).toContainText('not allowed to read');
    await expect(page.getByTestId('log-reach')).toContainText('since their runtime last started');
    await expect(page.getByTestId('log-empty')).toHaveCount(0);
  });

  test('filters by source and by text without proving that nothing happened', async ({ page }) => {
    await mockLogs(page);
    await page.goto('/project/test-project/monitoring/logs');
    await expect(page.getByTestId('log-lines')).toContainText('GET /health 200');
    await page.getByLabel('Source').selectOption({ label: 'hello' });
    await expect(page.getByTestId('log-lines')).not.toContainText('GET /health 200');
    await page.getByLabel('Source').selectOption({ label: 'All sources' });
    await page.getByLabel('Search logs').fill('zzz-nothing');
    await expect(page.getByTestId('log-filtered-out')).toContainText('does not show that nothing happened');
    await expect(page).not.toHaveURL(/zzz-nothing/);
  });

  test('keyboard reaches the controls and the log; screenshots', async ({ page }) => {
    await mockLogs(page);
    await page.goto('/project/test-project/monitoring/logs');
    await expect(page.getByTestId('log-lines')).toBeVisible();
    await page.getByLabel('Search logs').focus();
    await page.keyboard.press('Tab');
    await expect(page.getByLabel('Source')).toBeFocused();
    const jump = page.getByTestId('log-lines').getByRole('button', { name: 'Jump to newest' });
    await jump.focus();
    await expect(jump).toBeFocused();
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/all-logs-desktop.png`, fullPage: true });
    await page.setViewportSize({ width: 390, height: 800 });
    await expect(page.getByTestId('log-lines')).toBeVisible();
    const overflows = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth);
    expect(overflows).toBe(false);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/all-logs-phone.png`, fullPage: true });
  });
});
