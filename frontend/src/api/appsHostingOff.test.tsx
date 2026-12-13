import type { ReactNode } from 'react';
import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from './client';
import { useApps } from './apps';
import { useAppHostingEnabled } from '../hooks/useDeploymentMode';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const APPS_URL = '/projects/p1/apps/';

function serve(appHosting: boolean) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'selfhosted', appHosting } } as never;
    // An install with app hosting off does not mount the route.
    if (url.startsWith('/projects/p1/apps')) {
      if (!appHosting) throw Object.assign(new Error('Request failed with status code 404'), { response: { status: 404 } });
      return { data: [{ id: 'a1', name: 'web' }] } as never;
    }
    throw new Error(`unexpected ${url}`);
  });
}

function mount() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  // Two observers of the one project's apps, as a page and its project switcher are.
  return renderHook(() => ({ first: useApps('p1'), second: useApps('p1', true), hosting: useAppHostingEnabled() }), { wrapper });
}

const appRequests = () => vi.mocked(api.get).mock.calls.filter(([url]) => String(url).startsWith('/projects/p1/apps'));

describe('useApps', () => {
  beforeEach(() => vi.clearAllMocks());

  test('with app hosting off nothing is asked, there are no apps and no error', async () => {
    serve(false);
    const { result } = mount();
    // The config has loaded: only then does an absent request mean anything.
    await waitFor(() => expect(result.current.hosting.isLoading).toBe(false));
    expect(result.current.hosting.enabled).toBe(false);
    expect(appRequests()).toHaveLength(0);
    for (const observer of [result.current.first, result.current.second]) {
      expect(observer.data).toEqual([]);
      expect(observer.isError).toBe(false);
      expect(observer.error).toBeNull();
    }
  });

  // The control of the test above: the same observers on an install that hosts apps read them.
  test('with app hosting on the apps are read', async () => {
    serve(true);
    const { result } = mount();
    await waitFor(() => expect(result.current.first.data).toEqual([{ id: 'a1', name: 'web' }]));
    expect(appRequests().length).toBeGreaterThan(0);
  });

  test('with app hosting on, a real failure is still an error', async () => {
    serve(true);
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === '/config') return { data: { deploymentMode: 'selfhosted', appHosting: true } } as never;
      throw Object.assign(new Error('boom'), { response: { status: 500 } });
    });
    const { result } = mount();
    await waitFor(() => expect(result.current.first.isError).toBe(true));
    expect(result.current.first.data).toBeUndefined();
    expect(appRequests().map(([url]) => url)).toContain(APPS_URL);
  });
});
