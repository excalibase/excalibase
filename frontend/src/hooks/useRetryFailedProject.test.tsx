import type { ReactNode } from 'react';
import { describe, expect, test, vi } from 'vitest';
import { act, renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { useRetryFailedProject } from './useProvisioning';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

describe('useRetryFailedProject', () => {
  test('the new password leaves the mutation cache once the mutation is reset', async () => {
    vi.mocked(api.post).mockResolvedValue({ status: 202, data: { projectId: 'p1', password: 'one-time-secret' } } as never);
    const client = new QueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => useRetryFailedProject('p1'), { wrapper });

    await act(async () => { result.current.mutate(); });
    await waitFor(() => expect(result.current.data?.password).toBe('one-time-secret'));
    expect(client.getMutationCache().getAll()).toHaveLength(1);

    act(() => result.current.reset());
    await waitFor(() => expect(client.getMutationCache().getAll()).toHaveLength(0));
  });
});
