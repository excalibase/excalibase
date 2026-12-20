import { describe, test, expect, vi, beforeEach } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { useProjectServices } from './useProjectServices';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const BUCKETS = '/projects/p1/storage/buckets';

function services(config: Record<string, unknown>) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', ...config } });
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', status: 'ACTIVE' } });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
  return renderHook(() => useProjectServices('p1'), { wrapper }).result;
}
const urls = () => vi.mocked(api.get).mock.calls.map(([url]) => url);

describe('file storage on a project page', () => {
  beforeEach(() => vi.clearAllMocks());

  test('an install that says it has none is never asked for buckets', async () => {
    const result = services({ storage: false });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(urls()).not.toContain(BUCKETS);
    expect(result.current.storageOffered).toBe(false);
  });

  test('an install that has it, or an older server that does not say, is asked', async () => {
    const result = services({});
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(urls()).toContain(BUCKETS);
    expect(result.current.storageOffered).toBe(true);
  });
});
