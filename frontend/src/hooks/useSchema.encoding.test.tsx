import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useAddColumn, useAlterColumn, useColumns, useDropColumn, useDropTable, useUpdateTable } from './useSchemaTables';
import { useDeleteRow, useInsertRow, useRows, useUpdateRow } from './useSchemaData';
import { useIndexes } from './useSchemaObjects';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
vi.mock('sonner', () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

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

  test.each([
    ['patch', 'updating a table', () => useUpdateTable('p1'), { tableName: NAME, newName: 'x' }, `/schema/p1/tables/${SAFE}`],
    ['post', 'adding a column', () => useAddColumn('p1'), { tableName: NAME, name: 'c', type: 'text' }, `/schema/p1/tables/${SAFE}/columns`],
    ['patch', 'altering a column', () => useAlterColumn('p1'), { tableName: NAME, columnName: NAME, newName: 'x' }, `/schema/p1/tables/${SAFE}/columns/${SAFE}`],
    ['post', 'inserting a row', () => useInsertRow('p1'), { tableName: NAME, data: {} }, `/schema/p1/tables/${SAFE}/rows`],
    ['patch', 'updating a row', () => useUpdateRow('p1'), { tableName: NAME, pk: { column: 'id', value: '1' }, data: {} }, `/schema/p1/tables/${SAFE}/rows`],
    ['delete', 'deleting a row', () => useDeleteRow('p1'), { tableName: NAME, pk: { column: 'id', value: '1' } }, `/schema/p1/tables/${SAFE}/rows`],
  ] as const)('%s: %s encodes the name', async (verb, _what, hook, input, path) => {
    vi.mocked(api[verb]).mockResolvedValue({ data: {} } as never);
    const { result } = renderHook(hook as () => { mutate: (input: unknown) => void }, { wrapper: wrapper() });
    result.current.mutate(input);
    await waitFor(() => expect(api[verb]).toHaveBeenCalled());
    expect(vi.mocked(api[verb]).mock.calls[0][0]).toBe(path);
  });
});
