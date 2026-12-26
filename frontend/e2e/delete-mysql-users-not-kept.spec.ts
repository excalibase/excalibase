import { test, expect, type Page } from '@playwright/test';
import { loginAs, mockOrgAccess } from './helpers';

// EXC-1331: before a MySQL database is deleted, the person reads that the kept backup does not hold the app's users.

const NOT_KEPT = "The kept backup does not hold your app's users and sign-in data. They are deleted for good.";
const COLD = { timeout: 45_000 };
test.setTimeout(90_000);

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const database = (id: string, name: string) => ({ kind: 'database', id, name, status: 'ACTIVE' });

async function mockWorld(page: Page, engine: Record<string, unknown>, names: string[]) {
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not mocked' }, 404)));
  await loginAs(page);
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  const instances = names.map((name, index) => ({
    projectId: `db-${index + 1}`, projectName: name, orgId: 'org-1', tier: 'FREE', namespace: 'ns', status: 'ACTIVE', currentStage: 'COMPLETED',
    host: 'localhost', port: '5432', databaseName: `${name}_db`, backupEnabled: true, backupSchedule: '0 3 * * *', backupRetentionDays: 7,
    createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z', ...engine,
  }));
  await at('**/api/config', { deploymentMode: 'cloud', features: { projectcontainers: true, multidatabase: true } });
  await at('**/api/orgs', [{ id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: '1', role: 'owner' }]);
  await mockOrgAccess(page);
  await at('**/api/projects', [{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-12-01T00:00:00Z',
    services: names.map((name, index) => database(`db-${index + 1}`, name)) }]);
  await at('**/api/provision', instances);
  for (const instance of instances) await at(`**/api/provision/${instance.projectId}`, instance);
  await at('**/api/projects/db-1/apps/', []);
}

const ENGINES = [
  { label: 'mysql', engine: { databaseType: 'MYSQL', mysqlVersion: '8.4.9' }, told: true },
  { label: 'postgres', engine: { databaseType: 'POSTGRESQL', postgresVersion: '17' }, told: false },
  { label: 'documentdb', engine: { databaseType: 'POSTGRESQL', postgresVersion: '17', documentDb: true }, told: false },
];

for (const { label, engine, told } of ENGINES) {
  for (const { many, names, open } of [
    { many: 'project', names: ['shop'], open: 'db-1' },
    { many: 'database', names: ['shop', 'ledger'], open: 'db-2' },
  ]) {
    test(`deleting a ${label} ${many} ${told ? 'says' : 'does not say'} the users are not kept`, async ({ page }) => {
      await mockWorld(page, engine, names);
      await page.goto(`/project/${open}/settings`);
      const note = page.getByTestId('deletion-grace-note');
      await expect(note).toContainText('Kept backups are purged 13 days after that.', COLD);
      await expect(note).toContainText(told ? NOT_KEPT : 'Until then an org owner can cancel.');
      if (!told) await expect(note).not.toContainText(NOT_KEPT);
      if (told) {
        await note.scrollIntoViewIfNeeded();
        await page.screenshot({ path: test.info().outputPath(`danger-zone-${many}.png`) });
      }
      await page.getByTestId('delete-project-btn').click();
      const box = page.getByRole('checkbox', { name: /Also delete the backups/ });
      await expect(box).toBeVisible();
      await expect(page.getByText(NOT_KEPT, { exact: true })).toHaveCount(told ? 1 : 0);
      await page.screenshot({ path: test.info().outputPath(`dialog-${many}.png`) });
      await box.check();
      await expect(page.getByText(NOT_KEPT, { exact: true })).toHaveCount(0);
      await page.getByRole('button', { name: 'Cancel' }).click();
      await expect(box).toBeHidden();
    });
  }
}
