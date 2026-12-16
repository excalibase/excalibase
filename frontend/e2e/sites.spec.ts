import { test, expect, type Page, type Route } from '@playwright/test';
import { FORCED_V2, expectProjectPages, loginAs, mockProject, mockProjectRole, mockSchemaEndpoints, openSite } from './helpers';

// Sites (EXC-353): static frontend hosting, shown only when /api/config reports sites.
const SITES_PATH = '/api/projects/test-project/sites';

interface SiteState {
  id: string;
  name: string;
  hostname: string;
  url: string;
  spaFallback: boolean;
  liveDeployId?: string;
}

interface DeployState {
  id: string;
  status: 'SUCCEEDED' | 'FAILED' | 'PENDING';
  fileCount: number;
  totalBytes: number;
  spaFallback: boolean;
  createdBy: string;
  createdAt: string;
  label?: string;
}

interface Recorded {
  created: unknown[];
  uploads: Array<{ contentType?: string; bytes: number }>;
  rollbacks: string[];
  patches: unknown[];
  deleted: boolean;
  tokensMade: unknown[];
  tokensRevoked: string[];
}

interface TokenState {
  id: string;
  name: string;
  tokenPrefix: string;
  expiresAt: string;
}

async function mockConfig(page: Page, sites: boolean, siteCustomDomains = false) {
  await page.route('**/api/config', (route) =>
    route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: JSON.stringify({
        deploymentMode: 'cloud',
        appHosting: true,
        sites,
        siteCustomDomains,
        features: {},
      }),
    }),
  );
}

interface DomainRecorded {
  added: unknown[];
  checked: string[];
  removed: string[];
}

// Custom domains (EXC-614): one domain that waits for DNS until it is checked.
async function mockSiteDomainsApi(page: Page): Promise<DomainRecorded> {
  const recorded: DomainRecorded = { added: [], checked: [], removed: [] };
  let domains: Array<Record<string, unknown>> = [];
  const domain = (hostname: string, validation: string, status: string) => ({
    id: 'dom-1',
    siteId: 'site-1',
    projectId: 'test-project',
    hostname,
    validation,
    status,
    hostnameStatus: status === 'ACTIVE' ? 'active' : 'pending',
    certificateStatus: status === 'ACTIVE' ? 'active' : 'pending_validation',
    records: [
      { type: 'CNAME', name: hostname, value: 'cname.example.app', purpose: 'routing' },
      ...(status === 'ACTIVE'
        ? []
        : [
            {
              type: 'TXT',
              name: `_excalibase-challenge.${hostname}`,
              value: 'excalibase-verification=tok-1',
              purpose: 'verification',
            },
          ]),
      ...(validation === 'txt' && status !== 'ACTIVE'
        ? [
            {
              type: 'TXT',
              name: `_acme-challenge.${hostname}`,
              value: 'dcv-1',
              purpose: 'certificate',
            },
          ]
        : []),
    ],
    errors: [],
    createdBy: 'u1',
    createdAt: '2026-10-17T10:00:00Z',
    updatedAt: '2026-10-17T10:00:00Z',
    checkedAt: '2026-10-17T10:00:00Z',
  });
  await page.route(new RegExp(`${SITES_PATH}/site-1/domains(/.*)?$`), async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(`${SITES_PATH}/site-1/domains`, '');
    const method = request.method();
    if (path === '' && method === 'GET') return json(route, domains);
    if (path === '' && method === 'POST') {
      const body = request.postDataJSON() as { hostname: string; validation: string };
      recorded.added.push(body);
      domains = [domain(body.hostname, body.validation, 'PENDING')];
      return json(route, domains[0], 201);
    }
    if (path === '/dom-1/refresh' && method === 'POST') {
      recorded.checked.push('dom-1');
      const current = domains[0] as { hostname: string; validation: string };
      domains = [domain(current.hostname, current.validation, 'ACTIVE')];
      return json(route, domains[0]);
    }
    if (path === '/dom-1' && method === 'DELETE') {
      recorded.removed.push('dom-1');
      domains = [];
      return route.fulfill({ status: 204 });
    }
    return json(route, { error: `unmocked ${method} ${path}` }, 500);
  });
  return recorded;
}

