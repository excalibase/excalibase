import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MIGRATION_POST_TIMEOUT_MS, nextMigrationVersion, useApplyMigration, useMigrations, type MigrationRecord } from './useMigrations';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
// The role check makes reads of its own; here only the history's reads are counted.
const gate = vi.hoisted(() => ({ ask: true }));
vi.mock('./useProjectGate', () => ({ useProjectRead: () => ({ ask: gate.ask, blocked: !gate.ask }) }));

const record = (version: string, status: MigrationRecord['status']): MigrationRecord =>
  ({ id: `m-${version}`, projectId: 'p1', version, name: version, sql: 'x', status, executionTimeMs: 0, checksum: 'c' });

function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

beforeEach(() => {
  vi.resetAllMocks();
  gate.ask = true;
});

describe('nextMigrationVersion', () => {
  test('never proposes a version that is still RUNNING', () => {
    expect(nextMigrationVersion([record('V1', 'APPLIED'), record('V2', 'RUNNING')])).toBe('V3');
  });

  test('a failed attempt still holds no version', () => {
    expect(nextMigrationVersion([record('V1', 'APPLIED'), record('V2', 'FAILED')])).toBe('V2');
  });
});

describe('useMigrations polling', () => {
  test('reads again while a migration is RUNNING and stops once it has ended', async () => {
    vi.mocked(api.get)
      .mockResolvedValueOnce({ data: [record('V1', 'RUNNING')] } as never)
      .mockResolvedValueOnce({ data: [record('V1', 'RUNNING')] } as never)
      .mockResolvedValue({ data: [record('V1', 'APPLIED')] } as never);
    const { result } = renderHook(() => useMigrations('p1', 20), { wrapper: wrapper() });
    await waitFor(() => expect(result.current.data?.[0].status).toBe('APPLIED'));
    const reads = vi.mocked(api.get).mock.calls.length;
    expect(reads).toBe(3);
    await new Promise((resolve) => setTimeout(resolve, 120));
    expect(vi.mocked(api.get).mock.calls.length).toBe(reads);
  });

  test('a history with nothing running is read once', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: [record('V1', 'APPLIED')] } as never);
    const { result } = renderHook(() => useMigrations('p1', 20), { wrapper: wrapper() });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    await new Promise((resolve) => setTimeout(resolve, 120));
    expect(api.get).toHaveBeenCalledTimes(1);
  });

  test('a role that may not read the history never asks for it', async () => {
    gate.ask = false;
    renderHook(() => useMigrations('p1', 20), { wrapper: wrapper() });
    await new Promise((resolve) => setTimeout(resolve, 80));
    expect(api.get).not.toHaveBeenCalled();
  });
});

describe('useApplyMigration', () => {
  test('waits longer than the default for the answer of this one call', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: record('V1', 'RUNNING') } as never);
    const { result } = renderHook(() => useApplyMigration('p1'), { wrapper: wrapper() });
    result.current.mutate({ version: 'V1', name: 'n', sql: 'select 1' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/migrations', expect.any(Object), { timeout: MIGRATION_POST_TIMEOUT_MS });
    expect(MIGRATION_POST_TIMEOUT_MS).toBeGreaterThan(30000);
  });
});
