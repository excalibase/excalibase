import { test, expect, type Page, type Route } from '@playwright/test';
import { loginAs, mockCloudMode, mockProject, FORCED_V2 } from './helpers';

const PROJECT = 'test-project';
const BACKUPS_URL = `/project/${PROJECT}/operations/backups`;

type BackupRow = {
  id: string;
  projectId: string;
  timestamp: string;
  type: string;
  status: string;
  size?: string;
};

interface BackupListResponse {
  backups: BackupRow[];
  backupEnabled: boolean;
  schedule: string;
  retentionDays: number;
}

const sampleBackups: BackupRow[] = [
  { id: 'backup-001', projectId: PROJECT, timestamp: '2026-05-04T10:00:00Z', type: 'MANUAL', status: 'COMPLETED', size: '120 MB' },
  { id: 'backup-002', projectId: PROJECT, timestamp: '2026-05-05T02:00:00Z', type: 'SCHEDULED', status: 'IN_PROGRESS', size: '0 B' },
];

async function mockBackupList(page: Page, body: BackupListResponse) {
  await page.route(`**/api/provision/${PROJECT}/backup/list*`, (route: Route) =>
    route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify(body) })
  );
}

async function mockTriggerBackup(page: Page, opts: { fail?: boolean } = {}) {
  await page.route(`**/api/provision/${PROJECT}/backup/trigger`, (route: Route) => {
    if (opts.fail) {
      return route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: 'r2 unreachable' }) });
    }
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        id: 'backup-fresh',
        projectId: PROJECT,
        timestamp: new Date().toISOString(),
        type: 'MANUAL',
        status: 'IN_PROGRESS',
      }),
    });
  });
}

async function mockRestore(page: Page, opts: { fail?: boolean; capture?: { body?: unknown } } = {}) {
  await page.route(`**/api/provision/${PROJECT}/backup/restore`, async (route: Route) => {
    if (opts.capture) {
      try {
        opts.capture.body = JSON.parse(route.request().postData() ?? '{}');
      } catch {
        opts.capture.body = null;
      }
    }
    if (opts.fail) {
      return route.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: 'restore request: newProjectName is required' }) });
    }
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      // The server's real answer: a started job, polled until it completes.
      body: JSON.stringify({ id: 'job-1', sourceProjectId: PROJECT, newProjectId: 'restored-db', status: 'RUNNING', targetKind: 'latest' }),
    });
  });
  await page.route(`**/api/provision/${PROJECT}/backup/restore/job-1`, (route: Route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ id: 'job-1', sourceProjectId: PROJECT, newProjectId: 'restored-db', status: 'COMPLETED', targetKind: 'latest' }),
    }),
  );
}

async function mockMe(page: Page) {
  await page.route('**/api/auth/me', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({ id: '1', username: 'admin', email: 'admin@test.com', role: 'platform_admin' }),
    })
  );
}