const json = (route: Route, body: unknown, status = 200) =>
  route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) });

// A stateful stand-in for the Sites API: create, upload, roll back, toggle, delete.
async function mockSitesApi(
  page: Page,
  initialDeploys: DeployState[] = [],
  initialSite: SiteState | null = null,
): Promise<Recorded> {
  const recorded: Recorded = {
    created: [],
    uploads: [],
    rollbacks: [],
    patches: [],
    deleted: false,
    tokensMade: [],
    tokensRevoked: [],
  };
  let site: SiteState | null = initialSite;
  let tokens: TokenState[] = [];
  const presentToken = (token: TokenState) => ({
    ...token,
    siteId: 'site-1',
    projectId: 'test-project',
    createdBy: 'u1',
    createdAt: '2026-10-16T10:00:00Z',
    creatorCanDeploy: true,
  });
  let deploys = [...initialDeploys];
  const present = () => ({
    ...site,
    projectId: 'test-project',
    createdBy: 'u1',
    createdAt: '2026-10-16T10:00:00Z',
    updatedAt: '2026-10-16T10:00:00Z',
  });
  const presentDeploys = () =>
    deploys.map((deploy) => ({
      ...deploy,
      siteId: 'site-1',
      projectId: 'test-project',
      live: deploy.id === site?.liveDeployId,
    }));

  await page.route(new RegExp(`${SITES_PATH}(/.*)?$`), async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname.replace(SITES_PATH, '');
    const method = request.method();
    if (path === '/' && method === 'GET') return json(route, site ? [present()] : []);
    if (path === '/limits' && method === 'GET')
      return json(route, {
        maxSites: 5,
        maxDeployBytes: 104857600,
        maxFiles: 20000,
        maxFileBytes: 26214400,
        maxDeploysPerHour: 30,
      });
    if (path === '/site-1/tokens' && method === 'GET') return json(route, tokens.map(presentToken));
    if (path === '/site-1/tokens' && method === 'POST') {
      const body = request.postDataJSON() as { name: string; expiresInDays: number };
      recorded.tokensMade.push(body);
      const token = {
        id: `tok-${tokens.length + 1}`,
        name: body.name,
        tokenPrefix: 'excd_4f1e9a2',
        expiresAt: new Date(Date.now() + body.expiresInDays * 86_400_000).toISOString(),
      };
      tokens = [...tokens, token];
      return json(route, { ...presentToken(token), token: 'excd_4f1e9a2c-shown-once' }, 201);
    }
    const revoked = /^\/site-1\/tokens\/([^/]+)$/.exec(path);
    if (revoked && method === 'DELETE') {
      recorded.tokensRevoked.push(revoked[1]);
      tokens = tokens.filter((token) => token.id !== revoked[1]);
      return route.fulfill({ status: 204 });
    }
    if (path === '/' && method === 'POST') {
      const body = request.postDataJSON() as { name: string; spaFallback: boolean };
      recorded.created.push(body);
      site = {
        id: 'site-1',
        name: body.name,
        hostname: `${body.name}.example.app`,
        url: `https://${body.name}.example.app`,
        spaFallback: body.spaFallback,
      };
      return json(route, present(), 201);
    }
    if (path === '/site-1' && method === 'GET')
      return site ? json(route, present()) : json(route, { error: 'not found' }, 404);
    if (path === '/site-1' && method === 'PATCH') {
      const body = request.postDataJSON() as { spaFallback: boolean };
      recorded.patches.push(body);
      site = site && { ...site, spaFallback: body.spaFallback };
      return json(route, present());
    }
    if (path === '/site-1' && method === 'DELETE') {
      recorded.deleted = true;
      site = null;
      return route.fulfill({ status: 204 });
    }
    if (path === '/site-1/deploys') return json(route, [...presentDeploys()].reverse());
    if (path === '/site-1/deploy' && method === 'POST') {
      recorded.uploads.push({
        contentType: request.headers()['content-type'],
        bytes: request.postDataBuffer()?.length ?? 0,
      });
      const deploy: DeployState = {
        id: `dep-${deploys.length + 1}`,
        status: 'SUCCEEDED',
        fileCount: 2,
        totalBytes: 4096,
        spaFallback: site?.spaFallback ?? true,
        createdBy: 'u1',
        createdAt: `2026-10-16T1${deploys.length + 1}:00:00Z`,
      };
      deploys = [...deploys, deploy];
      site = site && { ...site, liveDeployId: deploy.id };
      return json(
        route,
        { ...deploy, siteId: 'site-1', projectId: 'test-project', live: true },
        201,
      );
    }
    const rollback = /^\/site-1\/deploys\/([^/]+)\/rollback$/.exec(path);
    if (rollback && method === 'POST') {
      recorded.rollbacks.push(rollback[1]);
      site = site && { ...site, liveDeployId: rollback[1] };
      return json(route, present());
    }
    return json(route, { error: `unmocked ${method} ${path}` }, 500);
  });
  return recorded;
}

