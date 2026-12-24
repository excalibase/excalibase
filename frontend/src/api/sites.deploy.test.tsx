import { describe, test, expect, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { api } from './client';
import { useDeploySite } from './sites';

vi.mock('./client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

describe('what a site upload makes stale (EXC-1252)', () => {
  test('the list of sites is read again, so the site card follows', async () => {
    const client = new QueryClient();
    client.setQueryData(['sites', 'p1'], [{ id: 'web' }]);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    const wrapper = ({ children }: { readonly children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => useDeploySite('p1', 'web'), { wrapper });
    await result.current.mutateAsync(new Blob(['x']));
    await waitFor(() => expect(client.getQueryState(['sites', 'p1'])?.isInvalidated).toBe(true));
  });
});
