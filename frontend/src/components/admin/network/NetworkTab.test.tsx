import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { NetworkTab } from './NetworkTab';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

const ATTACKS_URL = '/admin/network/attacks';

const report = {
  mode: 'cluster', window: '1h', generatedAt: '2026-12-02T10:00:00Z', sources: { hubbleFlows: true }, unattributedSeries: 0,
  databases: [
    { projectId: 'proj-a', name: 'alpha', org: { id: 'o1', name: 'Org One' }, sources: [
      { address: '203.0.113.9', droppedFlows: 40, synFlows: 7, failedLogins: 3 },
      { address: '198.51.100.4', droppedFlows: 1, synFlows: 0, failedLogins: 0 },
    ] },
    { projectId: 'proj-b', name: 'beta', org: { id: 'o2', name: 'Org Two' }, sources: [{ address: '203.0.113.9', droppedFlows: 2, synFlows: 0, failedLogins: 0 }] },
  ],
  sharedSources: [{ address: '203.0.113.9', databases: 3, projectIds: ['proj-a', 'proj-b', 'proj-c'] }],
};

function renderTab(answer: unknown) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url !== ATTACKS_URL) return Promise.reject(new Error(`unexpected GET ${url}`));
    return answer instanceof Error ? Promise.reject(answer) : Promise.resolve({ data: answer } as never);
  });
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><NetworkTab /></QueryClientProvider>);
}

const refused = (status: number, error: string) => Object.assign(new Error('failed'), { isAxiosError: true, response: { status, data: { error } } });

describe('NetworkTab', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists each attacked database with its worst source, and opens its addresses', async () => {
    renderTab(report);
    const row = (await screen.findByText('alpha')).closest('tr') as HTMLElement;
    expect(within(row).getByText('Org One')).toBeInTheDocument();
    expect(within(row).getByText('203.0.113.9')).toBeInTheDocument();
    expect(screen.queryByText('198.51.100.4')).toBeNull();
    await userEvent.click(within(row).getByRole('button', { name: /alpha/ }));
    const detail = screen.getByRole('table', { name: 'Sources hitting alpha' });
    expect(within(detail).getByText('198.51.100.4')).toBeInTheDocument();
    expect(within(detail).getByText('40')).toBeInTheDocument();
    expect(within(detail).getByText('7')).toBeInTheDocument();
    expect(within(detail).getByText('3')).toBeInTheDocument();
  });

  test('warns next to the counts that flow addresses may be spoofed and logins are not', async () => {
    renderTab(report);
    await screen.findByText('alpha');
    expect(screen.getByText(/may be spoofed; failed logins are proof of a real client/)).toBeInTheDocument();
  });

  test('names the addresses that hit three or more databases', async () => {
    renderTab(report);
    const shared = (await screen.findByRole('heading', { name: 'Shared sources' })).closest('section') as HTMLElement;
    expect(within(shared).getByText('203.0.113.9')).toBeInTheDocument();
    expect(within(shared).getByText(/3 databases/)).toBeInTheDocument();
  });

  test('says how many series were not tied to one database, and nothing when none', async () => {
    const { unmount } = renderTab({ ...report, unattributedSeries: 4 });
    expect(await screen.findByText('4 series not tied to one database')).toBeInTheDocument();
    unmount();
    renderTab(report);
    await screen.findByText('alpha');
    expect(screen.queryByText(/not tied to one database/)).toBeNull();
  });

  test('has no ban control until the ban API exists', async () => {
    renderTab(report);
    await screen.findByText('alpha');
    expect(screen.queryByRole('button', { name: /ban/i })).toBeNull();
  });

  test('asks for the window the admin picks', async () => {
    renderTab(report);
    await screen.findByText('alpha');
    await userEvent.click(screen.getByRole('button', { name: 'Last 24 hours' }));
    await screen.findByText('alpha');
    expect(vi.mocked(api.get)).toHaveBeenLastCalledWith(ATTACKS_URL, { params: { window: '24h' } });
  });

  test('says so when nothing was seen', async () => {
    renderTab({ ...report, databases: [], sharedSources: [] });
    expect(await screen.findByText(/No attacks seen/)).toBeInTheDocument();
  });

  test('says the flow exporter is silent, not that the network is quiet', async () => {
    renderTab({ ...report, databases: [], sharedSources: [], sources: { hubbleFlows: false } });
    expect(await screen.findByText(/no flow lines in the last 24 hours/i)).toBeInTheDocument();
  });

  test('shows a no-data-source state with the server reason, never an empty table', async () => {
    renderTab(refused(503, 'no data source: LOKI_URL is not set, so no flows or database logs can be read'));
    expect(await screen.findByText('No data source')).toBeInTheDocument();
    expect(screen.getByText(/LOKI_URL is not set/)).toBeInTheDocument();
    expect(screen.queryByRole('table')).toBeNull();
    expect(screen.queryByText(/No attacks seen/)).toBeNull();
  });

  test('a single host shows why there is nothing to see', async () => {
    renderTab({ ...report, mode: 'host-only', reason: 'this install is a single host', databases: [], sharedSources: [] });
    expect(await screen.findByText(/this install is a single host/)).toBeInTheDocument();
    expect(screen.queryByText(/No attacks seen/)).toBeNull();
  });

  test('another failure is an alert', async () => {
    renderTab(refused(500, 'attack view request failed'));
    expect(await screen.findByRole('alert')).toHaveTextContent('attack view request failed');
  });
});
