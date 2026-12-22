import { describe, test, expect, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MaintenanceCard } from './MaintenanceCard';
import { INPUT_CLASS, COMPACT_INPUT_CLASS } from './ui/inputStyles';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const project = { projectId: 'p-1', orgId: 'o-1', status: 'ACTIVE' } as DatabaseInstance;

describe('MaintenanceCard fields', () => {
  test('every field uses the shared dark input style, never an unthemed surface', async () => {
    useAuthStore.setState({ user: { id: 'u1', username: 'u', email: 'u@e.test', role: 'platform_admin' }, isAuthenticated: true });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/provision/p-1/maintenance-window') return { data: { window: 'sunday 02:00', durationMinutes: 120, autoMinorVersionUpgrade: true } };
      return { data: [] };
    }) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MaintenanceCard project={project} />
      </QueryClientProvider>,
    );
    const fields = [await screen.findByLabelText('Day'), screen.getByLabelText('Start time (UTC)'), screen.getByLabelText('Length (minutes)')];
    for (const field of fields) {
      expect(field.className).toContain(COMPACT_INPUT_CLASS);
      expect(field.className).not.toContain('surface-primary');
    }
    expect(INPUT_CLASS).toContain('bg-bg-input');
  });

  async function openEditor() {
    useAuthStore.setState({ user: { id: 'u1', username: 'u', email: 'u@e.test', role: 'platform_admin' }, isAuthenticated: true });
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/provision/p-1/maintenance-window') return { data: { window: 'sunday 02:00', durationMinutes: 120, autoMinorVersionUpgrade: true, minDurationMinutes: 50 } };
      return { data: [] };
    }) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MaintenanceCard project={project} />
      </QueryClientProvider>,
    );
    const length = await screen.findByLabelText('Length (minutes)');
    return { length, time: screen.getByLabelText('Start time (UTC)'), save: screen.getByRole('button', { name: 'Save' }) };
  }

  test('a valid window shows no message and Save is on', async () => {
    const { save } = await openEditor();
    expect(save).toBeEnabled();
    expect(screen.queryByTestId('maintenance-problem')).toBeNull();
    expect(save).not.toHaveAttribute('aria-describedby');
  });

  test('a length under the minimum says the minimum and keeps Save off', async () => {
    const { length, save } = await openEditor();
    fireEvent.change(length, { target: { value: '30' } });
    expect(screen.getByTestId('maintenance-problem')).toHaveTextContent('A window needs at least 50 minutes, so an update and its rollback fit.');
    expect(save).toBeDisabled();
    expect(save).toHaveAttribute('aria-describedby', 'maintenance-problem');
  });

  test('a length over a day says the maximum', async () => {
    const { length, save } = await openEditor();
    fireEvent.change(length, { target: { value: '1441' } });
    expect(screen.getByTestId('maintenance-problem')).toHaveTextContent('A window can be at most 1440 minutes.');
    expect(save).toBeDisabled();
  });

  test('a length that is not a whole number says so', async () => {
    const { length } = await openEditor();
    fireEvent.change(length, { target: { value: '60.5' } });
    expect(screen.getByTestId('maintenance-problem')).toHaveTextContent('Length must be a whole number of minutes.');
  });

  test('an empty start time says to choose one', async () => {
    const { time, save } = await openEditor();
    fireEvent.change(time, { target: { value: '' } });
    expect(screen.getByTestId('maintenance-problem')).toHaveTextContent('Choose a start time.');
    expect(save).toBeDisabled();
  });
});
