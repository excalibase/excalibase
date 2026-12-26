import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useOrgAccess } from './useOrgAccess';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const Wrapper: React.FC<{ children: React.ReactNode }> = ({ children }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return Wrapper;
}

describe('useOrgAccess', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says yes only to what the server answered yes to', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { actions: { 'iam:InviteMember': true, 'org:Delete': false } } } as never);
    const { result } = renderHook(() => useOrgAccess('o1'), { wrapper: wrapper() });
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(result.current.isRead).toBe(true);
    expect(api.get).toHaveBeenCalledWith('/orgs/o1/my-access');
    expect(result.current.can('iam:InviteMember')).toBe(true);
    expect(result.current.can('org:Delete')).toBe(false);
    expect(result.current.can('org:Update')).toBe(false);
  });

  test('grants nothing while loading or when the answer cannot be read', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('down'));
    const { result } = renderHook(() => useOrgAccess('o1'), { wrapper: wrapper() });
    expect(result.current.can('iam:InviteMember')).toBe(false);
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(result.current.can('iam:InviteMember')).toBe(false);
    expect(result.current.isRead).toBe(false);
  });

  test('asks nothing without an org', () => {
    const { result } = renderHook(() => useOrgAccess(undefined), { wrapper: wrapper() });
    expect(api.get).not.toHaveBeenCalled();
    expect(result.current.can('org:Update')).toBe(false);
  });
});
