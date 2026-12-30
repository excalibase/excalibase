import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PausedByDeletionNotice } from './PausedByDeletionNotice';
import { api } from '../../../api/client';
import type { App } from '../../../api/apps';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const role = { role: 'developer', canDevelop: true, canAdmin: false, isLoading: false, failed: false };
vi.mock('../../../hooks/useProjectRole', async (original) => ({ ...(await original<object>()), useProjectRole: () => role }));

const AT = '2026-10-01T10:00:00Z';
const app = (id: string, extra: Partial<App> = {}): App => ({
  id, projectId: 'p1', name: id, image: 'x', env: [], port: 8080, replicas: 1, tier: 'STANDARD', status: 'PAUSED',
  version: 1, createdAt: AT, updatedAt: AT, stoppedByDeletion: true, leftForOwner: true, ...extra,
});

// The project's apps as the server holds them: a start or a pause changes them.
let apps: App[];
let onStart: Record<string, () => void>;

const starts = () => vi.mocked(api.post).mock.calls.filter(([url]) => url.endsWith('/resume')).map(([url]) => url.split('/').at(-2));
const change = (id: string, extra: Partial<App>) => { apps = apps.map((a) => (a.id === id ? { ...a, ...extra } : a)); };
const succeed = (id: string) => () => change(id, { status: 'ACTIVE', stoppedByDeletion: false });
const fail = (id: string, reason: string) => () => change(id, { lifecycleFailure: { operation: 'resume', reason, at: '2026-10-01T10:00:01Z' } });

function mount(limitMs = 1000) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <PausedByDeletionNotice projectId="p1" followMs={5} limitMs={limitMs} />
    </QueryClientProvider>,
  );
}

const press = async (name: RegExp) => fireEvent.click(await screen.findByRole('button', { name }));

beforeEach(() => {
  vi.clearAllMocks();
  Object.assign(role, { role: 'developer', canDevelop: true });
  apps = [app('web'), app('worker'), app('old', { stoppedByDeletion: false }), app('up', { status: 'ACTIVE' }), app('going', { status: 'DELETING' })];
  onStart = { web: succeed('web'), worker: succeed('worker') };
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { appHosting: true, features: {} } };
    if (url.endsWith('/apps/')) return { data: apps };
    return { data: apps.find((a) => url.endsWith(`/apps/${a.id}`)) };
  });
  vi.mocked(api.post).mockImplementation(async (url: string) => {
    const [, id, operation] = /apps\/([^/]+)\/(\w+)(\?onlyIfPaused=true)?$/.exec(url)!;
    if (operation === 'resume') onStart[id]?.();
    else change(id, { stoppedByDeletion: false });
    return { data: { id, status: 'RESUMING', acceptedAt: AT } };
  });
});

