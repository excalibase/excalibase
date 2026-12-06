import { test, expect, type Page, type Route } from '@playwright/test';
import { loginAs, mockProject, mockProjectRole, mockSchemaEndpoints, openApp } from './helpers';

// Previews of pull requests of a git-connected app (EXC-660): the card on the container page, shown only with apppreviews on.
const APP_PATH = '/api/projects/test-project/apps/app-1';

const app = {
  id: 'app-1',
  projectId: 'test-project',
  name: 'api',
  image: 'registry.local/p-test/api@sha256:aa',
  env: [],
  port: 8080,
  replicas: 1,
  tier: 'STANDARD',
  status: 'ACTIVE',
  version: 2,
  createdAt: '2026-11-01T10:00:00Z',
  updatedAt: '2026-11-01T10:00:00Z',
};

const connection = {
  appId: 'app-1',
  projectId: 'test-project',
  provider: 'github',
  installationId: 501,
  repositoryId: 9001,
  repository: 'acme/api',
  connectedBy: 'u1',
  settings: { branch: 'main', builder: 'auto', rootDir: '', dockerfilePath: '', buildArgs: {} },
  createdAt: '2026-11-05T10:00:00Z',
  updatedAt: '2026-11-05T10:00:00Z',
};

const preview = {
  id: 'pv-1',
  appId: 'app-1',
  number: 7,
  hostname: 'pv--abcdefghijklmnop.apps.example.test',
  status: 'READY',
  commitSha: '2222222222222222222222222222222222222222',
  createdAt: '2026-12-01T10:00:00Z',
  updatedAt: '2026-12-01T10:05:00Z',
  expiresAt: '2026-12-15T10:05:00Z',
};

const json = (route: Route, body: unknown, status = 200) =>
  route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });

async function mockPreviews(page: Page, opts: { flag: boolean; removeRefusal?: string }) {
  const recorded = { removed: [] as string[], modes: [] as unknown[] };
  let previews = [preview];
  let mode = 'pull-requests';
  await page.route('**/api/config', (route) =>
    json(route, { deploymentMode: 'cloud', appHosting: true, features: { appgitbuilds: true, apppreviews: opts.flag } }),
  );
  await page.route(new RegExp(`${APP_PATH}$`), (route) => json(route, app));
  await page.route(new RegExp(`${APP_PATH}/deploys(\\?.*)?$`), (route) => json(route, []));
  await page.route(new RegExp(`${APP_PATH}/logs`), (route) => json(route, { lines: [] }));
  await page.route(new RegExp(`${APP_PATH}/builds(/.*)?$`), (route) => json(route, []));
  await page.route('**/api/projects/test-project/sites/build-secrets', (route) => json(route, []));
  await page.route(new RegExp(`${APP_PATH}/git$`), (route) =>
    json(route, { connected: true, connection, builders: ['auto', 'dockerfile', 'buildpacks'] }),
  );
  await page.route(new RegExp(`${APP_PATH}/previews(/.*)?$`), (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(`${APP_PATH}/previews`, '');
    if (request.method() === 'DELETE') {
      if (opts.removeRefusal) return json(route, { error: opts.removeRefusal }, 409);
      recorded.removed.push(path);
      previews = [];
      return route.fulfill({ status: 204 });
    }
    if (path === '/mode' && request.method() === 'PUT') {
      recorded.modes.push(request.postDataJSON());
      mode = request.postDataJSON().mode;
      return json(route, { mode });
    }
    return json(route, { mode, previews, used: previews.length, max: 3, variables: [] });
  });
  return recorded;
}

test.describe('App previews', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
  });

  test('a developer sees the previews, removes one after confirming, and turns previews off', async ({ page }) => {
    await mockProjectRole(page, 'developer');
    const recorded = await mockPreviews(page, { flag: true });
    await openApp(page, 'test-project', 'app-1', 'deploys');

    await expect(page.getByTestId('app-preview-pv-1')).toContainText('Pull request #7');
    await expect(page.getByTestId('app-previews-usage')).toHaveText('1 of 3 previews in use across the project');
    await page.getByRole('button', { name: /Remove the preview of pull request #7/ }).click();
    expect(recorded.removed).toEqual([]);
    await page.getByRole('button', { name: 'Confirm remove' }).click();
    await expect.poll(() => recorded.removed).toEqual(['/pv-1']);
    await expect(page.getByTestId('app-previews-empty')).toBeVisible();

    await page.getByTestId('app-preview-mode').selectOption('off');
    await expect.poll(() => recorded.modes).toEqual([{ mode: 'off' }]);
  });

  test('a refused removal shows the server message', async ({ page }) => {
    await mockProjectRole(page, 'developer');
    await mockPreviews(page, { flag: true, removeRefusal: 'this preview is being removed; push again once it is gone' });
    await openApp(page, 'test-project', 'app-1', 'deploys');

    await page.getByRole('button', { name: /Remove the preview of pull request #7/ }).click();
    await page.getByRole('button', { name: 'Confirm remove' }).click();
    await expect(page.getByTestId('app-preview-remove-error')).toHaveText(
      'this preview is being removed; push again once it is gone',
    );
  });

  test('a viewer sees the list and no control that changes anything', async ({ page }) => {
    await mockProjectRole(page, 'viewer');
    await mockPreviews(page, { flag: true });
    await openApp(page, 'test-project', 'app-1', 'deploys');

    await expect(page.getByTestId('app-preview-pv-1')).toBeVisible();
    await expect(page.getByTestId('app-preview-mode')).toBeDisabled();
    await expect(page.getByRole('button', { name: /Remove the preview/ })).toHaveCount(0);
    await expect(page.getByTestId('app-preview-access')).toHaveCount(0);
  });

  test('with the flag off the container page has no previews card', async ({ page }) => {
    await mockProjectRole(page, 'developer');
    await mockPreviews(page, { flag: false });
    await openApp(page, 'test-project', 'app-1', 'deploys');

    await expect(page.getByTestId('app-git-connected')).toBeVisible();
    await expect(page.getByTestId('app-previews')).toHaveCount(0);
  });
});
