import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AccountSecurityPage } from '../AccountSecurityPage';
import { api } from '../../api/client';
import { UNDO_REVIEW_QUERY_KEY, type UndoReview } from '../../api/account';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const ORG_NAME = 'Acme';

const REVIEW: UndoReview = {
  revertedAt: '2026-12-12T10:00:00Z',
  since: '2026-12-11T20:00:00Z',
  changes: [
    { kind: 'org_access', orgId: 'org-1', orgName: ORG_NAME, subject: 'insider@example.test', at: '2026-12-12T08:00:00Z' },
    { kind: 'policy_edit', orgId: 'org-1', orgName: ORG_NAME, subject: 'readers', at: '2026-12-12T08:05:00Z' },
    { kind: 'member_kept', orgId: 'org-2', orgName: '', subject: 'accomplice@example.test', at: '2026-12-12T08:10:00Z' },
  ],
};

function renderPage(undone: UndoReview | null) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/auth/email-change') return { data: { pending: null } } as never;
    if (url === '/auth/email-change/undone') return { data: { undone } } as never;
    return { data: { enabled: false } } as never;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><MemoryRouter><AccountSecurityPage /></MemoryRouter></QueryClientProvider>);
  return client;
}

describe('UndoReview on the account security page', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists each change the undo kept, with its org, kind and subject', async () => {
    renderPage(REVIEW);
    const review = await screen.findByTestId('undo-review');
    expect(api.get).toHaveBeenCalledWith('/auth/email-change/undone');
    const rows = within(review).getAllByRole('row');
    expect(rows).toHaveLength(REVIEW.changes.length + 1);
    expect(within(rows[1]).getByText('Role or access changed')).toBeInTheDocument();
    expect(within(rows[1]).getByText('insider@example.test')).toBeInTheDocument();
    expect(within(rows[1]).getByText(ORG_NAME)).toBeInTheDocument();
    expect(within(rows[2]).getByText('Policy edited')).toBeInTheDocument();
    expect(within(rows[3]).getByText('Member added, kept as the only owner')).toBeInTheDocument();
    expect(within(rows[3]).getByText('org-2')).toBeInTheDocument();
    expect(review).toHaveTextContent('still in place');
  });

  test('shows nothing when there was no undo, once the answer is in', async () => {
    const client = renderPage(null);
    expect(await screen.findByRole('button', { name: 'Set up two-step sign-in' })).toBeInTheDocument();
    await waitFor(() => expect(client.getQueryState(UNDO_REVIEW_QUERY_KEY)?.status).toBe('success'));
    expect(screen.queryByTestId('undo-review')).not.toBeInTheDocument();
    expect(screen.queryByText('Changes to review')).not.toBeInTheDocument();
  });

  test('shows nothing for an undo that kept nothing', async () => {
    const client = renderPage({ ...REVIEW, changes: [] });
    await waitFor(() => expect(client.getQueryState(UNDO_REVIEW_QUERY_KEY)?.status).toBe('success'));
    expect(screen.queryByTestId('undo-review')).not.toBeInTheDocument();
  });
});
