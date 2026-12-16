import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { OrgDangerZone } from './OrgDangerZone';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), delete: vi.fn() } }));

const ORG = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u' };

function renderZone(projects: unknown[]) {
  vi.mocked(api.get).mockImplementation(async () => ({ data: projects }) as never);
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter><OrgDangerZone org={ORG} /></MemoryRouter></QueryClientProvider>);
}

beforeEach(() => vi.clearAllMocks());

describe('OrgDangerZone', () => {
  test('a project on its way out no longer blocks, a live one does, and the count is right', async () => {
    renderZone([
      { projectId: 'p1', projectName: 'live', orgId: 'o1', status: 'ACTIVE' },
      { projectId: 'p2', projectName: 'gone', orgId: 'o1', status: 'PENDING_DELETION' },
      { projectId: 'p3', projectName: 'theirs', orgId: 'o2', status: 'ACTIVE' },
    ]);
    expect(await screen.findByText(/It still has 1 project:/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'live' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'gone' })).not.toBeInTheDocument();
    expect(screen.getByLabelText(/Type Acme to confirm/)).toBeDisabled();
  });

  test('nothing is armed before the project list has loaded', () => {
    vi.mocked(api.get).mockImplementation(() => new Promise(() => {}));
    render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><OrgDangerZone org={ORG} /></MemoryRouter></QueryClientProvider>);
    expect(screen.getByRole('button', { name: 'Delete organization' })).toBeDisabled();
  });

  test('typing the name before the project list has loaded arms nothing', async () => {
    vi.mocked(api.get).mockImplementation(() => new Promise(() => {}));
    render(<QueryClientProvider client={new QueryClient()}><MemoryRouter><OrgDangerZone org={ORG} /></MemoryRouter></QueryClientProvider>);
    await userEvent.type(screen.getByLabelText(/Type Acme to confirm/), 'Acme');
    expect(screen.getByRole('button', { name: 'Delete organization' })).toBeDisabled();
  });

  test('the name must match exactly, case and all', async () => {
    renderZone([]);
    const zone = within(await screen.findByRole('region', { name: 'Danger zone' }));
    await waitFor(() => expect(zone.getByLabelText(/Type Acme/)).toBeEnabled());
    await userEvent.type(zone.getByLabelText(/Type Acme/), 'acme');
    expect(zone.getByRole('button', { name: 'Delete organization' })).toBeDisabled();
    expect(api.delete).not.toHaveBeenCalled();
  });
});
