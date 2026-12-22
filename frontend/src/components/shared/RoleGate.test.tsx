import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RoleGate } from './RoleGate';
import { api } from '../../api/client';
import { roleAnswers } from '../../test/projectRole';
import { useAuthStore } from '../../stores/auth-store';
import type { Rung } from '../../hooks/useProjectRole';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

function show(role: string, need: Rung) {
  vi.mocked(api.get).mockImplementation(roleAnswers(role) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <RoleGate projectId="p1" need={need} what="pausing the project">
        <button type="button">Pause</button>
        <input aria-label="Name" />
      </RoleGate>
    </QueryClientProvider>,
  );
}

describe('RoleGate', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'dev', email: 'd@x.test', role: 'user' });
  });

  test.each<[string, Rung, boolean]>([
    ['viewer', 'developer', false], ['viewer', 'admin', false], ['viewer', 'owner', false],
    ['developer', 'developer', true], ['developer', 'admin', false],
    ['admin', 'admin', true], ['admin', 'owner', false],
    ['owner', 'developer', true], ['owner', 'admin', true], ['owner', 'owner', true],
  ])('%s against the %s rung: enabled=%s', async (role, need, enabled) => {
    show(role, need);
    if (enabled) {
      await waitFor(() => expect(screen.getByRole('button', { name: 'Pause' })).toBeEnabled());
      expect(screen.getByLabelText('Name')).toBeEnabled();
      expect(screen.queryByTestId('role-reason')).not.toBeInTheDocument();
      return;
    }
    expect(await screen.findByTestId('role-reason')).toHaveTextContent(new RegExp(`needs the ${need[0].toUpperCase()}${need.slice(1)} role`, 'i'));
    expect(screen.getByRole('button', { name: 'Pause' })).toBeDisabled();
    expect(screen.getByLabelText('Name')).toBeDisabled();
  });

  test('nothing is enabled before the role has loaded, and no reason flashes', () => {
    show('owner', 'developer');
    expect(screen.getByRole('button', { name: 'Pause' })).toBeDisabled();
    expect(screen.queryByTestId('role-reason')).not.toBeInTheDocument();
  });

  test('a role that cannot be read turns the controls off and says so', async () => {
    show('owner', 'developer');
    vi.mocked(api.get).mockRejectedValue(new Error('down'));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(<QueryClientProvider client={client}><RoleGate projectId="p2" need="developer" what="saving"><button type="button">Save</button></RoleGate></QueryClientProvider>);
    await waitFor(() => expect(screen.getByText(/couldn't load your role/)).toBeInTheDocument());
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
  });
});
