import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1331: restoring a kept backup says, before the start and after it, that the app's users are not brought back.

const ORG = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' };
const HELD = {
  projectId: 'prj-1', serviceId: 'db1', kind: 'database', status: 'COMPLETED', sizeBytes: 48_234_496,
  takenAt: '2026-12-20T10:00:00Z', deletedAt: '2026-12-20T10:05:00Z', retainedUntil: '2027-01-02T10:00:00Z',
};
const BACKUPS = [
  { ...HELD, id: 'bk-pg', projectName: 'shop', type: 'pg_dump', restorable: true, downloadable: true },
  { ...HELD, id: 'bk-my', projectName: 'blog', type: 'mysqldump', restorable: true, downloadable: true },
  { ...HELD, id: 'bk-doc', projectName: 'notes', type: 'pg_basebackup', restorable: false, downloadable: true },
];
const LEFT_OUT = "Your app's users and sign-in data are not brought back.";
const COLD = { timeout: 45_000 };
test.setTimeout(90_000);

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

async function mockWorld(page: Page) {
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  const me = { id: '1', username: 'admin', email: 'admin@test.com', role: 'admin', emailVerifiedAt: '2026-11-01T00:00:00Z' };
  await loginAs(page, me);
  const at = (pattern: string, body: unknown, status = 200) => page.route(pattern, (route) => route.fulfill(json(body, status)));
  await at('**/api/config', { deploymentMode: 'cloud', features: { projectcontainers: true } });
  await at('**/api/auth/me', me);
  await at('**/api/notices/active', { notice: null });
  await at('**/api/orgs', [ORG]);
  await at('**/api/orgs/org-1', ORG);
  await mockOrgAccess(page);
  await at('**/api/provision', []);
  await at('**/api/projects', []);
  await at('**/api/orgs/org-1/members', []);
  await at('**/api/orgs/org-1/retained-backups', { backups: BACKUPS, retentionDays: 13 });
  await at('**/api/orgs/org-1/retained-backups/*/restore', { databaseId: 'db-new', projectId: 'prj-1', status: 'PROVISIONING' }, 202);
}

test('beside Download, each file that could be taken wrong says what it holds', async ({ page }) => {
  await mockWorld(page);
  await page.goto('/orgs/org-1?tab=settings');
  const row = (project: string) => page.getByTestId('held-backup').filter({ hasText: project });
  await expect(row('blog')).toContainText("This file does not hold your app's users and sign-in data.", COLD);
  await expect(row('notes')).toContainText("This file is a copy of the whole database server, so your app's users and sign-in data are in it.");
  await expect(row('shop')).not.toContainText('This file');
  await page.getByTestId('held-backups').scrollIntoViewIfNeeded();
  await page.getByTestId('held-backups').screenshot({ path: test.info().outputPath('kept-backups.png') });
});

for (const { project, inFile } of [
  { project: 'shop', inFile: 'The downloaded file still holds them.' },
  { project: 'blog', inFile: 'The downloaded file does not hold them either.' },
]) {
  test(`restoring the kept backup of ${project} says the app users are not brought back`, async ({ page }) => {
    await mockWorld(page);
    await page.goto('/orgs/org-1?tab=settings');
    const row = page.getByTestId('held-backup').filter({ hasText: project });
    await row.getByRole('button', { name: 'Restore' }).click(COLD);
    const confirm = page.getByTestId('held-restore-confirm');
    await expect(confirm).toContainText(`${LEFT_OUT} ${inFile}`);
    await confirm.scrollIntoViewIfNeeded();
    await page.screenshot({ path: test.info().outputPath('dialog.png'), fullPage: true });
    await confirm.getByLabel(/Name for the new database/).fill('restored');
    await confirm.getByRole('button', { name: 'Restore into a new database' }).click();
    const started = page.getByRole('status').filter({ hasText: 'Restoring into a new database' });
    await expect(started).toContainText(`${LEFT_OUT} ${inFile}`);
    await expect(confirm).toBeHidden();
    await page.screenshot({ path: test.info().outputPath('started.png'), fullPage: true });
  });
}
