import type { Page } from '@playwright/test';
import { loginAs } from './helpers';

// A mocked install for the screen checks of EXC-1035: one project with a database and an app.
const NOW = '2026-10-01T00:00:00Z';
const OWNER_ID = '4a387d4644aec2c9921250fd6d63b6c9';

const project = (status: string) => ({
  projectId: 'p1', projectName: 'desk-pg', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', tier: 'FREE',
  status, currentStage: status === 'ACTIVE' ? 'COMPLETED' : 'WAITING_FOR_READY', port: 5432, databaseName: 'app',
  username: 'excalibase_app', backupEnabled: true, backupSchedule: '0 2 * * *', createdAt: NOW, updatedAt: NOW,
});
const APP = { id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1.4', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, createdAt: NOW, updatedAt: NOW };
const DEPLOY = { id: 'd1', appId: 'api', projectId: 'p1', revision: 1, image: 'ghcr.io/me/api:1.4', status: 'succeeded', createdBy: OWNER_ID, createdAt: NOW };

export interface WorldOptions {
  readonly status?: string;
  // What the signed-in person's membership lookup answers; a person outside the org gets no org.
  readonly members?: readonly { userId: string; username: string }[];
}

const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });

export async function screensWorld(page: Page, options: WorldOptions = {}) {
  const status = options.status ?? 'ACTIVE';
  const calls: string[] = [];
  page.on('request', (request) => calls.push(new URL(request.url()).pathname));
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill(json({ error: 'not found' }, 404)));
  await loginAs(page, { id: '1', username: 'guestdesk', email: 'guest@example.com', role: 'user' });
  const at = (pattern: string, body: unknown) => page.route(pattern, (route) => route.fulfill(json(body)));
  const org = { id: 'org-1', name: "guestdesk's organization", slug: 'guestdesk', tier: 'FREE', ownerId: '1', role: 'owner' };
  await at('**/api/config', { deploymentMode: 'cloud', appHosting: true, sites: false, storage: false, features: { credits: true }, credits: { termsVersion: '1' } });
  await at('**/api/auth/me', { id: '1', username: 'guestdesk', email: 'guest@example.com', role: 'user' });
  await at('**/api/orgs', [org]);
  await at('**/api/orgs/', [org]);
  await at('**/api/orgs/org-1/members', options.members ?? [{ userId: OWNER_ID, username: 'mai', email: 'mai@example.com', role: 'owner', orgId: 'org-1' }]);
  await at('**/api/orgs/invites/accept', { orgId: 'org-1', role: 'developer' });
  await at('**/api/provision', [project(status)]);
  await at('**/api/provision/p1', project(status));
  await at('**/api/tiers', [{ tier: 'FREE', cpu: '1', memory: '2Gi', storageSize: '10Gi' }]);
  await at('**/api/projects/p1/apps/', [APP]);
  await at('**/api/projects/p1/apps/api', APP);
  await at('**/api/projects/p1/apps/api/domains/', []);
  await at('**/api/projects', []);
  await at('**/api/projects/p1/apps/api/deploys*', [DEPLOY]);
  await at('**/api/projects/p1/storage/buckets', []);
  await at('**/api/projects/p1/functions', []);
  await at('**/api/projects/p1/functions/runtime/status', status === 'ACTIVE' ? { status: 'healthy', healthy: true } : { status: 'starting', healthy: false });
  await at('**/api/provision/p1/backups*', { backups: [{ id: 'b1', type: 'MANUAL', status: 'COMPLETED', timestamp: NOW }], retentionDays: 14 });
  await at('**/api/provision/p1/backup/list*', { backups: [{ id: 'b1', type: 'MANUAL', status: 'COMPLETED', timestamp: NOW }], retentionDays: 14 });
  return { calls };
}
