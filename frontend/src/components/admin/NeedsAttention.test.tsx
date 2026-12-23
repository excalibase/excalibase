import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { NeedsAttention } from './NeedsAttention';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

const brief = (over: object) => ({ projectId: 'p1', projectName: 'shop', orgId: 'o1', ownerEmail: 'o@x.test', ownerStatus: 'active', status: 'ACTIVE', ...over });

// The overview carries the day's numbers; the two lists are read a page at a time from their own routes.
function renderCard(data: object, lists: { suspended?: object[]; failed?: object[]; stuck?: object[]; stuckAccounts?: object[]; behaviour?: object[]; detection?: object } = {}) {
  const page = (items: object[] = []) => ({ data: { items, total: items.length } });
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/admin/attention/suspensions') return Promise.resolve(page(lists.suspended) as never);
    if (url === '/admin/attention/failed-projects') return Promise.resolve(page(lists.failed) as never);
    if (url === '/admin/attention/stuck-containers') return Promise.resolve(page(lists.stuck) as never);
    if (url === '/admin/attention/stuck-account-deletions') return Promise.resolve(page(lists.stuckAccounts) as never);
    if (url === '/admin/behaviour/reviews') return Promise.resolve({ data: { items: lists.behaviour ?? [], detection: lists.detection ?? { state: 'ok', unmeasured: 0, unmeasuredApps: [] } } } as never);
    return Promise.resolve({ data } as never);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <NeedsAttention />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const stuckAccount = (over: object) => ({
  userId: 'u-gone', email: 'gone@x.test', deleteNow: true, requestedAt: '2026-12-01T10:00:00Z', dueAt: '2026-12-01T10:00:00Z', deadlineAt: '2026-12-21T10:00:00Z',
  phase: 'stuck', daysLeft: 19, holderNotified: false,
  blockers: [{ kind: 'project', projectId: 'prj-1', projectName: 'Shop', orgId: 'o1', orgName: 'Mine', status: 'FAILED', reason: 'removal failed: namespace stuck terminating' }],
  ...over,
});

const empty = { newlySuspended: [], signups24h: 0, signupDomains: [], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] };

