import { describe, test, expect, vi, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DeployReportPanel } from './DeployReportPanel';
import { api } from '../../api/client';
import type { Deploy } from '../../api/apps';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const role = vi.hoisted(() => ({ canDevelop: true }));
vi.mock('../../hooks/useProjectRole', () => ({
  useProjectRole: () => ({ role: 'developer', canDevelop: role.canDevelop, canAdmin: false, isLoading: false, failed: false }),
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
    spec: { report: { strategy: { kind: 'canary', phase: 'canary', canaryPercent: 25, canaryCopies: 1, canaryUntil: FUTURE } } },
  };
}

function config(on: boolean) {
  vi.mocked(api.get).mockImplementation((url: string) =>
    url === '/config'
      ? Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { app_blue_green: true, app_canary: on } } } as never)
      : url === '/projects/p1/apps/a1'
        ? Promise.resolve({ data: { id: 'a1', version: 9 } } as never)
        : Promise.reject(new Error(`unexpected GET ${url}`)),
  );
}

function mount(deploy: Deploy) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <DeployReportPanel deploy={deploy} />
    </QueryClientProvider>,
  );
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

  test('promote asks first, then sends the version read now', async () => {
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

  test('abort works even after the install switched canary off', async () => {
    config(false);
    vi.mocked(api.post).mockResolvedValue({ data: { ...canaryDeploy('aborted') } } as never);
    mount(canaryDeploy());
    fireEvent.click(await screen.findByTestId('canary-abort'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/a1/deploys/d3/abort'));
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
    deploy.spec = { report: { strategy: { kind: 'canary', phase: 'aborted', abortReason: 'hold-ended' } } };
    mount(deploy);
    expect(screen.queryByTestId('canary-banner')).toBeNull();
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/hold ended/i);
  });
});
