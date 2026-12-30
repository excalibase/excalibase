import { describe, test, expect, beforeEach, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { NeedsAttention } from './NeedsAttention';
import { toast } from 'sonner';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('sonner', () => ({ toast: { success: vi.fn() } }));

const PATH = '/admin/attention/stuck-account-deletions/u-gone/orgs/o1/hand-over';
const stuck = {
  userId: 'u-gone', email: 'gone@x.test', deleteNow: false, requestedAt: '2026-12-01T10:00:00Z', dueAt: '2026-12-08T10:00:00Z', deadlineAt: '2026-12-21T10:00:00Z',
  phase: 'stuck', daysLeft: 9, holderNotified: false,
  blockers: [{ kind: 'shared_org', orgId: 'o1', orgName: 'Acme', reason: 'the org has other members now' }],
};
const overview = { newlySuspended: [], signups24h: 0, signupDomains: [], failedProjects: [], topCpu: [], topMemory: [], topEgress: [] };
const choice = { orgName: 'Acme', plan: 'STANDARD', people: [{ userId: 'u-bo', email: 'bo@x.test', role: 'admin' }] };

function renderCard(people: () => Promise<unknown>) {
  const page = (items: object[] = []) => ({ data: { items, total: items.length } });
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === PATH) return people() as never;
    if (url === '/admin/attention/stuck-account-deletions') return Promise.resolve(page([stuck]) as never);
    if (url === '/admin/behaviour/reviews') return Promise.resolve({ data: { items: [], detection: { state: 'ok', unmeasured: 0, unmeasuredApps: [] } } } as never);
    if (url.startsWith('/admin/attention/')) return Promise.resolve(page() as never);
    return Promise.resolve({ data: overview } as never);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><MemoryRouter><NeedsAttention /></MemoryRouter></QueryClientProvider>);
}

const open = async () => fireEvent.click(await screen.findByRole('button', { name: 'Hand over Acme' }));

describe('handing over an organization that blocks an account deletion', () => {
  beforeEach(() => vi.clearAllMocks());

  test('takes three clicks, and shows the plan and who takes it before anything is sent', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    renderCard(() => Promise.resolve({ data: choice }));
    await open();
    expect(await screen.findByText(/Plan STANDARD stays with Acme/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'bo@x.test (Admin)' }));
    expect(api.post).not.toHaveBeenCalled();
    const confirm = screen.getByRole('button', { name: 'Make bo@x.test the owner' });
    fireEvent.click(confirm);
    fireEvent.click(confirm);
    await vi.waitFor(() => expect(api.post).toHaveBeenCalledWith(PATH, { toUserId: 'u-bo' }));
    expect(api.post).toHaveBeenCalledTimes(1);
    await vi.waitFor(() => expect(toast.success).toHaveBeenCalledWith('bo@x.test now owns Acme'));
  });

  test('says why when the server refuses', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'try again in a moment' } } });
    renderCard(() => Promise.resolve({ data: choice }));
    await open();
    fireEvent.click(await screen.findByRole('button', { name: 'bo@x.test (Admin)' }));
    fireEvent.click(screen.getByRole('button', { name: 'Make bo@x.test the owner' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('try again in a moment');
  });

  test('says that nobody can take it', async () => {
    renderCard(() => Promise.resolve({ data: { ...choice, people: [] } }));
    await open();
    expect(await screen.findByText('Nobody in Acme is an Owner or Admin who can take it.')).toBeInTheDocument();
  });

  test('says when who can take it cannot be read', async () => {
    renderCard(() => Promise.reject({ response: { status: 409, data: { error: 'the account can still be kept' } } }));
    await open();
    expect(await screen.findByRole('alert')).toHaveTextContent('the account can still be kept');
  });
});
