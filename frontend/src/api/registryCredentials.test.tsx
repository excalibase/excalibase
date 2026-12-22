import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import { api } from './client';
import { useRemoveRegistryCredential, useSetRegistryCredential } from './registryCredentials';

vi.mock('./client', () => ({ api: { get: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const wrapper = ({ children }: { children: ReactNode }) => (
  <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider>
);
const SECRET = ['pw', 'x'].join('-');

describe('registry credential paths', () => {
  beforeEach(() => vi.clearAllMocks());

  test('a registry with a port is saved with a literal colon, not %3A', async () => {
    vi.mocked(api.put).mockResolvedValue({} as never);
    const { result } = renderHook(() => useSetRegistryCredential('proj1'), { wrapper });
    result.current.mutate({ registry: 'my.registry.example:5000', username: 'u', password: SECRET });
    await waitFor(() => expect(api.put).toHaveBeenCalled());
    expect(api.put).toHaveBeenCalledWith('/projects/proj1/registry-credentials/my.registry.example:5000', { username: 'u', password: SECRET });
  });

  test('removing it uses the same literal colon', async () => {
    vi.mocked(api.delete).mockResolvedValue({} as never);
    const { result } = renderHook(() => useRemoveRegistryCredential('proj1'), { wrapper });
    result.current.mutate('my.registry.example:5000');
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(api.delete).toHaveBeenCalledWith('/projects/proj1/registry-credentials/my.registry.example:5000');
  });
});
