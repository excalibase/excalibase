import { describe, test, expect, vi, beforeEach } from 'vitest';
import { renderHook, waitFor, act } from '@testing-library/react';
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { api } from '../api/client';
import { useProjectContainers } from '../api/projectContainers';
import { useCancelDeletion, useDeprovisionDatabase, useProvisionDatabase } from './useProvisioning';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const reads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects').length;

// The plan count reads the project list, so it must not stay a minute behind what the person just did.
describe('the project list after a change', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockResolvedValue({ data: [] } as never);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    vi.mocked(api.delete).mockResolvedValue({ status: 204, data: {} } as never);
  });

  test.each([
    ['creating', useProvisionDatabase, { projectName: 'a', orgId: 'o' }],
    ['deleting', () => useDeprovisionDatabase(0), { projectId: 'p1' }],
    ['cancelling a deletion', useCancelDeletion, 'p1'],
  ])('is read again after %s', async (_, useChange, input) => {
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000, retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => ({ list: useProjectContainers(), change: useChange() }), { wrapper });
    await waitFor(() => expect(result.current.list.loaded).toBe(true));
    expect(reads()).toBe(1);

    await act(async () => { await result.current.change.mutateAsync(input as never); });

    await waitFor(() => expect(reads()).toBe(2));
  });
});

// EXC-1305: cards refused while the project was leaving must not keep their refusal after a cancel.
describe('after a deletion is cancelled', () => {
  beforeEach(() => vi.clearAllMocks());

  test('a read that was refused is read again', async () => {
    const card = vi.fn().mockRejectedValueOnce(new Error('project is scheduled for deletion')).mockResolvedValue('ok');
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    const client = new QueryClient({ defaultOptions: { queries: { staleTime: 60_000, retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => ({ card: useQuery({ queryKey: ['some-card', 'p1'], queryFn: card }), cancel: useCancelDeletion() }), { wrapper });
    await waitFor(() => expect(result.current.card.isError).toBe(true));

    await act(async () => { await result.current.cancel.mutateAsync('p1'); });

    await waitFor(() => expect(result.current.card.data).toBe('ok'));
    expect(result.current.card.error).toBeNull();
  });
});
