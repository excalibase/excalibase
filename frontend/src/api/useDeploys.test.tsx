import { describe, test, expect, vi, beforeEach } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { api } from './client';
import { useDeploys } from './apps';

vi.mock('./client', () => ({ api: { get: vi.fn() } }));

const reads = (status: string) => {
  vi.mocked(api.get).mockResolvedValue({ data: [{ id: 'd1', status }] } as never);
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return renderHook(() => useDeploys('p1', 'a1', 10), { wrapper });
};

describe('useDeploys', () => {
  beforeEach(() => vi.clearAllMocks());

  test('keeps reading while a canary runs, which ends by itself', async () => {
    reads('canary');
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.length).toBeGreaterThan(2));
  });

  test('stops once the newest deploy has ended', async () => {
    const { result } = reads('succeeded');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 60));
    expect(api.get).toHaveBeenCalledTimes(1);
  });
});
