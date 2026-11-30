import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useColumns, useDropTable, useDropColumn } from './useSchemaTables';
import { useRows } from './useSchemaData';
import { useIndexes } from './useSchemaObjects';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// A table or column name is data, not path: it must not be able to reach another route.
const NAME = 'a/../b?x#y';
const SAFE = encodeURIComponent(NAME);

function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

describe('table names in request paths', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockResolvedValue({ data: [] } as never);
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  });

  test.each([
    ['columns', () => useColumns('p1', NAME) as { isSuccess: boolean }],
    ['rows', () => useRows('p1', NAME) as { isSuccess: boolean }],
    ['indexes', () => useIndexes('p1', NAME) as { isSuccess: boolean }],
  ])('reading %s encodes the name', async (kind, hook) => {
    const { result } = renderHook(hook, { wrapper: wrapper() });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(vi.mocked(api.get).mock.calls[0][0]).toBe(`/schema/p1/tables/${SAFE}/${kind}`);
  });

  test('dropping a table encodes the name', async () => {
    const { result } = renderHook(() => useDropTable('p1'), { wrapper: wrapper() });
    result.current.mutate({ tableName: NAME } as never);
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(vi.mocked(api.delete).mock.calls[0][0]).toBe(`/schema/p1/tables/${SAFE}`);
  });

  test('dropping a column encodes the table and the column', async () => {
    const { result } = renderHook(() => useDropColumn('p1'), { wrapper: wrapper() });
    result.current.mutate({ tableName: NAME, columnName: NAME } as never);
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(vi.mocked(api.delete).mock.calls[0][0]).toBe(`/schema/p1/tables/${SAFE}/columns/${SAFE}`);
  });
});
