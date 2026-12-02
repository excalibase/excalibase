import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { NetworkTab } from './NetworkTab';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const ISOLATION_URL = '/admin/db-isolation';
const REASON = 'SYN flood on 30111';

const report = {
  mode: 'cluster', window: '1h', generatedAt: '2026-12-02T10:00:00Z', sources: { hubbleFlows: true }, unattributedSeries: 0,
  databases: [
    { projectId: 'proj-a', name: 'alpha', org: { id: 'o1', name: 'Org One' }, sources: [{ address: '203.0.113.9', droppedFlows: 40, synFlows: 7, failedLogins: 3 }] },
  ],
  sharedSources: [],
};

const available = { mode: 'cluster', available: true, isolated: [] as string[] };

function renderTab({ flag = true, status = available as unknown, attacks = report as unknown }: { flag?: boolean; status?: unknown; attacks?: unknown } = {}) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: { attackview: true, dbisolate: flag } } } as never);
    if (url === '/admin/network/attacks') return Promise.resolve({ data: attacks } as never);
    if (url === ISOLATION_URL) return status instanceof Error ? Promise.reject(status) : Promise.resolve({ data: status } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><NetworkTab /></QueryClientProvider>);
}

const refused = (status: number, error: string) => Object.assign(new Error('failed'), { isAxiosError: true, response: { status, data: { error } } });

async function alphaRow() {
  return (await screen.findByText('alpha')).closest('tr') as HTMLElement;
}

describe('NetworkTab isolation', () => {
  beforeEach(() => vi.clearAllMocks());

  test('offers no isolate control while the flag is off, once everything has loaded', async () => {
    renderTab({ flag: false });
    await alphaRow();
    await waitFor(() => expect(vi.mocked(api.get)).toHaveBeenCalledWith('/config'));
    expect(screen.queryByRole('button', { name: /isolate/i })).toBeNull();
    expect(screen.queryByText(/isolat/i)).toBeNull();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === ISOLATION_URL)).toBe(false);
  });

  test('isolates a database only with a written reason, and says where it moved', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'proj-a', host: 'proj-a.db.example.com', pool: 'quarantine', serviceAddress: '203.0.113.20', dnsAddress: '203.0.113.20' } } as never);
    renderTab();
    const row = await alphaRow();
    await userEvent.click(await within(row).findByRole('button', { name: 'Isolate alpha' }));
    const confirm = screen.getByRole('button', { name: 'Move alpha to the quarantine address' });
    expect(confirm).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Reason'), REASON);
    await userEvent.click(confirm);
    expect(vi.mocked(api.post)).toHaveBeenCalledWith(`${ISOLATION_URL}/proj-a/isolate`, { reason: REASON });
    expect(await screen.findByRole('status')).toHaveTextContent('proj-a.db.example.com now points at 203.0.113.20');
  });

  test('an isolated database is listed with a restore control, even with no attack in the window', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'proj-z', host: 'proj-z.db.example.com', pool: 'default', serviceAddress: '203.0.113.10' } } as never);
    renderTab({ status: { ...available, isolated: ['proj-z'] } });
    const panel = (await screen.findByRole('heading', { name: 'Isolated databases' })).closest('section') as HTMLElement;
    await userEvent.click(within(panel).getByRole('button', { name: 'Restore proj-z' }));
    await userEvent.type(screen.getByLabelText('Reason'), 'attack over');
    await userEvent.click(screen.getByRole('button', { name: 'Move proj-z back to the shared address' }));
    expect(vi.mocked(api.post)).toHaveBeenCalledWith(`${ISOLATION_URL}/proj-z/restore`, { reason: 'attack over' });
    expect(await screen.findByRole('status')).toHaveTextContent('proj-z.db.example.com is back on the shared address');
  });

  test('a database already isolated offers restore in its row, not isolate', async () => {
    renderTab({ status: { ...available, isolated: ['proj-a'] } });
    const row = await alphaRow();
    expect(await within(row).findByRole('button', { name: 'Restore alpha' })).toBeInTheDocument();
    expect(within(row).queryByRole('button', { name: 'Isolate alpha' })).toBeNull();
  });

  test('says why isolation cannot run here and offers no control', async () => {
    renderTab({ status: { mode: 'cluster', available: false, reason: 'no DNS token is configured (EXCALIBASE_DB_ISOLATION_DNS_TOKEN)', isolated: [] } });
    expect(await screen.findByText(/no DNS token is configured/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /isolate/i })).toBeNull();
  });

  test('a single host says so', async () => {
    const hostOnly = { ...report, mode: 'host-only', reason: 'this install is a single host', databases: [] };
    renderTab({ attacks: hostOnly, status: { mode: 'host-only', available: false, reason: 'a single host has one address', isolated: [] } });
    expect(await screen.findByText(/a single host has one address/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /isolate/i })).toBeNull();
  });

  test('a refused move shows the server reason', async () => {
    vi.mocked(api.post).mockRejectedValue(refused(503, 'the move was not confirmed and was put back; retry to continue'));
    renderTab();
    const row = await alphaRow();
    await userEvent.click(await within(row).findByRole('button', { name: 'Isolate alpha' }));
    await userEvent.type(screen.getByLabelText('Reason'), REASON);
    await userEvent.click(screen.getByRole('button', { name: 'Move alpha to the quarantine address' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('was put back; retry to continue');
  });

  test('cancel closes the form without a call', async () => {
    renderTab();
    const row = await alphaRow();
    await userEvent.click(await within(row).findByRole('button', { name: 'Isolate alpha' }));
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByLabelText('Reason')).toBeNull();
    expect(vi.mocked(api.post)).not.toHaveBeenCalled();
  });

  test('a status that cannot be read is an alert, not a silent absence', async () => {
    renderTab({ status: refused(500, 'isolation status could not be read') });
    expect(await screen.findByText('isolation status could not be read')).toBeInTheDocument();
  });
});
