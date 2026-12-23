import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  useInstances,
  useInstance,
  useCredentials,
  useProvisionDatabase,
  useDeprovisionDatabase,
  useConfigureBackup,
  useTriggerBackup,
  useListBackups,
  useRestoreFromBackup,
  useRestoreJob,
  useLogs,
} from './useProvisioning';
import { api } from '../api/client';

vi.mock('./useProjectRole', async (original) => (await import('../test/projectRole')).asOwner(original));

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

function makeWrapper() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const Wrapper: React.FC<{ children: React.ReactNode }> = ({ children }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return { client, Wrapper };
}

beforeEach(() => vi.clearAllMocks());

describe('useRestoreJob', () => {
  test('a database replaced in place refreshes everything the project shows', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { id: 'j', mode: 'in_place', status: 'COMPLETED' } } as never);
    const { client, Wrapper } = makeWrapper();
    const invalidate = vi.spyOn(client, 'invalidateQueries');
    const { result } = renderHook(() => useRestoreJob('p1', 'j'), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith());
  });

  test('a copy finishing leaves this project alone and lists the new one', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { id: 'j', mode: 'new_project', status: 'COMPLETED' } } as never);
    const { client, Wrapper } = makeWrapper();
    const invalidate = vi.spyOn(client, 'invalidateQueries');
    const { result } = renderHook(() => useRestoreJob('p1', 'j'), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['instances'] }));
    expect(invalidate).toHaveBeenCalledTimes(1);
  });
});

describe('useProvisioning hooks', () => {
  test('useInstances GETs all', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: [] } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useInstances(), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalledWith('/provision');
  });

  test('useInstance GETs by id', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: {} } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useInstance('proj-1'), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalledWith('/provision/proj-1');
  });

  test('useCredentials GETs creds', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { username: 'app' } } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useCredentials('proj-1'), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalledWith('/provision/proj-1/credentials');
  });

  test('useProvisionDatabase POSTs to /provision', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { projectId: 'proj-1' } } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useProvisionDatabase(), { wrapper: Wrapper });
    result.current.mutate({ projectName: 'p', orgId: 'o', databaseType: 'POSTGRESQL', postgresVersion: '16' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision', expect.objectContaining({ projectName: 'p' }), expect.anything());
  });

  // A build takes longer than one request may wait: Studio asks to be answered
  // once the project exists and follows its status on the project page.
  test('useProvisionDatabase asks not to wait for the build', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { projectId: 'proj-1', status: 'PROVISIONING' } } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useProvisionDatabase(), { wrapper: Wrapper });
    result.current.mutate({ projectName: 'p', orgId: 'o', databaseType: 'POSTGRESQL', postgresVersion: '16' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision', expect.anything(), { headers: { Prefer: 'respond-async' } });
    expect(result.current.data).toEqual({ projectId: 'proj-1', status: 'PROVISIONING' });
  });

  test('useDeprovisionDatabase DELETEs', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({} as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useDeprovisionDatabase(), { wrapper: Wrapper });
    result.current.mutate('proj-1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.delete).toHaveBeenCalledWith('/provision/proj-1', { headers: { Prefer: 'respond-async' } });
  });

  test('useDeprovisionDatabase sends the backups choice the window told, and only that', async () => {
    vi.mocked(api.delete).mockResolvedValue({} as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useDeprovisionDatabase(), { wrapper: Wrapper });
    result.current.mutate({ projectId: 'p1', lastDatabase: true, confirmDeleteBackups: true });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.delete).toHaveBeenLastCalledWith('/provision/p1', { headers: { Prefer: 'respond-async' }, data: { lastDatabase: true, confirmDeleteBackups: true } });
    result.current.mutate({ projectId: 'p2', confirmDeleteBackups: false });
    await waitFor(() => expect(api.delete).toHaveBeenCalledTimes(2));
    expect(api.delete).toHaveBeenLastCalledWith('/provision/p2', { headers: { Prefer: 'respond-async' }, data: { confirmDeleteBackups: false } });
  });

  test('useDeprovisionDatabase asks to delete now with the project id the person typed, and the backups go too', async () => {
    vi.mocked(api.delete).mockResolvedValue({} as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useDeprovisionDatabase(), { wrapper: Wrapper });
    result.current.mutate({ projectId: 'p3', lastDatabase: true, confirmDeleteBackups: false, deleteNow: true });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.delete).toHaveBeenLastCalledWith('/provision/p3', {
      headers: { Prefer: 'respond-async' },
      data: { lastDatabase: true, confirmDeleteBackups: true, deleteNow: true, confirm: 'p3' },
    });
    result.current.mutate({ projectId: 'p4', deleteNow: false });
    await waitFor(() => expect(api.delete).toHaveBeenCalledTimes(2));
    expect(api.delete).toHaveBeenLastCalledWith('/provision/p4', { headers: { Prefer: 'respond-async' } });
  });

  test('useConfigureBackup POSTs the schedule', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: {} } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useConfigureBackup(), { wrapper: Wrapper });
    result.current.mutate({ projectId: 'p1', config: { schedule: '0 2 * * *', retention: 7 } });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/configure', expect.any(Object));
  });

  test('useTriggerBackup POSTs', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: {} } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useTriggerBackup(), { wrapper: Wrapper });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/trigger');
  });

  test('useListBackups GETs', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { backups: [], backupEnabled: false, schedule: '', retentionDays: 0 } } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useListBackups('p1'), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalled();
  });

  test('useRestoreFromBackup POSTs', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: {} } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useRestoreFromBackup('p1'), { wrapper: Wrapper });
    result.current.mutate({ newProjectName: 'restored-p', backupId: 'backup-1' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalled();
  });

  test('useLogs GETs with lines param and answers the log text', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { logs: 'log line\n' } } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useLogs('p1', 50), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalledWith('/provision/p1/logs?lines=50');
    expect(result.current.data).toBe('log line\n');
  });

  test('useLogs sends the search term and range for the server to search stored logs', async () => {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { logs: '' } } as never);
    const { Wrapper } = makeWrapper();
    const { result } = renderHook(() => useLogs('p1', 50, { since: '7d', search: 'a&b "c"' }), { wrapper: Wrapper });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalledWith('/provision/p1/logs?lines=50&since=7d&q=a%26b+%22c%22');
  });
});
