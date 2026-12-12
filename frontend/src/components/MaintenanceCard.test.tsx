import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MaintenanceCard } from './MaintenanceCard';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const NEXT_RUN = '2026-12-13T02:00:00Z';
const project = { projectId: 'p-1', orgId: 'o-1', status: 'ACTIVE' } as DatabaseInstance;

const windowAnswer = {
  window: 'sunday 02:00',
  durationMinutes: 120,
  autoMinorVersionUpgrade: true,
  nextRunAt: NEXT_RUN,
};

function renderCard(answer: Record<string, unknown> = windowAnswer, orgRole: string | null = null) {
  useAuthStore.setState({
    user: { id: 'u1', username: 'u', email: 'u@e.test', role: orgRole ? 'user' : 'platform_admin' },
    isAuthenticated: true,
  });
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/provision/p-1/maintenance-window') return { data: answer };
    if (url === '/provision/p-1') return { data: project };
    if (url === '/orgs') return { data: [{ id: 'o-1', name: 'Org', role: orgRole }] };
    throw new Error(`unexpected GET ${url}`);
  }) as never);
  vi.mocked(api.put).mockResolvedValue({ data: { status: 'updated' } } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MaintenanceCard project={project} />
    </QueryClientProvider>,
  );
}

describe('MaintenanceCard', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows whether updates are on, the window and the next run in UTC and local time', async () => {
    renderCard();
    const card = await screen.findByTestId('maintenance-card');
    await waitFor(() => expect(card).toHaveTextContent('Sunday 02:00 UTC for 120 minutes'));
    expect(card).toHaveTextContent('Automatic minor updates are on');
    expect(card).toHaveTextContent('13 Dec 2026, 02:00 UTC');
    const local = new Date(NEXT_RUN).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
    expect(screen.getByTestId('maintenance-next-local')).toHaveTextContent(local);
  });

  test('says why no run is planned for an opted-in database that is not running', async () => {
    renderCard({ window: 'sunday 02:00', durationMinutes: 120, autoMinorVersionUpgrade: true });
    const card = await screen.findByTestId('maintenance-card');
    await waitFor(() => expect(card).toHaveTextContent('Automatic minor updates are on'));
    expect(card).toHaveTextContent('No update is planned until the database is running');
    expect(card).not.toHaveTextContent('while automatic updates are off');
  });

  test('says no run is planned while updates are off', async () => {
    renderCard({ window: 'monday 04:00', durationMinutes: 30, autoMinorVersionUpgrade: false });
    const card = await screen.findByTestId('maintenance-card');
    await waitFor(() => expect(card).toHaveTextContent('Automatic minor updates are off'));
    expect(card).toHaveTextContent('Monday 04:00 UTC for 30 minutes');
    expect(card).toHaveTextContent('No update is planned');
    expect(screen.queryByTestId('maintenance-next-local')).not.toBeInTheDocument();
  });

  test('an Admin saves a new day, time, length and the switch', async () => {
    const user = userEvent.setup();
    renderCard(windowAnswer, 'admin');
    await user.selectOptions(await screen.findByLabelText('Day'), 'friday');
    const time = screen.getByLabelText('Start time (UTC)');
    await user.clear(time);
    await user.type(time, '23:30');
    const length = screen.getByLabelText('Length (minutes)');
    await user.clear(length);
    await user.type(length, '90');
    await user.click(screen.getByLabelText('Automatic minor updates'));
    await user.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith('/provision/p-1/maintenance-window', {
        window: 'friday 23:30',
        durationMinutes: 90,
        autoMinorVersionUpgrade: false,
      }),
    );
  });

  test('tells the admin to lengthen a stored window that is too short to run', async () => {
    renderCard({ window: 'sunday 02:00', durationMinutes: 30, minDurationMinutes: 50, windowTooShort: true, autoMinorVersionUpgrade: true }, 'admin');
    const card = await screen.findByTestId('maintenance-card');
    await waitFor(() => expect(card).toHaveTextContent('Automatic minor updates are on'));
    expect(card).toHaveTextContent('too short to run an update');
    expect(card).toHaveTextContent('at least 50 minutes');
    expect(card).not.toHaveTextContent('Next run');
  });

  test('the length input takes its minimum from the server and blocks a shorter window', async () => {
    const user = userEvent.setup();
    renderCard({ ...windowAnswer, minDurationMinutes: 50 }, 'admin');
    const length = await screen.findByLabelText('Length (minutes)');
    expect(length).toHaveAttribute('min', '50');
    await user.clear(length);
    await user.type(length, '49');
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    await user.clear(length);
    await user.type(length, '50');
    expect(screen.getByRole('button', { name: 'Save' })).toBeEnabled();
  });

  test('shows why a save was refused', async () => {
    const user = userEvent.setup();
    renderCard(windowAnswer, 'owner');
    vi.mocked(api.put).mockRejectedValue({ response: { status: 400, data: { error: 'invalid maintenance window' } } });
    await user.click(await screen.findByRole('button', { name: 'Save' }));
    expect(await screen.findByText('invalid maintenance window')).toBeInTheDocument();
  });

  test.each(['viewer', 'developer'])('a %s reads it and cannot change it', async (role) => {
    renderCard(windowAnswer, role);
    await waitFor(() => expect(screen.getByTestId('maintenance-card')).toHaveTextContent('Sunday 02:00 UTC'));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs'));
    await waitFor(() => expect(screen.getByTestId('maintenance-card')).toHaveTextContent('Only an Admin can change'));
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    expect(screen.queryByLabelText('Day')).not.toBeInTheDocument();
  });

  test('shows why the updates last left the database alone', async () => {
    renderCard({ ...windowAnswer, lastSkip: { reason: 'a backup is running', at: '2026-12-06T02:00:00Z' } });
    expect(await screen.findByText(/a backup is running/)).toBeInTheDocument();
  });
});
