import { describe, test, expect, beforeEach, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useDeprovisionDatabase, usePauseProject, useResumeProject } from './useProvisioning';
import { useAdminProjectsPage, useForceDropProject } from './useAdmin';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

const RESPOND_ASYNC = { headers: { Prefer: 'respond-async' } };

function wrapper() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const Wrapper: React.FC<{ children: React.ReactNode }> = ({ children }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return Wrapper;
}

// Successive reads of the project after the operation was accepted.
function projectReads(...reads: Array<Record<string, unknown>>) {
  for (const read of reads) {
    vi.mocked(api.get).mockResolvedValueOnce({ data: { projectId: 'p1', ...read } } as never);
  }
}

beforeEach(() => vi.clearAllMocks());

// EXC-473: a pause takes a backup first, a resume waits for the database and a
// deletion stops the project before its grace period: minutes, longer than one
// request may take. Studio asks the server not to wait and follows the project.
describe('project lifecycle follows the project', () => {
  test('a pause is followed until the project is paused', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PAUSING' } } as never);
    projectReads({ status: 'PAUSING' }, { status: 'PAUSED' });
    const { result } = renderHook(() => usePauseProject(1), { wrapper: wrapper() });
    result.current.mutate({ projectId: 'p1' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/pause', { reason: 'manual' }, RESPOND_ASYNC);
    expect(api.get).toHaveBeenCalledWith('/provision/p1');
    expect(result.current.data?.status).toBe('PAUSED');
  });

  // EXC-1561: the list names the latest time a paused database can be restored to, so an older answer is asked again.
  test('a finished pause asks for the backup list again', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ status: 200, data: { projectId: 'p1', status: 'PAUSED' } } as never);
    const client = new QueryClient();
    client.setQueryData(['backups', 'p1'], { backups: [] });
    const Wrapper = ({ children }: { children: React.ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result } = renderHook(() => usePauseProject(1), { wrapper: Wrapper });
    result.current.mutate({ projectId: 'p1' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(client.getQueryState(['backups', 'p1'])?.isInvalidated).toBe(true);
  });

  test('a pause the server could not complete fails with its reason', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PAUSING' } } as never);
    projectReads({
      status: 'ACTIVE',
      failureReason: 'pause cancelled: the pre-pause backup did not complete; the project is still running',
    });
    const { result } = renderHook(() => usePauseProject(1), { wrapper: wrapper() });
    result.current.mutate({ projectId: 'p1' });
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect((result.current.error as Error).message).toMatch(/pre-pause backup did not complete/);
  });

  test('a resume is followed until the project runs', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'RESUMING' } } as never);
    projectReads({ status: 'RESUMING' }, { status: 'ACTIVE' });
    const { result } = renderHook(() => useResumeProject(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/resume', undefined, RESPOND_ASYNC);
  });

  test('a deletion is followed until the project is scheduled for deletion', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PAUSING' } } as never);
    projectReads({ status: 'PAUSING' }, { status: 'PAUSED' }, { status: 'PENDING_DELETION' });
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.delete).toHaveBeenCalledWith('/provision/p1', RESPOND_ASYNC);
    expect(api.get).toHaveBeenCalledTimes(3);
  });

  test('a deletion answered at once is not followed', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PENDING_DELETION' } } as never);
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).not.toHaveBeenCalled();
  });

  test('a deletion whose stop failed fails with the reason', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PAUSING' } } as never);
    projectReads({ status: 'PAUSING', failureReason: 'pause did not complete: the database was not confirmed stopped' });
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect((result.current.error as Error).message).toMatch(/not confirmed stopped/);
  });

  test('a customer whose answer carries a failure kind and no text still sees the operation fail', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PAUSING' } } as never);
    projectReads({ status: 'PAUSING', failureKind: 'unknown' });
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect((result.current.error as Error).message).toMatch(/did not complete/);
  });

  test('a customer reads the server sentence for a stopped pause or resume', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'PAUSING' } } as never);
    projectReads({ status: 'PAUSING', failureKind: 'unknown', failureMessage: 'pause cancelled: the pre-pause backup did not complete; the project is still running' });
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect((result.current.error as Error).message).toMatch(/project is still running/);
  });

  test('a deletion torn down at once is followed until the project is gone', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'DELETING' } } as never);
    projectReads({ status: 'DELETING' });
    vi.mocked(api.get).mockRejectedValueOnce({ response: { status: 404 } });
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.get).toHaveBeenCalledTimes(2);
  });

  test('a teardown that stopped at a step fails with its error', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'DELETING' } } as never);
    projectReads({ status: 'DELETING', deletionStep: 'DELETE_VAULT', deletionError: 'vault is sealed' });
    const { result } = renderHook(() => useDeprovisionDatabase(1), { wrapper: wrapper() });
    result.current.mutate('p1');
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect((result.current.error as Error).message).toMatch(/vault is sealed/);
  });

  // The admin console is not a member of the tenant's project: the owner's
  // project route answers it 404, which a follow would read as "gone".
  test('a force drop is done once the server accepts it, and never reads the project through the owner route', async () => {
    vi.mocked(api.delete).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: 'DELETING' } } as never);
    const { result } = renderHook(() => useForceDropProject(), { wrapper: wrapper() });
    result.current.mutate({ projectId: 'p1', reason: 'abandoned and holding a node' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(api.delete).toHaveBeenCalledWith('/admin/projects/p1', { ...RESPOND_ASYNC, data: { reason: 'abandoned and holding a node' } });
    expect(api.get).not.toHaveBeenCalled();
  });

  test('a force drop the server refuses fails at once with its reason', async () => {
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'project busy' } } });
    const { result } = renderHook(() => useForceDropProject(), { wrapper: wrapper() });
    result.current.mutate({ projectId: 'p1', reason: 'abandoned and holding a node' });
    await waitFor(() => expect(result.current.isError).toBe(true));
  });

  test('the admin project list is read again while a project is deleting, and stops when none is', async () => {
    const page = (status: string) => ({ data: { items: [{ projectId: 'p1', status }], total: 1 } }) as never;
    vi.mocked(api.get).mockResolvedValueOnce(page('DELETING')).mockResolvedValueOnce(page('DELETING')).mockResolvedValue({ data: { items: [], total: 0 } } as never);
    const { result } = renderHook(() => useAdminProjectsPage({ limit: 25, offset: 0 }, 1), { wrapper: wrapper() });
    await waitFor(() => expect(result.current.data?.total).toBe(0));
    const reads = vi.mocked(api.get).mock.calls.length;
    expect(reads).toBe(3);
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(vi.mocked(api.get).mock.calls.length).toBe(reads);
  });
});