describe('NeedsAttention', () => {
  beforeEach(() => vi.clearAllMocks());

  test('puts sign-up domains, suspended accounts and failed projects first', async () => {
    renderCard({
      ...empty,
      signups24h: 31,
      signupDomains: [{ domain: 'mailinator.test', count: 24 }, { domain: 'gmail.com', count: 7 }],
    }, {
      suspended: [{ userId: 'u1', email: 'bad@mailinator.test', reason: 'proxy abuse', suspendedAt: '2026-11-16T01:00:00Z' }],
      failed: [brief({ projectId: 'p9', projectName: 'broken', status: 'FAILED', failureReason: 'no capacity' })],
    });

    expect(await screen.findByText('31 sign-ups in the last 24 h')).toBeInTheDocument();
    expect(screen.getByText('mailinator.test')).toBeInTheDocument();
    expect(await screen.findByText('bad@mailinator.test')).toBeInTheDocument();
    expect(screen.getByText('proxy abuse')).toBeInTheDocument();
    const failed = (await screen.findByText('broken')).closest('li') as HTMLElement;
    expect(within(failed).getByText(/no capacity/)).toBeInTheDocument();
  });

  test('says how many are open, and has no second title under the console\'s h1', async () => {
    renderCard(empty, {
      suspended: [{ userId: 'u1', email: 'bad@x.test', reason: 'proxy abuse', suspendedAt: '2026-11-16T01:00:00Z' }],
      failed: [brief({ projectId: 'p9', projectName: 'broken', status: 'FAILED', failureReason: 'no capacity' })],
      stuck: [{ containerId: 'prj-aaaaaaaaaaaa', containerName: 'shop', orgId: 'o1', orgName: 'Acme', apps: 2, sites: 1, markedAt: '2026-12-01T01:00:00Z' }],
    });
    expect(await screen.findByText('3 open')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Needs attention' })).not.toBeInTheDocument();
  });

  describe('the open count is not a guess', () => {
    const page = { data: { items: [], total: 0 } };
    function renderWith(failing: string, mode: 'hang' | 'fail') {
      vi.mocked(api.get).mockImplementation((url: string) => {
        if (url === failing) return mode === 'hang' ? new Promise(() => {}) : Promise.reject({ response: { status: 500, data: { error: 'down' } } });
        if (url === '/admin/behaviour/reviews') return Promise.resolve({ data: { items: [], detection: { state: 'ok', unmeasured: 0, unmeasuredApps: [] } } } as never);
        if (url.startsWith('/admin/attention/')) return Promise.resolve(page as never);
        return Promise.resolve({ data: empty } as never);
      });
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      render(<QueryClientProvider client={client}><MemoryRouter><NeedsAttention /></MemoryRouter></QueryClientProvider>);
    }

    test.each(['/admin/attention/suspensions', '/admin/attention/failed-projects', '/admin/attention/stuck-containers', '/admin/attention/stuck-account-deletions', '/admin/behaviour/reviews'])('%s still loading: no count', async (url) => {
      renderWith(url, 'hang');
      await screen.findByText('Sign-ups · 0');
      expect(screen.queryByText(/\d+ open/)).not.toBeInTheDocument();
      expect(screen.getByText('— open')).toBeInTheDocument();
    });

    test.each(['/admin/attention/suspensions', '/admin/attention/stuck-containers', '/admin/attention/stuck-account-deletions', '/admin/behaviour/reviews'])('%s failed: no count', async (url) => {
      renderWith(url, 'fail');
      await screen.findByText('— open');
      expect(screen.queryByText(/\d+ open/)).not.toBeInTheDocument();
    });

    test('every list read: the count shows, zero included', async () => {
      renderWith('none', 'hang');
      expect(await screen.findByText('0 open')).toBeInTheDocument();
    });
  });

  test('a deletion waiting for its new cancel link is named as that', async () => {
    renderCard(empty, { stuckAccounts: [stuckAccount({ deleteNow: false, blockers: [{ kind: 'cancel_link', orgId: '', orgName: '', reason: 'the mail with a new cancel link is not sent yet' }] })] });
    expect(await screen.findByText(/Blocked by Cancel link: the mail/)).toBeInTheDocument();
  });

  test('lists containers stuck in deletion with the org each one blocks', async () => {
    renderCard(empty, { stuck: [{ containerId: 'prj-aaaaaaaaaaaa', containerName: 'shop', orgId: 'o1', orgName: 'Acme', apps: 2, sites: 1, markedAt: '2026-12-01T01:00:00Z' }] });
    expect(await screen.findByRole('heading', { name: 'Stuck deletions · 1' })).toBeInTheDocument();
    const row = (await screen.findByText('shop')).closest('li') as HTMLElement;
    expect(within(row).getByText('Blocks Acme')).toBeInTheDocument();
    expect(within(row).getByText('2 apps, 1 site')).toBeInTheDocument();
    expect(screen.queryByText('Nothing needs attention.')).not.toBeInTheDocument();
  });

  test('lists account deletions that cannot finish, with the blocker and how close the 20-day deadline is', async () => {
    renderCard(empty, { stuckAccounts: [stuckAccount({ phase: 'deadline_near', daysLeft: 2, holderNotified: true })] });
    expect(await screen.findByRole('heading', { name: 'Stuck account deletions · 1' })).toBeInTheDocument();
    const row = (await screen.findByText('gone@x.test')).closest('li') as HTMLElement;
    expect(within(row).getByText('Delete now')).toBeInTheDocument();
    expect(within(row).getByText(/Personal data deadline in 2 days/)).toHaveClass('text-bad-text');
    expect(within(row).getByText(/holder told/)).toBeInTheDocument();
    expect(within(row).getByText('Blocked by Shop: removal failed: namespace stuck terminating')).toBeInTheDocument();
    expect(await screen.findByText('1 open')).toBeInTheDocument();
    expect(screen.queryByText('Nothing needs attention.')).not.toBeInTheDocument();
  });

  test('a suspension is named as what holds a deletion', async () => {
    renderCard(empty, { stuckAccounts: [stuckAccount({ blockers: [{ kind: 'suspension', orgId: '', orgName: '', reason: 'the account is suspended' }] })] });
    expect(await screen.findByText('Blocked by Suspension: the account is suspended')).toBeInTheDocument();
  });

  test('a shared org and a passed deadline read in plain words, and a deletion with nothing named says so', async () => {
    renderCard(empty, { stuckAccounts: [
      stuckAccount({ userId: 'u1', email: 'one@x.test', phase: 'deadline_passed', daysLeft: 0, blockers: [{ kind: 'shared_org', orgId: 'o9', orgName: 'Team Orange', reason: 'the org has other members now' }] }),
      stuckAccount({ userId: 'u2', email: 'two@x.test', phase: 'stuck', deleteNow: false, blockers: [] }),
    ] });
    const passed = (await screen.findByText('one@x.test')).closest('li') as HTMLElement;
    expect(within(passed).getByText('Personal data deadline passed')).toBeInTheDocument();
    expect(within(passed).getByText(/Blocked by Org Team Orange/)).toBeInTheDocument();
    const quiet = screen.getByText('two@x.test').closest('li') as HTMLElement;
    expect(within(quiet).getByText('Scheduled')).toBeInTheDocument();
    expect(within(quiet).getByText(/Was due/)).not.toHaveClass('text-bad-text');
    expect(within(quiet).getByText('Nothing the platform can name blocks it.')).toBeInTheDocument();
  });

  test('top projects name their owner and show a suspended owner as suspended', async () => {
    renderCard({ ...empty, topCpu: [brief({ cpuCores: 1.5, ownerStatus: 'suspended' })] });
    const item = (await screen.findByText('shop')).closest('li') as HTMLElement;
    expect(within(item).getByText('o@x.test')).toBeInTheDocument();
    expect(within(item).getByText('Suspended')).toBeInTheDocument();
    expect(within(item).getByText('1.50 cores')).toBeInTheDocument();
  });

  test('says so when nothing needs attention', async () => {
    renderCard(empty);
    expect(await screen.findByText('Nothing needs attention.')).toBeInTheDocument();
  });

  test('has a Behaviour column beside the others', async () => {
    renderCard(empty, { behaviour: [{ id: 1, ownerId: 'u1', ownerEmail: 'o@x.test', projectId: 'p1', projectName: 'Lab', appId: 'a1', appName: 'relay', level: 'review', signal: 'relay_symmetry', firstSeen: '2026-11-20T08:00:00Z' }] });
    expect(await screen.findByRole('heading', { name: 'Behaviour · 1' })).toBeInTheDocument();
    expect(screen.getByText('Lab / relay')).toBeInTheDocument();
    expect(screen.queryByText('Nothing needs attention.')).not.toBeInTheDocument();
  });

  test('never says nothing needs attention while detection is blind', async () => {
    renderCard(empty, { detection: { state: 'blind', since: '2026-12-02T08:00:00Z', unmeasured: 0, unmeasuredApps: [] } });
    expect(await screen.findByText(/Detection is blind since/)).toBeInTheDocument();
    expect(screen.queryByText('Nothing needs attention.')).not.toBeInTheDocument();
  });

  test('egress is explained as single-host only when none is recorded', async () => {
    renderCard(empty);
    expect(await screen.findByText(/Egress is recorded on single-host installs only/)).toBeInTheDocument();
  });
});