test.describe('Sites', () => {
  test.beforeEach(async ({ page }) => {
    await loginAs(page);
    await mockProject(page);
    await mockSchemaEndpoints(page);
  });

  test('create a site from the list and see its empty page', async ({ page }) => {
    test.skip(FORCED_V2, 'the list and form are the v1 pages; the new console has its own create form (studio-v2-create-forms)');
    await mockProjectRole(page, 'developer');
    await mockConfig(page, true);
    const recorded = await mockSitesApi(page);

    await page.goto('/project/test-project');
    await page.getByTestId('nav-sites').click();
    await expect(page.getByTestId('sites-empty')).toBeVisible();
    // EXC-620: the plan's limits sit under the list.
    await expect(page.getByTestId('sites-limits')).toContainText('0 of 5 sites');
    await expect(page.getByTestId('sites-limits')).toContainText('30 deploys an hour');

    await page.getByTestId('sites-new').click();
    await page.getByTestId('site-name').fill('studio');
    await expect(page.getByTestId('site-name-error')).toContainText('reserved');
    await expect(page.getByTestId('site-create')).toBeDisabled();
    await page.getByTestId('site-name').fill('shop');
    await page.getByTestId('site-create').click();
    await expect.poll(() => recorded.created).toEqual([{ name: 'shop', spaFallback: true }]);

    await expect(page.getByTestId('site-url')).toHaveAttribute('href', 'https://shop.example.app');
    await expect(page.getByTestId('site-deploys-empty')).toBeVisible();
    await expect(page.getByTestId('site-ci-snippet')).toContainText(
      '/projects/test-project/sites/site-1/deploy',
    );
  });

  // The old page shows everything at once; the new console's site panel splits it over tabs.
  test('upload a build, roll back, change routing and delete a site', async ({ page }) => {
    await mockProjectRole(page, 'developer');
    await mockConfig(page, true);
    const recorded = await mockSitesApi(
      page,
      [{ id: 'dep-1', status: 'SUCCEEDED', fileCount: 3, totalBytes: 2048, spaFallback: true, createdBy: 'dev', createdAt: '2026-10-11T10:00:00Z' }],
      { id: 'site-1', name: 'shop', hostname: 'shop.example.app', url: 'https://shop.example.app', spaFallback: true, liveDeployId: 'dep-1' },
    );
    const onTab = async (name: string) => {
      if (FORCED_V2) await page.getByRole('tab', { name }).click();
    };
    await openSite(page, 'test-project', 'site-1', 'deploys', { ownList: true });
    await expect(page.getByTestId('site-url')).toHaveAttribute('href', 'https://shop.example.app');

    const archive = { name: 'dist.tgz', mimeType: 'application/gzip', buffer: Buffer.from([0x1f, 0x8b, 0x08, 0x00]) };
    await page.getByTestId('site-upload-file').setInputFiles(archive);
    await expect(page.getByTestId('site-upload-done')).toBeVisible();
    expect(recorded.uploads).toEqual([{ contentType: 'application/gzip', bytes: 4 }]);

    await expect(page.getByTestId('site-deploy-status-dep-2')).toHaveText('Live');
    await page.getByTestId('site-rollback-dep-1').click();
    if (FORCED_V2) await page.getByRole('dialog').getByRole('button', { name: 'Roll back' }).click();
    else await page.getByTestId('site-rollback-confirm-dep-1').click();
    await expect(page.getByTestId('site-deploy-status-dep-1')).toHaveText('Live');
    expect(recorded.rollbacks).toEqual(['dep-1']);

    await onTab('Settings');
    await page.getByTestId('site-spa-toggle').uncheck();
    await expect(page.getByTestId('site-spa-toggle')).not.toBeChecked();
    await expect.poll(() => recorded.patches).toEqual([{ spaFallback: false }]);

    await onTab('Settings');
    await page.getByTestId('site-delete').click();
    await expect(page.getByTestId('modal-confirm')).toBeDisabled();
    await page.getByTestId('confirm-input').fill('shop');
    await page.getByTestId('modal-confirm').click();
    await expect.poll(() => recorded.deleted).toBe(true);
    if (FORCED_V2) await expect(page).not.toHaveURL(/service=site/);
    else await expect(page.getByTestId('sites-empty')).toBeVisible();
  });

  test('make a deploy token for CI, see it once, and revoke it', async ({ page }) => {
    await mockProjectRole(page, 'developer');
    await mockConfig(page, true);
    const recorded = await mockSitesApi(page, [], {
      id: 'site-1',
      name: 'shop',
      hostname: 'shop.example.app',
      url: 'https://shop.example.app',
      spaFallback: true,
    });
    await openSite(page, 'test-project', 'site-1', 'deploys');
    await expect(page.getByTestId('site-ci-snippet')).toContainText('$EXCALIBASE_DEPLOY_TOKEN');
    await expect(page.getByTestId('site-deploy-tokens-empty')).toBeVisible();

    await page.getByTestId('site-deploy-token-name').fill('github actions');
    await page.getByTestId('site-deploy-token-expiry').selectOption('30');
    await page.getByTestId('site-deploy-token-create').click();
    await expect(page.getByTestId('site-deploy-token-issued')).toContainText(
      'excd_4f1e9a2c-shown-once',
    );
    expect(recorded.tokensMade).toEqual([{ name: 'github actions', expiresInDays: 30 }]);
    await expect(page.getByTestId('site-deploy-token-tok-1')).toContainText('excd_4f1e9a2');
    await expect(page.getByTestId('site-deploy-token-tok-1')).toContainText('Expires');
    await page.getByRole('button', { name: 'Done' }).click();
    await expect(page.getByText('excd_4f1e9a2c-shown-once')).toHaveCount(0);

    await page.getByTestId('site-deploy-token-revoke-tok-1').click();
    await page.getByTestId('modal-confirm').click();
    await expect(page.getByTestId('site-deploy-tokens-empty')).toBeVisible();
    expect(recorded.tokensRevoked).toEqual(['tok-1']);
  });

  // The server refuses a viewer every change (403); Studio offers none.
  test('a viewer sees the site, its routing and history, and no control that changes it', async ({
    page,
  }) => {
    await mockProjectRole(page, 'viewer');
    await mockConfig(page, true);
    const deploy = (id: string, createdAt: string): DeployState => ({
      id,
      status: 'SUCCEEDED',
      fileCount: 3,
      totalBytes: 2048,
      spaFallback: true,
      createdBy: 'dev',
      createdAt,
    });
    await mockSitesApi(
      page,
      [deploy('dep-2', '2026-10-12T10:00:00Z'), deploy('dep-1', '2026-10-11T10:00:00Z')],
      {
        id: 'site-1',
        name: 'shop',
        hostname: 'shop.example.app',
        url: 'https://shop.example.app',
        spaFallback: true,
        liveDeployId: 'dep-2',
      },
    );
    await page.goto('/project/test-project/sites');
    await expect(page.getByTestId('site-row-site-1')).toBeVisible();
    await expect(page.getByTestId('sites-new')).toHaveCount(0);

    await openSite(page, 'test-project', 'site-1', 'settings');
    await expect(page.getByTestId('site-spa-state')).toContainText('on');
    // The new console splits the page: routing is on Settings, the history on Deploys & access.
    await openSite(page, 'test-project', 'site-1', 'deploys');
    await expect(page.getByTestId('site-deploy-row-dep-1')).toBeVisible();
    for (const id of [
      'site-upload',
      'site-delete',
      'site-spa-toggle',
      'site-rollback-dep-1',
      'site-deploy-tokens',
    ]) {
      await expect(page.getByTestId(id)).toHaveCount(0);
    }

    await page.goto('/project/test-project/sites/new');
    await expect(page.getByTestId('site-create-not-allowed')).toBeVisible();
    await expect(page.getByTestId('site-create')).toHaveCount(0);
  });

  test('add a custom domain, see its DNS records, check it live and remove it', async ({
    page,
  }) => {
    await mockProjectRole(page, 'developer');
    await mockConfig(page, true, true);
    await mockSitesApi(page, [], {
      id: 'site-1',
      name: 'shop',
      hostname: 'shop.example.app',
      url: 'https://shop.example.app',
      spaFallback: true,
    });
    const recorded = await mockSiteDomainsApi(page);

    await openSite(page, 'test-project', 'site-1', 'deploys');
    await page.getByTestId('site-domain-input').fill('www.example.com');
    await page.getByTestId('site-domain-validation').selectOption('txt');
    await page.getByTestId('site-domain-add').click();
    await expect
      .poll(() => recorded.added)
      .toEqual([{ hostname: 'www.example.com', validation: 'txt' }]);

    const records = page.getByTestId('site-domain-records-dom-1');
    await expect(records).toContainText('cname.example.app');
    await expect(records).toContainText('_acme-challenge.www.example.com');
    await expect(page.getByTestId('site-domain-status-dom-1')).toHaveText('Waiting for DNS');

    await page.getByTestId('site-domain-check-dom-1').click();
    await expect(page.getByTestId('site-domain-status-dom-1')).toHaveText('Live');
    await expect(page.getByRole('link', { name: 'https://www.example.com' })).toBeVisible();

    await page.getByTestId('site-domain-remove-dom-1').click();
    await page.getByTestId('modal-confirm').click();
    await expect(page.getByTestId('site-domain-www.example.com')).toHaveCount(0);
    expect(recorded.removed).toEqual(['dom-1']);
  });

  test('an install without Sites hides the tab and points frontends at containers', async ({
    page,
  }) => {
    await mockConfig(page, false);
    await page.goto('/project/test-project');
    if (FORCED_V2) {
      await expectProjectPages(page, { shown: ['Apps'], hidden: ['Sites'] });
    } else {
      await expect(page.getByTestId('nav-containers')).toBeVisible();
      await expect(page.getByTestId('nav-sites')).toHaveCount(0);
    }
    await expect(page.getByTestId('sites-unavailable')).toContainText(
      "Static frontend hosting isn't available on this install; deploy your frontend as a container.",
    );

    await page.goto('/project/test-project/sites');
    await expect(page.getByTestId('sites-unavailable')).toBeVisible();
    await expect(page.getByTestId('sites-new')).toHaveCount(0);
  });
});
