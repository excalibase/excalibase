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
  vi.mocked(api.get).mockImplementation(async (url: string) => ({ data: url === '/orgs/o1/members' ? [{ orgId: 'o1', userId: 'u', role: 'owner', email: 'u@x.test', username: 'u' }] : projects }) as never);
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter><OrgDangerZone org={ORG} /></MemoryRouter></QueryClientProvider>);
}

beforeEach(() => vi.clearAllMocks());

describe('OrgDangerZone', () => {
  test('a live project is listed under delete first and blocks', async () => {
    renderZone([
      { projectId: 'p1', projectName: 'live', orgId: 'o1', status: 'ACTIVE' },
      { projectId: 'p3', projectName: 'theirs', orgId: 'o2', status: 'ACTIVE' },
    ]);
    expect(await screen.findByText(/Delete these first:/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'live' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'theirs' })).not.toBeInTheDocument();
    expect(screen.queryByText(/Already deleted/)).not.toBeInTheDocument();
    expect(screen.getByLabelText(/Type Acme to confirm/)).toBeDisabled();
  });

  test('a project in its grace is listed apart with its date and still blocks', async () => {
    renderZone([
      { projectId: 'p1', projectName: 'live', orgId: 'o1', status: 'ACTIVE' },
      { projectId: 'p2', projectName: 'gone', orgId: 'o1', status: 'PENDING_DELETION', deletionDueAt: '2026-12-29T10:00:00Z' },
    ]);
    const waiting = await screen.findByTestId('org-delete-waiting');
    expect(waiting).toHaveTextContent('Already deleted, removed for good on');
    expect(waiting).toHaveTextContent('gone');
    expect(waiting).toHaveTextContent(/2026/);
    expect(waiting).toHaveTextContent('you can delete this organization after');
    expect(screen.getByTestId('org-delete-first')).not.toHaveTextContent('gone');
    expect(screen.getByTestId('org-delete-first')).toHaveTextContent('live');
    expect(screen.getByLabelText(/Type Acme to confirm/)).toBeDisabled();
  });

  test('only projects in their grace: no delete-first list, still blocked, with the date', async () => {
    renderZone([{ projectId: 'p2', projectName: 'gone', orgId: 'o1', status: 'PENDING_DELETION', deletionDueAt: '2026-12-29T10:00:00Z' }]);
    expect(await screen.findByTestId('org-delete-waiting')).toHaveTextContent('1 project being deleted');
    expect(screen.queryByTestId('org-delete-first')).toBeNull();
    expect(screen.getByLabelText(/Type Acme to confirm/)).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Delete organization' })).toBeDisabled();
  });

  test('a project in its grace without a date is still listed and blocks', async () => {
    renderZone([{ projectId: 'p2', projectName: 'gone', orgId: 'o1', status: 'DELETING' }]);
    expect(await screen.findByTestId('org-delete-waiting')).toHaveTextContent('gone');
    expect(screen.getByLabelText(/Type Acme to confirm/)).toBeDisabled();
  });

  test('nothing listed: the button follows the typed name', async () => {
    renderZone([{ projectId: 'p3', projectName: 'theirs', orgId: 'o2', status: 'ACTIVE' }]);
    const input = await screen.findByLabelText(/Type Acme to confirm/);
    await waitFor(() => expect(input).toBeEnabled());
    expect(screen.queryByTestId('org-delete-first')).toBeNull();
    expect(screen.queryByTestId('org-delete-waiting')).toBeNull();
    expect(screen.getByRole('button', { name: 'Delete organization' })).toBeDisabled();
    await userEvent.type(input, 'Acme');
    expect(screen.getByRole('button', { name: 'Delete organization' })).toBeEnabled();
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
