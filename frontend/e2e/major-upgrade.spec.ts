import { test, expect, Page } from '@playwright/test';
import { loginAs, mockInstances, mockSchemaEndpoints } from './helpers';

const PROJECT_ID = 'test-project';
// The dev server compiles lazy routes on first request.
const FIRST_RENDER = 20_000;
const UPGRADE_URL = `**/api/provision/${PROJECT_ID}/major-upgrade`;

const RUN = {
  id: 'mu-1', projectId: PROJECT_ID, engine: 'POSTGRESQL', fromVersion: '16', toVersion: '17',
  status: 'RUNNING', step: 'UPGRADE_CHECKING', safetyBackupId: 'backup-1', converted: false, warnings: [],
  startedAt: '2026-10-29T10:00:00Z',
};

function upgradeInfo(overrides: Record<string, unknown> = {}) {
  return {
    engine: 'POSTGRESQL', deploymentMode: 'k8s', currentVersion: '16', targets: ['17'], supported: true,
    reason: '', blockers: [], downtime: 'The database is offline for a few minutes.', latest: null,
    ...overrides,
  };
}

async function json(page: Page, pattern: string | RegExp, body: unknown, status = 200) {
  await page.route(pattern, (route) =>
    route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) }),
  );
}

async function mockProject(page: Page, majorupgrade: boolean) {
  await json(page, '**/api/config', { deploymentMode: 'cloud', features: { majorupgrade } });
  await mockInstances(page, PROJECT_ID);
  await mockSchemaEndpoints(page, PROJECT_ID);
  await json(page, /\/api\/orgs(\?.*)?$/, [{ id: 'org-1', name: 'Org One', slug: 'org-one', tier: 'FREE', ownerId: '1', role: 'admin' }]);
  await json(page, `**/api/provision/${PROJECT_ID}`, {
    projectId: PROJECT_ID, projectName: 'shop', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE',
    namespace: 'org-1-test-project', status: 'ACTIVE', currentStage: 'COMPLETED', host: 'localhost', port: 5432,
    databaseName: 'app', postgresVersion: '16', backupEnabled: false,
    createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
  });
}

test.describe('Major version upgrade', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
  });


  test('the snapshot is downloaded from the card as a complete custom dump', async ({ page }) => {
    await mockProject(page, true);
    await json(page, UPGRADE_URL, upgradeInfo());
    let posted = '';
    await page.context().route(`**/api/provision/${PROJECT_ID}/snapshot/export`, (route) => {
      posted = route.request().postData() ?? '';
      return route.fulfill({
        status: 200, contentType: 'application/octet-stream',
        headers: { 'content-disposition': 'attachment; filename="shop.dump"' }, body: 'PGDMP',
      });
    });
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const button = page.getByRole('button', { name: 'Download snapshot' });
    await expect(button).toBeEnabled({ timeout: FIRST_RENDER });
    const download = page.waitForEvent('download');
    await button.click();
    expect((await download).suggestedFilename()).toBe('shop.dump');
    expect(posted).toBe('format=custom');
    await expect(page.getByTestId('major-upgrade-snapshot-failed')).toHaveCount(0);
  });

  test('a download refused before it starts is told in the card, and Studio stays', async ({ page }) => {
    await mockProject(page, true);
    await json(page, UPGRADE_URL, upgradeInfo());
    await page.context().route(`**/api/provision/${PROJECT_ID}/snapshot/export`, (route) => route.fulfill({
      status: 429, contentType: 'application/json', headers: { 'x-frame-options': 'DENY' },
      body: JSON.stringify({ error: 'a snapshot of this project is already being exported; wait for it to finish' }),
    }));
    await page.goto(`/project/${PROJECT_ID}/settings`);
    const button = page.getByRole('button', { name: 'Download snapshot' });
    await expect(button).toBeEnabled({ timeout: FIRST_RENDER });
    await button.click();
    await expect(page.getByTestId('major-upgrade-snapshot-failed')).toContainText('did not start');
    await expect(page).toHaveURL(new RegExp(`/project/${PROJECT_ID}/settings`));
    await expect(page.getByTestId('major-upgrade-card')).toBeVisible();
  });

  test('a single host upgrades without a snapshot step', async ({ page }) => {
    await mockProject(page, true);
    await json(page, UPGRADE_URL, upgradeInfo({ deploymentMode: 'docker' }));
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('major-upgrade-btn')).toBeEnabled({ timeout: FIRST_RENDER });
    await expect(page.getByTestId('major-upgrade-card')).not.toContainText(/snapshot/i);
    await page.getByTestId('major-upgrade-btn').click();
    await page.getByTestId('confirm-input').fill(PROJECT_ID);
    await expect(page.getByTestId('modal-confirm')).toBeEnabled();
    await page.getByTestId('modal-cancel').click();
  });

  test('blockers keep the upgrade from starting', async ({ page }) => {
    await mockProject(page, true);
    await json(page, UPGRADE_URL, upgradeInfo({ blockers: ['the extension "foo" is not offered on newer majors'] }));
    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('major-upgrade-blockers')).toContainText('"foo"', { timeout: FIRST_RENDER });
    await expect(page.getByTestId('major-upgrade-btn')).toBeDisabled();
  });

  test('an admin confirms by name, then follows the run to completion', async ({ page }) => {
    await mockProject(page, true);
    let started = false;
    let polls = 0;
    const posted: unknown[] = [];
    await page.route(UPGRADE_URL, (route) => {
      if (route.request().method() === 'POST') {
        posted.push(route.request().postDataJSON());
        started = true;
        return route.fulfill({ status: 202, contentType: 'application/json', body: JSON.stringify({ upgrade: RUN }) });
      }
      if (!started) return route.fulfill({ json: upgradeInfo() });
      polls += 1;
      const latest = polls < 2
        ? { ...RUN, step: 'UPGRADE_CONVERTING' }
        : { ...RUN, status: 'COMPLETED', step: 'UPGRADE_FINISHING', warnings: ['statistics are still being rebuilt'] };
      return route.fulfill({ json: upgradeInfo({ currentVersion: polls < 2 ? '16' : '17', targets: polls < 2 ? ['17'] : [], latest }) });
    });

    await page.goto(`/project/${PROJECT_ID}/settings`);
    await expect(page.getByTestId('major-upgrade-target')).toHaveValue('17', { timeout: FIRST_RENDER });
    await expect(page.getByTestId('major-upgrade-warning')).toContainText('cannot be undone');
    await expect(page.getByTestId('major-upgrade-warning')).toContainText('cannot be restored');

    await expect(page.getByRole('button', { name: 'Download snapshot' })).toBeEnabled();
    await expect(page.getByTestId('major-upgrade-btn')).toBeDisabled();
    await page.getByTestId('major-upgrade-way-back-ack').check();
    await page.getByTestId('major-upgrade-btn').click();
    await page.getByTestId('confirm-input').fill('shop');
    await expect(page.getByTestId('modal-confirm')).toBeDisabled();
    await page.getByTestId('confirm-input').fill(PROJECT_ID);
    await page.getByTestId('modal-confirm').click();

    await expect(page.getByTestId('major-upgrade-running')).toContainText('Checking');
    expect(posted).toEqual([{ targetVersion: '17', confirm: true }]);
    await expect(page.getByTestId('major-upgrade-running')).toContainText('Converting the data', { timeout: 8_000 });
    await expect(page.getByTestId('major-upgrade-completed')).toContainText('statistics are still being rebuilt', { timeout: 8_000 });
  });
});
