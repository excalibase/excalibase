import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { BehaviourColumn } from './BehaviourColumn';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const review = (over: object) => ({
  id: 1, ownerId: 'u1', ownerEmail: 'owner@x.test', orgId: 'o1', projectId: 'p1', projectName: 'Lab', appId: 'a1', appName: 'relay',
  tier: 'free', level: 'review', signal: 'relay_symmetry', status: 'open', firstSeen: '2026-11-20T08:00:00Z', lastSeen: '2026-11-20T09:00:00Z', peak: 80, evidence: {}, ...over,
});
const OK = { state: 'ok', unmeasured: 0, unmeasuredApps: [] };

function serve(items: object[], detection: object = OK, muteDays = 14) {
  vi.mocked(api.get).mockResolvedValue({ data: { items, detection, muteDays } } as never);
}
function renderColumn() {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><BehaviourColumn /></QueryClientProvider>);
}

describe('Behaviour column', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists an app with its owner, level, signals and age, one row for all its signals', async () => {
    serve([review({ id: 1 }), review({ id: 2, signal: 'sustained_egress', firstSeen: '2026-11-19T07:00:00Z' }), review({ id: 3, appId: 'a2', appName: 'blog', signal: 'volume_daily' })]);
    renderColumn();
    expect(await screen.findByRole('heading', { name: 'Behaviour · 2' })).toBeInTheDocument();
    const row = screen.getByText('Lab / relay').closest('li') as HTMLElement;
    expect(within(row).getByText('owner@x.test')).toBeInTheDocument();
    expect(within(row).getByText('review')).toBeInTheDocument();
    expect(within(row).getByText(/relay symmetry, sustained egress/)).toBeInTheDocument();
    expect(within(row).getByRole('button', { name: 'Dismiss' })).toBeInTheDocument();
    expect(within(row).getByText(/ago$/)).toHaveAttribute('title', expect.stringMatching(/\d/));
  });

  test('an owner-level finding says it is about the whole owner', async () => {
    serve([review({ appId: '', appName: '', projectId: '', projectName: '', signal: 'volume_30d' })]);
    renderColumn();
    expect(await screen.findByText('All of owner@x.test’s apps')).toBeInTheDocument();
  });

  test('dismissing asks for a reason, sends every review of the app in one request and reloads', async () => {
    serve([review({ id: 1 }), review({ id: 2, signal: 'sustained_egress' })]);
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'dismissed' } } as never);
    renderColumn();
    await userEvent.click(await screen.findByRole('button', { name: 'Dismiss' }));
    const dialog = screen.getByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Dismiss' });
    expect(confirm).toBeDisabled();
    await userEvent.type(within(dialog).getByRole('textbox'), 'a CDN, checked with the owner');
    await userEvent.click(confirm);
    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(1));
    expect(api.post).toHaveBeenCalledWith('/admin/behaviour/reviews/dismiss', { ids: [1, 2], reason: 'a CDN, checked with the owner' });
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(vi.mocked(api.get).mock.calls.length).toBeGreaterThan(1);
  });

  test('the dialog says how long a dismissal mutes, as configured', async () => {
    serve([review({ id: 1 })], OK, 7);
    renderColumn();
    await userEvent.click(await screen.findByRole('button', { name: 'Dismiss' }));
    expect(within(screen.getByRole('dialog')).getByText(/muted for 7 days unless it grows/)).toBeInTheDocument();
  });

  test('a failed dismissal keeps the dialog open with the error', async () => {
    serve([review({})]);
    vi.mocked(api.post).mockRejectedValue({ isAxiosError: true, response: { data: { error: 'no open review with that id' }, status: 404 } });
    renderColumn();
    await userEvent.click(await screen.findByRole('button', { name: 'Dismiss' }));
    await userEvent.type(screen.getByRole('textbox'), 'checked and fine');
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Dismiss' }));
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });

  test('says nothing is flagged only once the list loaded and detection can see', async () => {
    serve([]);
    renderColumn();
    expect(await screen.findByText('Nothing flagged.')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('an empty list is not "nothing flagged" while detection is blind', async () => {
    serve([], { state: 'blind', since: '2026-12-02T08:00:00Z', stage: 'history', unmeasured: 0, unmeasuredApps: [] });
    renderColumn();
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/Detection is blind since/);
    expect(alert).toHaveTextContent(/history/);
    expect(screen.queryByText('Nothing flagged.')).not.toBeInTheDocument();
  });

  test.each([
    ['unknown', /could not be read/],
    ['starting', /has not run yet/],
    ['off', /off/],
  ])('detection state %s is said, never shown as clean', async (state, text) => {
    serve([], { state, unmeasured: 0, unmeasuredApps: [] });
    renderColumn();
    expect(await screen.findByText(text)).toBeInTheDocument();
    expect(screen.queryByText('Nothing flagged.')).not.toBeInTheDocument();
  });

  test('running apps with no measurements are named', async () => {
    serve([], { state: 'partial', unmeasured: 2, unmeasuredApps: [{ projectId: 'p', appId: 'a', appName: 'web', ownerId: 'u' }, { projectId: 'p', appId: 'b', appName: 'api', ownerId: 'u' }] });
    renderColumn();
    expect(await screen.findByText(/2 running apps are not measured/)).toBeInTheDocument();
    expect(screen.getByText(/web, api/)).toBeInTheDocument();
    expect(screen.queryByText('Nothing flagged.')).not.toBeInTheDocument();
  });

  test('a list that cannot be read says so with a retry', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('boom'));
    renderColumn();
    expect(await screen.findByRole('alert')).toHaveTextContent(/boom/);
    expect(screen.queryByText('Nothing flagged.')).not.toBeInTheDocument();
  });
});
