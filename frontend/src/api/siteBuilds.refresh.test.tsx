import { describe, test, expect, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { useSiteBuilds } from './siteBuilds';
import { api } from './client';

vi.mock('./client', () => ({ api: { get: vi.fn() } }));

const builds = (status: string) => ({ data: [{ id: 'b1', status }] }) as never;

// A build that ends changes what the site serves, its deploys and its previews:
// those must be read again, or the panel keeps saying nothing is live.
describe('site builds', () => {
  test('the site, its deploys and its previews are read again when a build ends', async () => {
    vi.mocked(api.get).mockResolvedValue(builds('RUNNING'));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const invalidate = vi.spyOn(client, 'invalidateQueries');
    const wrapper = ({ children }: { readonly children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => useSiteBuilds('p1', 's1'), { wrapper });
    await waitFor(() => expect(result.current.data).toBeDefined());
    expect(invalidate).not.toHaveBeenCalled();

    vi.mocked(api.get).mockResolvedValue(builds('SUCCEEDED'));
    await result.current.refetch();

    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['sites', 'p1'] }));
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['site-previews', 'p1', 's1'] });
  });
});
