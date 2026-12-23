import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { OrgProjects } from './OrgProjects';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const ORG = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u-me' };

function show(projects: unknown[]) {
  vi.mocked(api.get).mockImplementation(async () => ({ data: projects }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter><OrgProjects org={ORG as never} canCreate={false} /></MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('OrgProjects status words', () => {
  beforeEach(() => vi.clearAllMocks());

  test('a project in its grace days says so, with its date', async () => {
    show([{ projectId: 'p1', projectName: 'gone', orgId: 'o1', status: 'PENDING_DELETION', deletionDueAt: '2026-12-29T10:00:00Z' }]);
    await waitFor(() => expect(screen.getByText(/Scheduled for deletion · /)).toBeInTheDocument());
    expect(screen.queryByText('PENDING_DELETION')).not.toBeInTheDocument();
  });

  test('a failed project reads Failed, not the raw word', async () => {
    show([{ projectId: 'p2', projectName: 'bad', orgId: 'o1', status: 'FAILED' }]);
    await waitFor(() => expect(screen.getByText('Failed')).toBeInTheDocument());
    expect(screen.queryByText('FAILED')).not.toBeInTheDocument();
  });

  test('an active project reads Active', async () => {
    show([{ projectId: 'p3', projectName: 'ok', orgId: 'o1', status: 'ACTIVE' }]);
    await waitFor(() => expect(screen.getByText('Active')).toBeInTheDocument());
  });
});
