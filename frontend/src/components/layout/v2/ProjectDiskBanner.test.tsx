import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ProjectDiskBanner } from './ProjectDiskBanner';
import { api } from '../../../api/client';
import type { Alert } from '../../../api/alerts';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

const alert = (over: Partial<Alert>): Alert => ({
  id: 'a1', projectId: 'p1', severity: 'WARNING', message: 'The database disk is 82% full', metric: 'disk.usage.80',
  timestamp: '2026-12-21T10:00:00Z', resolved: false, ...over,
});

// Resolves once the alerts request has been answered, so "absent" is only asserted after the data is in.
function renderBanner(alerts: Alert[]) {
  vi.mocked(api.get).mockResolvedValue({ data: alerts } as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter><ProjectDiskBanner projectId="p1" /></MemoryRouter>
    </QueryClientProvider>,
  );
}

async function answered() {
  await waitFor(() => expect(api.get).toHaveBeenCalledWith('/alerts/project/p1'));
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe('ProjectDiskBanner', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows the 80% warning with a link to the alerts', async () => {
    renderBanner([alert({})]);
    expect(await screen.findByText('The database disk is 82% full')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Alerts' })).toHaveAttribute('href', '/project/p1/monitoring/alerts');
  });

  test('lists the most serious notice first and every open one', async () => {
    renderBanner([
      alert({}),
      alert({ id: 'a2', severity: 'CRITICAL', message: 'The database disk is 93% full', metric: 'disk.usage.90' }),
      alert({ id: 'a3', severity: 'CRITICAL', message: 'Backups of this database cannot be uploaded', metric: 'uploads.failing' }),
    ]);
    const banner = await screen.findByTestId('project-disk-banner');
    const lines = Array.from(banner.querySelectorAll('span.flex-1')).map((el) => el.textContent);
    expect(lines).toEqual(['The database disk is 93% full', 'Backups of this database cannot be uploaded', 'The database disk is 82% full']);
  });

  test('is absent for resolved alerts and for alerts about something else', async () => {
    renderBanner([alert({ resolved: true }), alert({ id: 'cpu', metric: 'cpuUsagePercent', message: 'CPU usage at 95.0%' })]);
    await answered();
    expect(screen.queryByTestId('project-disk-banner')).not.toBeInTheDocument();
  });

  test('is absent when there are no alerts', async () => {
    renderBanner([]);
    await answered();
    expect(screen.queryByTestId('project-disk-banner')).not.toBeInTheDocument();
  });
});
