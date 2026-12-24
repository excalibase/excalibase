import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ContainerDetailPage } from './ContainerDetailPage';
import { api } from '../api/client';
import type { App, Deploy, DeployStatus } from '../api/apps';

vi.mock('../hooks/useProjectRole', async (original) => (await import('../test/projectRole')).asOwner(original));

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() },
}));

const app: App = {
  id: 'app-1',
  projectId: 'proj-1',
  name: 'web',
  image: 'nginx:1.27',
  env: [
    { name: 'MODE', kind: 'literal', value: 'production-literal-value' },
    {
      name: 'DATABASE_URL',
      kind: 'reference',
      reference: { sourceKind: 'database', sourceName: 'appdb', variable: 'DATABASE_URL' },
    },
    { name: 'API_KEY', kind: 'secret', secret: { path: 'projects/proj-1/stripe', key: 'api_key' } },
  ],
  port: 8080,
  replicas: 1,
  tier: 'STANDARD',
  status: 'PROVISIONING',
  version: 3,
  createdAt: '2026-09-20T10:00:00Z',
  updatedAt: '2026-09-20T10:00:00Z',
};

const deploy = (overrides: Partial<Deploy>): Deploy => ({
  id: 'dep-1',
  appId: 'app-1',
  projectId: 'proj-1',
  revision: 1,
  image: 'nginx:1.26',
  status: 'succeeded',
  createdBy: 'user-1',
  createdAt: '2026-09-21T10:00:00Z',
  ...overrides,
});

const GI = 1024 ** 3;

const diskStatus = (current: App) => {
  const sizeBytes = Number(current.disk?.size.replace(/Gi$/, '')) * GI;
  return {
    mountPath: '/data',
    size: current.disk?.size,
    sizeBytes,
    usedBytes: GI / 2,
    planMax: '20Gi',
    planMaxBytes: 20 * GI,
    overPlan: false,
  };
};

interface Scenario {
  app?: Partial<App>;
  deploys: Deploy[];
  // Statuses the newest deploy moves through on each successive poll.
  progression?: Array<{ status: DeployStatus; failureReason?: string }>;
  // What successive reads of the app show once a pause, resume or deletion
  // was accepted; 'gone' is a deleted app. Default: the operation completes.
  afterLifecycle?: Array<Partial<App> | 'gone'>;
  // The app hostname's certificate; default: issued.
  certificate?: { hostname?: string; status: string; failureReason?: string };
  // What the server reports as switched on (EXC-554); default: everything.
  features?: Record<string, boolean>;
}

const RESPOND_ASYNC = { headers: { Prefer: 'respond-async' } };
const LATER = '2999-01-01T00:00:00Z';

