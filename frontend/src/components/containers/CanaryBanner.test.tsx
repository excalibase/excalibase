import { describe, test, expect, vi, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DeployReportPanel } from './DeployReportPanel';
import { api } from '../../api/client';
import type { Deploy } from '../../api/apps';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const role = vi.hoisted(() => ({ canDevelop: true }));
vi.mock('../../hooks/useProjectRole', () => ({
  useProjectRole: () => ({
    role: 'developer',
    canDevelop: role.canDevelop,
    canAdmin: false,
    isLoading: false,
    failed: false,
  }),
}));

const FUTURE = '2099-01-01T10:30:00Z';

function canaryDeploy(status: Deploy['status'] = 'canary'): Deploy {
  return {
    id: 'd3',
    appId: 'a1',
    projectId: 'p1',
    revision: 7,
    image: 'ghcr.io/acme/web:4',
    status,
    createdBy: 'dev',
    createdAt: '2026-12-08T10:00:00Z',
    spec: {
      report: {
        strategy: {
          kind: 'canary',
          phase: 'canary',
          canaryPercent: 25,
          canaryCopies: 1,
          canaryUntil: FUTURE,
        },
      },
    },
  };
}

// The page shows the app at version 9 (seeded in mount); a read now answers 10: a change made after the user saw it.
function config(on: boolean, more: Record<string, boolean> = {}) {
  vi.mocked(api.get).mockImplementation((url: string) =>
    url === '/config'
      ? Promise.resolve({
          data: {
            deploymentMode: 'cloud',
            appHosting: true,
            features: { app_blue_green: true, app_canary: on, ...more },
          },
        } as never)
      : url === '/projects/p1/apps/a1'
        ? Promise.resolve({ data: { id: 'a1', version: 10 } } as never)
        : Promise.reject(new Error(`unexpected GET ${url}`)),
  );
}

function mount(deploy: Deploy) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity }, mutations: { retry: false } },
  });
  client.setQueryData(['apps', 'p1', 'a1'], { id: 'a1', version: 9 });
  render(
    <QueryClientProvider client={client}>
      <DeployReportPanel deploy={deploy} />
    </QueryClientProvider>,
  );
  return client;
}

describe('CanaryBanner (EXC-919)', () => {
  beforeEach(() => {
    cleanup();
    vi.clearAllMocks();
    role.canDevelop = true;
  });

  test('a running canary shows its share and when it ends', async () => {
    config(true);
    mount(canaryDeploy());
    const banner = await screen.findByTestId('canary-banner');
    expect(banner).toHaveTextContent(/25%/);
    expect(banner).toHaveTextContent(/aborted by itself/i);
  });

  test('promote asks first, then sends the version the page showed, not one read at the click', async () => {
    config(true);
    vi.mocked(api.post).mockResolvedValue({ data: { ...canaryDeploy('succeeded') } } as never);
    mount(canaryDeploy());
    fireEvent.click(await screen.findByTestId('canary-promote-ask'));
    expect(api.post).not.toHaveBeenCalled();
    fireEvent.click(screen.getByTestId('canary-promote-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/a1/deploys/d3/promote', undefined, {
        headers: { 'If-Match': '9' },
      }),
    );
  });

  test('a promote under way says so, offers no second one and can still be aborted', async () => {
    config(true);
    const deploy = canaryDeploy();
    deploy.spec!.report!.strategy!.phase = 'promoting';
    const client = mount(deploy);
    expect(await screen.findByTestId('canary-banner')).toHaveTextContent(/being promoted/i);
    expect(screen.getByTestId('canary-banner')).not.toHaveTextContent(/aborted by itself/i);
    // An absent Promote must not be just one whose config has not loaded.
    await waitFor(() => {
      expect(api.get).toHaveBeenCalledWith('/config');
      expect(client.isFetching()).toBe(0);
    });
    expect(screen.getByTestId('canary-abort')).toBeEnabled();
    expect(screen.queryByTestId('canary-promote-ask')).toBeNull();
  });

  test('a promote that did not finish says why and can be asked again', async () => {
    config(true);
    const deploy = canaryDeploy();
    deploy.spec!.report!.strategy!.promoteError = 'the copies did not all get ready';
    mount(deploy);
    expect(await screen.findByTestId('canary-promote-ask')).toBeInTheDocument();
    expect(screen.getByTestId('canary-promote-failed')).toHaveTextContent(/did not all get ready/);
  });

  test('a promoted canary whose route was not written says so', () => {
    config(true);
    const deploy = canaryDeploy('succeeded');
    deploy.spec = {
      report: { strategy: { kind: 'canary', phase: 'standby', promoteError: 'deploy again to write it' } },
    };
    mount(deploy);
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/deploy again to write it/);
  });

  test.each([
    ['a metered install that bills them', { creditburn: true, app_surge_billing: true }, true],
    ['an install that is not metered', { app_surge_billing: true }, false],
  ])('says its copies are billed on %s: %s', async (_, more, billed) => {
    config(true, more);
    mount(canaryDeploy());
    await screen.findByTestId('canary-promote-ask'); // the config has loaded
    const banner = screen.getByTestId('canary-banner');
    if (billed) expect(banner).toHaveTextContent(/billed to your credit/i);
    else expect(banner).not.toHaveTextContent(/billed/i);
  });

  test('abort works even after the install switched canary off', async () => {
    config(false);
    vi.mocked(api.post).mockResolvedValue({ data: { ...canaryDeploy('aborted') } } as never);
    mount(canaryDeploy());
    fireEvent.click(await screen.findByTestId('canary-abort'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/a1/deploys/d3/abort'),
    );
    expect(screen.queryByTestId('canary-promote-ask')).toBeNull();
  });

  test('a viewer sees the banner with no buttons', async () => {
    config(true);
    role.canDevelop = false;
    mount(canaryDeploy());
    await screen.findByTestId('canary-banner');
    expect(screen.queryByTestId('canary-abort')).toBeNull();
    expect(screen.queryByTestId('canary-promote-ask')).toBeNull();
  });

  test('an aborted canary says why and that the previous version kept serving', () => {
    config(true);
    const deploy = canaryDeploy('aborted');
    deploy.spec = {
      report: { strategy: { kind: 'canary', phase: 'aborted', abortReason: 'hold-ended' } },
    };
    mount(deploy);
    expect(screen.queryByTestId('canary-banner')).toBeNull();
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/hold ended/i);
  });
});