describe('PausedByDeletionNotice', () => {
  test('names only the apps the deletion paused', async () => {
    mount();
    const notice = await screen.findByTestId('paused-by-deletion');
    expect(notice).toHaveTextContent('These apps ran before the deletion. Those still paused start only when you start them.');
    expect(screen.getAllByRole('listitem').map((li) => li.textContent)).toEqual(['webPaused', 'workerPaused']);
    expect(starts()).toEqual([]);
  });

  test('shows nothing when no app has the record', async () => {
    apps = [app('old', { stoppedByDeletion: false })];
    mount();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/p1/apps/'));
    expect(screen.queryByTestId('paused-by-deletion')).not.toBeInTheDocument();
  });

  test('one press starts them one after the other and answers for each', async () => {
    let finishWeb = () => {};
    onStart.web = () => { finishWeb = succeed('web'); };
    mount();
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getByText('Starting…')).toBeInTheDocument());
    expect(starts()).toEqual(['web']);
    finishWeb();
    await vi.waitFor(() => expect(screen.getAllByText('Started')).toHaveLength(2));
    expect(starts()).toEqual(['web', 'worker']);
    expect(screen.queryByRole('button', { name: /start them/i })).not.toBeInTheDocument();
  });

  test('one that fails says why, stays, and the others go on', async () => {
    onStart.web = fail('web', 'there is no room for it now');
    mount();
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getByText('Started')).toBeInTheDocument());
    expect(screen.getByText('there is no room for it now')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /start them/i })).toBeEnabled();
  });

  test('a refused call says the refusal and the others go on', async () => {
    onStart.web = () => { throw Object.assign(new Error('403'), { response: { status: 403, data: { error: 'your plan is full' } } }); };
    mount();
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getByText('Started')).toBeInTheDocument());
    expect(screen.getByText('your plan is full')).toBeInTheDocument();
  });

  test('a start that hangs is left after a while and the next one begins', async () => {
    onStart.web = () => {};
    mount(40);
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getByText('Started')).toBeInTheDocument());
    expect(screen.getByText(/still starting/i)).toBeInTheDocument();
    expect(starts()).toEqual(['web', 'worker']);
  });

  test('a failed read while it starts is tried again', async () => {
    const read = vi.mocked(api.get).getMockImplementation()!;
    let reads = 0;
    vi.mocked(api.get).mockImplementation(async (url: string, ...rest) => {
      if (url.endsWith('/apps/web') && reads++ === 1) throw new Error('network');
      return read(url, ...rest);
    });
    mount();
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getAllByText('Started')).toHaveLength(2));
  });

  test('a second quick press starts nothing twice', async () => {
    mount();
    const button = await screen.findByRole('button', { name: /start them/i });
    // Both before the page draws again, so the button is not yet disabled for the second.
    act(() => { button.click(); button.click(); });
    await vi.waitFor(() => expect(screen.getAllByText('Started')).toHaveLength(2));
    expect(starts()).toEqual(['web', 'worker']);
  });

  test('keeping them paused ends the record with the pause call and starts nothing', async () => {
    mount();
    await press(/keep them paused/i);
    await vi.waitFor(() => expect(screen.getAllByText('Stays paused')).toHaveLength(2));
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
    expect(starts()).toEqual([]);
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/web/pause?onlyIfPaused=true');
    expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/worker/pause?onlyIfPaused=true');
  });

  test('a page that is old: an app started meanwhile is refused and left as it is, the others stay paused', async () => {
    const post = vi.mocked(api.post).getMockImplementation()!;
    vi.mocked(api.post).mockImplementation(async (url: string, ...rest) => {
      if (url.includes('/web/')) throw Object.assign(new Error('409'), { response: { status: 409, data: { error: 'it is ACTIVE now and was left as it is' } } });
      return post(url, ...rest);
    });
    mount();
    await screen.findByTestId('paused-by-deletion');
    change('web', { status: 'ACTIVE', stoppedByDeletion: false });
    await press(/keep them paused/i);
    await vi.waitFor(() => expect(screen.getByText('Stays paused')).toBeInTheDocument());
    expect(screen.getByText('it is ACTIVE now and was left as it is')).toBeInTheDocument();
    // Never the ordinary pause, which stops a running app.
    expect(vi.mocked(api.post).mock.calls.filter(([url]) => url.endsWith('/pause'))).toEqual([]);
  });

  test('somebody keeps worker paused while web starts: worker is not started', async () => {
    onStart.web = () => { change('worker', { stoppedByDeletion: false }); succeed('web')(); };
    mount();
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getByText(/somebody started it or keeps it paused/)).toBeInTheDocument());
    expect(starts()).toEqual(['web']);
  });

  test('an app that is starting is named as that, without a button or a promise', async () => {
    apps = [app('web', { status: 'RESUMING', leftForOwner: false })];
    mount();
    const notice = await screen.findByTestId('paused-by-deletion');
    expect(notice).toHaveTextContent('Starting');
    expect(notice).not.toHaveTextContent('only when you start them');
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  test('once all are started nothing says that they are paused', async () => {
    mount();
    await press(/start them/i);
    await vi.waitFor(() => expect(screen.getAllByText('Started')).toHaveLength(2));
    expect(screen.getByTestId('paused-by-deletion')).not.toHaveTextContent(/paused/i);
  });

  test('a viewer reads the notice and has no button', async () => {
    Object.assign(role, { role: 'viewer', canDevelop: false });
    mount();
    expect(await screen.findByTestId('paused-by-deletion')).toHaveTextContent('Developer');
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });
});
