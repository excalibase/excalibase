import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within, fireEvent } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import type { AxiosRequestConfig } from 'axios';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AccountSecurityPage } from '../AccountSecurityPage';
import { api } from '../../api/client';
import { undoReviewQueryKey, type UndoReview } from '../../api/account';

vi.mock('../../components/account/DeleteAccountSection', () => ({ DeleteAccountSection: () => null }));
vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const ORG_NAME = 'Acme';

const UNDONE_URL = '/auth/email-change/undone';
const LOAD_FAILED = 'Could not load the changes to review.';

const REVIEW: UndoReview = {
  revertedAt: '2026-12-12T10:00:00Z',
  since: '2026-12-11T20:00:00Z',
  total: 3,
  counts: { org_access: 1, policy_edit: 1, member_kept: 1 },
  offset: 0,
  limit: 50,
  changes: [
    { kind: 'org_access', orgId: 'org-1', orgName: ORG_NAME, subject: 'insider@example.test', at: '2026-12-12T08:00:00Z' },
    { kind: 'policy_edit', orgId: 'org-1', orgName: ORG_NAME, subject: 'readers', at: '2026-12-12T08:05:00Z' },
    { kind: 'member_kept', orgId: 'org-2', orgName: '', subject: 'accomplice@example.test', at: '2026-12-12T08:10:00Z' },
  ],
};

type UndoneAnswer = UndoReview | null | ((offset: number) => UndoReview | null);

function renderPage(undone: UndoneAnswer) {
  vi.mocked(api.get).mockImplementation(async (url: string, config?: AxiosRequestConfig) => {
    if (url === '/auth/email-change') return { data: { pending: null } } as never;
    if (url === UNDONE_URL) {
      const offset = (config?.params as { offset?: number } | undefined)?.offset ?? 0;
      const answer = typeof undone === 'function' ? undone(offset) : undone;
      return { data: { undone: answer } } as never;
    }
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
    expect(api.get).toHaveBeenCalledWith(UNDONE_URL, { params: { offset: 0, limit: 50 } });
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
    await waitFor(() => expect(client.getQueryState(undoReviewQueryKey(0))?.status).toBe('success'));
    expect(screen.queryByTestId('undo-review')).not.toBeInTheDocument();
    expect(screen.queryByText('Changes to review')).not.toBeInTheDocument();
  });

  test('shows nothing for an undo that kept nothing', async () => {
    const client = renderPage({ ...REVIEW, total: 0, counts: {}, changes: [] });
    await waitFor(() => expect(client.getQueryState(undoReviewQueryKey(0))?.status).toBe('success'));
    expect(screen.queryByTestId('undo-review')).not.toBeInTheDocument();
  });

  test('says the list could not be loaded, and loads it again on retry', async () => {
    let failing = true;
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === '/auth/email-change') return { data: { pending: null } } as never;
      if (url === UNDONE_URL) {
        if (failing) throw new Error('server error');
        return { data: { undone: REVIEW } } as never;
      }
      return { data: { enabled: false } } as never;
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(<QueryClientProvider client={client}><MemoryRouter><AccountSecurityPage /></MemoryRouter></QueryClientProvider>);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(LOAD_FAILED);
    expect(screen.queryByTestId('undo-review')).not.toBeInTheDocument();
    failing = false;
    fireEvent.click(within(alert).getByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('undo-review')).toBeInTheDocument();
    expect(screen.queryByText(LOAD_FAILED)).not.toBeInTheDocument();
  });

  test('shows the total and pages through a long list', async () => {
    const page = (offset: number): UndoReview => ({
      ...REVIEW,
      total: 120,
      offset,
      changes: Array.from({ length: Math.min(50, 120 - offset) }, (_, i) => ({
        kind: 'policy_edit' as const, orgId: 'org-1', orgName: ORG_NAME, subject: `policy-${offset + i}`, at: '2026-12-12T08:00:00Z',
      })),
    });
    renderPage(page);
    const review = await screen.findByTestId('undo-review');
    expect(review).toHaveTextContent('Showing 1–50 of 120 changes');
    expect(within(review).getByRole('button', { name: 'Previous' })).toBeDisabled();
    fireEvent.click(within(review).getByRole('button', { name: 'Next' }));
    expect(await within(review).findByText('policy-50')).toBeInTheDocument();
    expect(api.get).toHaveBeenCalledWith(UNDONE_URL, { params: { offset: 50, limit: 50 } });
    expect(review).toHaveTextContent('Showing 51–100 of 120 changes');
    fireEvent.click(within(review).getByRole('button', { name: 'Next' }));
    expect(await within(review).findByText('policy-100')).toBeInTheDocument();
    expect(review).toHaveTextContent('Showing 101–120 of 120 changes');
    expect(within(review).getByRole('button', { name: 'Next' })).toBeDisabled();
  });

  test('a list that fits on one page shows its total and no paging', async () => {
    renderPage(REVIEW);
    const review = await screen.findByTestId('undo-review');
    expect(review).toHaveTextContent('3 changes');
    expect(within(review).queryByRole('button', { name: 'Next' })).not.toBeInTheDocument();
  });
});