function renderPage(scenario: Scenario) {
  const state = {
    app: { ...app, ...scenario.app } as App,
    gone: false,
    deploys: [...scenario.deploys],
    progression: [...(scenario.progression ?? [])],
    after: [] as Array<Partial<App> | 'gone'>,
  };
  const accept = (done: Partial<App> | 'gone') => {
    state.after = [...(scenario.afterLifecycle ?? [done])];
    return Promise.resolve({
      status: 202,
      data: { id: 'app-1', status: state.app.status, acceptedAt: new Date().toISOString() },
    } as never);
  };
  const readApp = () => {
    const next = state.after.shift();
    if (next === 'gone') state.gone = true;
    else if (next) state.app = { ...state.app, ...next };
    if (state.gone) return Promise.reject({ response: { status: 404, data: { error: 'not found' } } });
    return Promise.resolve({ data: state.app } as never);
  };
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config')
      return Promise.resolve({
        data: {
          deploymentMode: 'cloud', appHosting: true, customDomains: true,
          features: scenario.features ?? {},
        },
      } as never);
    if (url === '/projects/proj-1/apps/app-1/domains/')
      return Promise.resolve({ data: [] } as never);
    if (url === '/projects/proj-1/apps/app-1/certificate')
      return Promise.resolve({
        data: scenario.certificate ?? { hostname: 'web-1.apps.example.com', status: 'active' },
      } as never);
    if (url === '/projects/proj-1/apps/app-1') return readApp();
    if (url === '/projects/proj-1/apps/app-1/disk')
      return Promise.resolve({ data: diskStatus(state.app) } as never);
    if (url === '/projects/proj-1/apps/app-1/logs')
      return Promise.resolve({
        data: { lines: [{ pod: 'web-1', time: '2026-09-21T10:00:00Z', text: 'ready' }] },
      } as never);
    if (url.startsWith('/projects/proj-1/apps/app-1/deploys')) {
      const newest = state.deploys[0];
      const next =
        newest && ['pending', 'rolling'].includes(newest.status)
          ? state.progression.shift()
          : undefined;
      if (next) state.deploys[0] = { ...newest, ...next };
      return Promise.resolve({ data: [...state.deploys] } as never);
    }
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  vi.mocked(api.delete).mockImplementation(() => accept('gone'));
  vi.mocked(api.post).mockImplementation((url: string, body?: unknown) => {
    if (url === '/projects/proj-1/apps/app-1/disk') {
      const size = (body as { size: string }).size;
      state.app = { ...state.app, disk: { mountPath: '/data', size } };
      return Promise.resolve({ data: { id: 'app-1', disk: state.app.disk } } as never);
    }
    const lifecycle = url.match(/\/apps\/app-1\/(pause|resume)$/);
    if (lifecycle) return accept({ status: lifecycle[1] === 'pause' ? 'PAUSED' : 'ACTIVE' });
    const revision = state.deploys.length + 1;
    if (url === '/projects/proj-1/apps/app-1/deploy') {
      const created = deploy({
        id: `dep-${revision}`,
        revision,
        image: app.image,
        status: 'pending',
      });
      state.deploys = [created, ...state.deploys];
      return Promise.resolve({ data: created } as never);
    }
    const redeploy = url.match(/\/deploys\/([^/]+)\/redeploy$/);
    if (redeploy) {
      const source = state.deploys.find((d) => d.id === redeploy[1]);
      const created = deploy({
        id: `dep-${revision}`,
        revision,
        image: source?.image,
        status: 'pending',
        redeployOf: redeploy[1],
      });
      state.deploys = [created, ...state.deploys];
      return Promise.resolve({ data: created } as never);
    }
    return Promise.reject(new Error(`unexpected POST ${url}`));
  });

  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/proj-1/containers/app-1']}>
        <Routes>
          <Route
            path="/project/:projectId/containers/:appId"
            element={<ContainerDetailPage pollIntervalMs={10} />}
          />
          <Route path="/project/:projectId/containers" element={<p>containers list</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { state, user: userEvent.setup() };
}

describe('ContainerDetailPage', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
    vi.mocked(api.delete).mockReset();
  });

  test('shows the addresses the project\'s own apps reach it at', async () => {
    renderPage({ app: { internalPorts: [{ port: 6379, protocol: 'TCP' }] }, deploys: [] });
    expect(await screen.findByTestId('app-internal-address')).toHaveTextContent('http://web');
    expect(screen.getByTestId('app-internal-address')).toHaveTextContent('web:6379');
  });

  test('an internal service shows only its internal addresses', async () => {
    renderPage({ app: { internal: true, port: 0, internalPorts: [{ port: 6379, protocol: 'TCP' }] }, deploys: [] });
    expect(await screen.findByTestId('app-internal-address')).toHaveTextContent('web:6379');
    expect(screen.getByTestId('app-internal-address')).not.toHaveTextContent('http://web');
    expect(screen.getByText(/internal service/i)).toBeInTheDocument();
  });

  test('a running container that was killed for memory says so (EXC-651)', async () => {
    renderPage({
      app: { status: 'ACTIVE', restarts: { count: 3, lastReason: 'OOMKilled', lastExitCode: 137, lastAt: '2026-10-19T12:00:00Z' } },
      deploys: [deploy({})],
    });
    const note = await screen.findByTestId('container-restarts');
    expect(note).toHaveTextContent(/restarted 3 times/i);
    expect(note).toHaveTextContent(/memory/i);
  });

  test('links to the container\'s pipeline', async () => {
    renderPage({ deploys: [] });
    expect(await screen.findByTestId('pipeline-link')).toHaveAttribute(
      'href',
      '/project/proj-1/containers/app-1/pipeline',
    );
  });

  test('a changed number of copies shows what runs and that it applies at the next deploy', async () => {
    renderPage({ app: { replicas: 3, runningReplicas: 1, replicasApplyAtNextDeploy: true }, deploys: [deploy({})] });
    expect(await screen.findByText('3 (1 running now; the change applies at the next new deploy, not when you go back to an old one)')).toBeInTheDocument();
  });

  test('a stop saved but not deployed does not read as stopped', async () => {
    renderPage({ app: { replicas: 0, runningReplicas: 2, replicasApplyAtNextDeploy: true }, deploys: [deploy({})] });
    expect(await screen.findByText('0 (2 running now; the change applies at the next new deploy, not when you go back to an old one)')).toBeInTheDocument();
  });

  test('copies that match the last deploy show the number alone, or what runs when fewer do', async () => {
    renderPage({ app: { replicas: 2, runningReplicas: 1 }, deploys: [deploy({})] });
    expect(await screen.findByText('2 (1 running now)')).toBeInTheDocument();
  });

  test('shows the arguments a container is started with, as written', async () => {
    renderPage({ app: { args: ['--requirepass', '$(REDIS_PASSWORD)'] }, deploys: [] });
    expect(await screen.findByText('--requirepass $(REDIS_PASSWORD)')).toBeInTheDocument();
  });

  test('pause stops a running container and shows it paused', async () => {
    const { user } = renderPage({ app: { status: 'ACTIVE' }, deploys: [deploy({})] });
    await user.click(await screen.findByTestId('pause-button'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/proj-1/apps/app-1/pause', undefined, RESPOND_ASYNC),
    );
    await waitFor(() => expect(screen.getByTestId('container-status')).toHaveTextContent('Paused'));
    expect(screen.queryByTestId('pause-button')).not.toBeInTheDocument();
    expect(screen.getByTestId('resume-button')).toBeInTheDocument();
  });

  test('resume starts a paused container again', async () => {
    const { user } = renderPage({ app: { status: 'PAUSED' }, deploys: [deploy({})] });
    await user.click(await screen.findByTestId('resume-button'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/proj-1/apps/app-1/resume', undefined, RESPOND_ASYNC),
    );
    await waitFor(() =>
      expect(screen.getByTestId('container-status')).toHaveTextContent('Running'),
    );
  });

  test('a container that never ran offers neither pause nor resume', async () => {
    renderPage({ deploys: [] });
    expect(await screen.findByTestId('delete-button')).toBeInTheDocument();
    expect(screen.queryByTestId('pause-button')).not.toBeInTheDocument();
    expect(screen.queryByTestId('resume-button')).not.toBeInTheDocument();
  });

  test('delete asks for confirmation, then removes the container and goes back to the list', async () => {
    const { user } = renderPage({ app: { status: 'ACTIVE' }, deploys: [deploy({})] });
    await user.click(await screen.findByTestId('delete-button'));
    expect(api.delete).not.toHaveBeenCalled();
    expect(screen.getByTestId('delete-confirm-text')).toHaveTextContent(/stops the container/i);

    await user.click(screen.getByTestId('delete-cancel'));
    expect(screen.queryByTestId('delete-confirm-text')).not.toBeInTheDocument();

    await user.click(screen.getByTestId('delete-button'));
    await user.click(screen.getByTestId('delete-confirm'));
    await waitFor(() =>
      expect(api.delete).toHaveBeenCalledWith('/projects/proj-1/apps/app-1', RESPOND_ASYNC),
    );
    expect(await screen.findByText('containers list')).toBeInTheDocument();
  });

  // EXC-523: a pause, resume or deletion may wait minutes for the app's lease,
  // so Studio does not hold the request open: it follows the app instead.
  test('a pause in progress says so until the container is paused', async () => {
    const { user } = renderPage({
      app: { status: 'ACTIVE' },
      deploys: [deploy({})],
      afterLifecycle: [{}, { status: 'PAUSING' }, { status: 'PAUSING' }, { status: 'PAUSED' }],
    });
    await user.click(await screen.findByTestId('pause-button'));
    expect(await screen.findByTestId('lifecycle-pending')).toHaveTextContent(/pausing/i);
    await waitFor(() => expect(screen.getByTestId('container-status')).toHaveTextContent('Paused'));
    await waitFor(() => expect(screen.queryByTestId('lifecycle-pending')).not.toBeInTheDocument());
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('a pause that did not happen names why', async () => {
    const { user } = renderPage({
      app: { status: 'ACTIVE' },
      deploys: [deploy({})],
      afterLifecycle: [
        {},
        {
          lifecycleFailure: {
            operation: 'pause',
            reason: 'another operation on this project is running; retry when it finishes',
            at: LATER,
          },
        },
      ],
    });
    await user.click(await screen.findByTestId('pause-button'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/another operation on this project is running/);
    expect(screen.queryByTestId('lifecycle-pending')).not.toBeInTheDocument();
    expect(screen.getByTestId('pause-button')).toBeEnabled();
  });

  test('a failure recorded before the request is not taken for its outcome', async () => {
    const { user } = renderPage({
      app: {
        status: 'PAUSED',
        lifecycleFailure: { operation: 'resume', reason: 'old failure', at: '2020-01-01T00:00:00Z' },
      },
      deploys: [deploy({})],
      afterLifecycle: [{}, { status: 'RESUMING' }, { status: 'ACTIVE', lifecycleFailure: undefined }],
    });
    await user.click(await screen.findByTestId('resume-button'));
    await waitFor(() => expect(screen.getByTestId('container-status')).toHaveTextContent('Running'));
    expect(screen.queryByText(/old failure/)).not.toBeInTheDocument();
  });

  test('a deletion that did not finish stays on the page and names why', async () => {
    const { user } = renderPage({
      app: { status: 'ACTIVE' },
      deploys: [deploy({})],
      afterLifecycle: [
        { status: 'DELETING' },
        {
          status: 'DELETING',
          lifecycleFailure: { operation: 'deletion', reason: "the app's workload is still running", at: LATER },
        },
      ],
    });
    await user.click(await screen.findByTestId('delete-button'));
    await user.click(screen.getByTestId('delete-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/workload is still running/);
    expect(screen.queryByText('containers list')).not.toBeInTheDocument();
  });

  test('a refused lifecycle action says why', async () => {
    const { user } = renderPage({ app: { status: 'ACTIVE' }, deploys: [deploy({})] });
    vi.mocked(api.post).mockRejectedValueOnce({
      response: { data: { error: 'the app is being paused, resumed or deleted' } },
    });
    await user.click(await screen.findByTestId('pause-button'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/being paused, resumed or deleted/);
  });

  test('deploy shows the rollout moving from queued to rolling out to live', async () => {
    const { user } = renderPage({
      deploys: [],
      progression: [
        { status: 'pending' },
        { status: 'rolling' },
        { status: 'rolling' },
        { status: 'succeeded' },
      ],
    });
    await user.click(await screen.findByTestId('deploy-button'));
    const status = await screen.findByTestId('current-deploy-status');
    await waitFor(() => expect(status).toHaveTextContent('Rolling out'));
    await waitFor(() => expect(status).toHaveTextContent('Live'));
    expect(api.post).toHaveBeenCalledWith('/projects/proj-1/apps/app-1/deploy');
  });

  test('a failed deploy says why in plain words', async () => {
    const { user } = renderPage({
      deploys: [],
      progression: [
        { status: 'pending' },
        {
          status: 'failed',
          failureReason: 'app rollout: web ImagePullBackOff: Back-off pulling image "nginx:9.9"',
        },
      ],
    });
    await user.click(await screen.findByTestId('deploy-button'));
    await waitFor(() =>
      expect(screen.getByTestId('current-deploy-status')).toHaveTextContent('Failed'),
    );
    expect(screen.getByTestId('current-deploy-reason')).toHaveTextContent(
      /image could not be pulled/i,
    );
  });

  test('lists deployments newest first with revision, image and status', async () => {
    renderPage({
      deploys: [
        deploy({ id: 'dep-1', revision: 1 }),
        deploy({ id: 'dep-2', revision: 2, image: 'nginx:1.27', status: 'failed' }),
      ],
    });
    const rows = await screen.findAllByTestId(/^deploy-row-/);
    expect(rows[0]).toHaveTextContent('#2');
    expect(rows[0]).toHaveTextContent('nginx:1.27');
    expect(rows[0]).toHaveTextContent('Failed');
    expect(rows[1]).toHaveTextContent('#1');
    expect(rows[1]).toHaveTextContent('nginx:1.26');
  });

  test('redeploy asks for confirmation on the page, then rolls the older deploy out again', async () => {
    const { user } = renderPage({
      deploys: [
        deploy({ id: 'dep-2', revision: 2, image: 'nginx:1.27' }),
        deploy({ id: 'dep-1', revision: 1 }),
      ],
    });
    expect(await screen.findByTestId('deploy-row-dep-2')).toBeInTheDocument();
    expect(screen.queryByTestId('redeploy-dep-2')).not.toBeInTheDocument();

    await user.click(screen.getByTestId('redeploy-dep-1'));
    const row = screen.getByTestId('deploy-row-dep-1');
    expect(within(row).getByText(/roll back to revision 1/i)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();

    await user.click(within(row).getByTestId('redeploy-cancel-dep-1'));
    expect(within(row).queryByText(/roll back to revision 1/i)).not.toBeInTheDocument();

    await user.click(screen.getByTestId('redeploy-dep-1'));
    await user.click(screen.getByTestId('redeploy-confirm-dep-1'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/proj-1/apps/app-1/deploys/dep-1/redeploy'),
    );
    expect(await screen.findByTestId('deploy-row-dep-3')).toHaveTextContent('nginx:1.26');
  });

  test("shows the container's live output", async () => {
    renderPage({ deploys: [] });
    expect(await screen.findByText('ready')).toBeInTheDocument();
    expect(screen.getByTestId('app-logs')).toHaveTextContent('web-1');
  });

  test("the app's URL carries its certificate's state", async () => {
    const url = 'https://web-1.apps.example.com';
    renderPage({ deploys: [], app: { url }, certificate: { status: 'issuing' } });
    expect(await screen.findByTestId('host-certificate')).toHaveTextContent('Issuing certificate');
  });

  test('until its certificate is issued the address is not a link (it would show a certificate error)', async () => {
    const url = 'https://web-1.apps.example.com';
    renderPage({ deploys: [], app: { url }, certificate: { status: 'issuing' } });
    expect(await screen.findByTestId('address-issuing')).toHaveTextContent('Certificate being issued');
    expect(screen.queryByRole('link', { name: url })).not.toBeInTheDocument();
  });

  test('once the certificate is issued the address is a link', async () => {
    const url = 'https://web-1.apps.example.com';
    renderPage({ deploys: [], app: { url }, certificate: { status: 'active' } });
    expect(await screen.findByRole('link', { name: url })).toHaveAttribute('href', url);
    expect(screen.queryByTestId('address-issuing')).not.toBeInTheDocument();
  });

  test('a failed certificate keeps the link and says why', async () => {
    const url = 'https://web-1.apps.example.com';
    renderPage({ deploys: [], app: { url }, certificate: { status: 'issue_failed', failureReason: 'x' } });
    expect(await screen.findByRole('link', { name: url })).toBeInTheDocument();
    expect(screen.queryByTestId('address-issuing')).not.toBeInTheDocument();
  });

  test('while the certificate is being issued it says what a browser does meanwhile (EXC-1035 U21)', async () => {
    renderPage({ deploys: [], app: { url: 'https://web-1.apps.example.com' }, certificate: { status: 'issuing' } });
    expect(await screen.findByTestId('host-certificate-wait')).toHaveTextContent(
      'This address is not ready for HTTPS yet: its certificate is being issued, and this page updates when it is.',
    );
  });

  test('a certificate that failed says why', async () => {
    renderPage({
      deploys: [],
      app: { url: 'https://web-1.apps.example.com' },
      certificate: { status: 'issue_failed', failureReason: 'acme: rate limited' },
    });
    expect(await screen.findByTestId('host-certificate')).toHaveTextContent('Certificate failed');
    expect(screen.getByText('acme: rate limited')).toBeInTheDocument();
  });

  test('custom domains are offered when the server has an issuer', async () => {
    renderPage({ deploys: [] });
    expect(await screen.findByTestId('app-domains')).toBeInTheDocument();
  });

  // EXC-761: a plain value is not a secret, so it is shown, never masked as one;
  // a secret's location is never shown.
  test('plain values are shown as plain, secrets and their location stay hidden', async () => {
    renderPage({ deploys: [] });
    expect(await screen.findByTestId('env-view-MODE')).toHaveTextContent('production-literal-value');
    expect(screen.queryByText(/stripe/)).not.toBeInTheDocument();
    expect(screen.getByTestId('env-view-DATABASE_URL')).toHaveTextContent(/database appdb/i);
    expect(screen.getByTestId('env-view-API_KEY')).toHaveTextContent(/secret/i);
  });

  test('a container with a disk shows it and warns that a redeploy is briefly unavailable', async () => {
    renderPage({
      app: { status: 'ACTIVE', disk: { mountPath: '/data', size: '5Gi' } },
      deploys: [deploy({})],
    });
    const disk = await screen.findByTestId('app-disk');
    expect(disk).toHaveTextContent('/data');
    expect(disk).toHaveTextContent('5Gi');
    expect(await screen.findByTestId('disk-usage')).toHaveTextContent('512Mi used of 5Gi');
    expect(disk).toHaveTextContent(/briefly unavailable/i);
  });

  test('a container without a disk shows no disk card', async () => {
    renderPage({ app: { status: 'ACTIVE' }, deploys: [deploy({})] });
    await screen.findByTestId('delete-button');
    expect(screen.queryByTestId('app-disk')).not.toBeInTheDocument();
  });

  test('grows the disk and shows the new size', async () => {
    const { user } = renderPage({
      app: { status: 'ACTIVE', disk: { mountPath: '/data', size: '5Gi' } },
      deploys: [deploy({})],
    });
    const size = await screen.findByTestId('disk-resize-size');
    await user.clear(size);
    await user.type(size, '8');
    await user.click(screen.getByTestId('disk-resize'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/proj-1/apps/app-1/disk', { size: '8Gi' }),
    );
    await waitFor(() => expect(screen.getByTestId('disk-usage')).toHaveTextContent('of 8Gi'));
  });

  test('a container stopped because its disk holds more than the plan allows says why', async () => {
    const reason =
      "the app's disk holds more than the plan allows: it holds 1200Mi and the plan allows 1Gi; the app was stopped. Free space on the disk or move the organization to a larger plan, then deploy again";
    renderPage({
      app: { status: 'PAUSED', disk: { mountPath: '/data', size: '5Gi' } },
      deploys: [deploy({ status: 'failed', failureReason: reason })],
    });
    const banner = await screen.findByTestId('disk-stopped-banner');
    expect(banner).toHaveTextContent(reason);
    expect(banner).toHaveTextContent(/stopped/i);
  });

  test('an ordinary failed deploy of a paused container shows no disk banner', async () => {
    renderPage({
      app: { status: 'PAUSED' },
      deploys: [deploy({ status: 'failed', failureReason: 'app rollout: web CrashLoopBackOff' })],
    });
    await screen.findByTestId('current-deploy-reason');
    expect(screen.queryByTestId('disk-stopped-banner')).not.toBeInTheDocument();
  });

  test('deleting a container with a disk asks for its name and erases the disk', async () => {
    const { user } = renderPage({
      app: { status: 'ACTIVE', disk: { mountPath: '/data', size: '5Gi' } },
      deploys: [deploy({})],
    });
    await user.click(await screen.findByTestId('delete-button'));
    expect(screen.getByTestId('delete-confirm-text')).toHaveTextContent(/disk/i);
    expect(screen.getByTestId('delete-confirm')).toBeDisabled();
    await user.type(screen.getByTestId('delete-confirm-name'), 'web');
    await user.click(screen.getByTestId('delete-confirm'));
    await waitFor(() =>
      expect(api.delete).toHaveBeenCalledWith('/projects/proj-1/apps/app-1', {
        data: { confirmDeleteDisk: true },
        ...RESPOND_ASYNC,
      }),
    );
  });

  test('the app is read again when its deploy finishes, so its actions follow', async () => {
    renderPage({ deploys: [deploy({ status: 'rolling' })], progression: [{ status: 'rolling' }, { status: 'succeeded' }] });
    const reads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects/proj-1/apps/app-1').length;
    // Once to open the page, once for the deploy that moves, once for its end.
    await waitFor(() => expect(reads()).toBeGreaterThanOrEqual(3));
  });
});