test.describe('Backups page', () => {
  test.beforeEach(async ({ page }) => {
    test.skip(FORCED_V2, 'the v1 Backups page; studio_v2 opens Backups in the database panel (studio-v2-data-tabs, DbBackupsTab.test)');
    await loginAs(page);
    await mockCloudMode(page);
    await mockMe(page);
    await mockProject(page, PROJECT);
  });

  test('empty state when there are no backups', async ({ page }) => {
    await mockBackupList(page, { backups: [], backupEnabled: false, schedule: '', retentionDays: 0 });
    await mockTriggerBackup(page);

    await page.goto(BACKUPS_URL);
    await expect(page.getByText('No backups found.', { exact: false })).toBeVisible();
    await expect(page.getByRole('button', { name: /Trigger Backup/i })).toBeEnabled();
  });

  test('renders config tiles + backup history table', async ({ page }) => {
    await mockBackupList(page, {
      backups: sampleBackups,
      backupEnabled: true,
      schedule: '0 2 * * *',
      retentionDays: 7,
    });

    await page.goto(BACKUPS_URL);

    // Config tiles
    await expect(page.getByText('Enabled')).toBeVisible();
    await expect(page.getByText('Nightly backups at 02:00 UTC')).toBeVisible();
    await expect(page.getByText('0 2 * * *')).toHaveCount(0);
    await expect(page.getByText('7 days')).toBeVisible();

    // Table headers
    for (const header of ['Backup ID', 'Timestamp', 'Type', 'Size', 'Status']) {
      await expect(page.getByRole('columnheader', { name: header })).toBeVisible();
    }

    // Both backup rows
    await expect(page.getByText('backup-001')).toBeVisible();
    await expect(page.getByText('backup-002')).toBeVisible();

    // A backup reads its own state: COMPLETED → "Completed", IN_PROGRESS →
    // "In progress"; never a project's "Active" or "Provisioning".
    await expect(page.getByText('Completed').first()).toBeVisible();
    await expect(page.getByText('In progress').first()).toBeVisible();
    await expect(page.getByText('Provisioning')).toHaveCount(0);
  });

  test('trigger backup posts to API and shows success toast', async ({ page }) => {
    await mockBackupList(page, { backups: [], backupEnabled: true, schedule: '0 2 * * *', retentionDays: 7 });
    await mockTriggerBackup(page);

    let triggered = false;
    page.on('request', (req) => {
      if (req.url().endsWith(`/api/provision/${PROJECT}/backup/trigger`) && req.method() === 'POST') {
        triggered = true;
      }
    });

    await page.goto(BACKUPS_URL);
    await page.getByRole('button', { name: /Trigger Backup/i }).click();

    await expect(page.getByText(/Backup triggered successfully/i)).toBeVisible();
    expect(triggered).toBe(true);
  });

  test('trigger failure shows error toast and does not mutate the list', async ({ page }) => {
    await mockBackupList(page, { backups: sampleBackups, backupEnabled: true, schedule: '', retentionDays: 0 });
    await mockTriggerBackup(page, { fail: true });

    await page.goto(BACKUPS_URL);
    await page.getByRole('button', { name: /Trigger Backup/i }).click();

    // The server's own reason, not a generic failure.
    await expect(page.getByText('r2 unreachable')).toBeVisible();
    // Existing backups should still be visible — failure must not wipe history.
    await expect(page.getByText('backup-001')).toBeVisible();
  });

  test('restore tab disables submit until the new instance name is filled', async ({ page }) => {
    await mockBackupList(page, { backups: sampleBackups, backupEnabled: true, schedule: '', retentionDays: 0 });
    await mockRestore(page);

    await page.goto(BACKUPS_URL);
    await page.getByRole('button', { name: /Restore \/ PITR/i }).click();

    const submit = page.getByRole('button', { name: /Restore Latest Backup/i });
    await expect(submit).toBeDisabled();

    await page.getByLabel(/New project name/i).fill('restored-db');
    await expect(submit).toBeEnabled();
  });

  test.describe('in a browser at +07:00', () => {
    test.use({ timezoneId: 'Asia/Ho_Chi_Minh' });

    test('restore in PITR mode toggles indicator + sends targetTime', async ({ page }) => {
      await mockBackupList(page, { backups: sampleBackups, backupEnabled: true, schedule: '', retentionDays: 0 });
      const captured: { body?: unknown } = {};
      await mockRestore(page, { capture: captured });

      await page.goto(BACKUPS_URL);
      await page.getByRole('button', { name: /Restore \/ PITR/i }).click();

      await page.getByLabel(/New project name/i).fill('restored-db');
      await page.getByLabel(/Target Time \(PITR\)/i).fill('2026-05-04T03:30');

      await expect(page.getByText('Point-in-Time Recovery mode enabled')).toBeVisible();
      await expect(page.getByRole('button', { name: /Restore to Point in Time/i })).toBeEnabled();

      await page.getByRole('button', { name: /Restore to Point in Time/i }).click();
      await expect(page.getByText(/Restore completed/)).toBeVisible();

      // The body the studio actually sends — pin that the display name
      // and targetTime survive the form correctly. The project id is
      // generated server-side and only comes back on the response.
      const body = captured.body as { newProjectName?: string; targetTime?: string } | undefined;
      expect(body?.newProjectName).toBe('restored-db');
      // The browser's local time (Asia/Ho_Chi_Minh here) goes out as a zoned instant.
      expect(body?.targetTime).toBe('2026-05-03T20:30:00.000Z');
    });
  });

  test('full restore (no targetTime) sends correct payload and shows success', async ({ page }) => {
    await mockBackupList(page, { backups: sampleBackups, backupEnabled: true, schedule: '', retentionDays: 0 });
    const captured: { body?: unknown } = {};
    await mockRestore(page, { capture: captured });

    await page.goto(BACKUPS_URL);
    await page.getByRole('button', { name: /Restore \/ PITR/i }).click();

    await page.getByLabel(/New project name/i).fill('restored-db');
    await page.getByRole('button', { name: /Restore Latest Backup/i }).click();

    await expect(page.getByText(/Restore completed/)).toBeVisible();
    await expect(page.getByTestId('restore-result').getByText('restored-db')).toBeVisible();

    const body = captured.body as { newProjectName?: string; targetTime?: unknown } | undefined;
    expect(body?.newProjectName).toBe('restored-db');
    // targetTime must be undefined / empty so the backend dispatches
    // to "latest" — the studio strips empty strings before POST.
    expect(body?.targetTime ?? '').toBe('');
  });

  test('restore failure surfaces the backend error message', async ({ page }) => {
    await mockBackupList(page, { backups: sampleBackups, backupEnabled: true, schedule: '', retentionDays: 0 });
    await mockRestore(page, { fail: true });

    await page.goto(BACKUPS_URL);
    await page.getByRole('button', { name: /Restore \/ PITR/i }).click();
    await page.getByLabel(/New project name/i).fill('restored-db');
    await page.getByRole('button', { name: /Restore Latest Backup/i }).click();

    // The server's own reason, never axios's "Request failed with status code 400".
    await expect(page.getByText('restore request: newProjectName is required').first()).toBeVisible();
    await expect(page.getByText(/status code/)).toHaveCount(0);
  });
});
