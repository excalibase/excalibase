import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { BulkGrantPanel } from './BulkGrantPanel';
import { api } from '../../../../api/client';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
HTMLDialogElement.prototype.showModal = HTMLDialogElement.prototype.showModal ?? function showModal(this: HTMLDialogElement) { this.setAttribute('open', ''); };
HTMLDialogElement.prototype.close = HTMLDialogElement.prototype.close ?? function close(this: HTMLDialogElement) { this.removeAttribute('open'); };

const PREVIEW = { count: 123, truncated: true, rows: Array.from({ length: 12 }, (_, i) => ({ orgId: `org-${i}`, ownerId: `u-${i}`, ownerEmail: `owner${i}@example.test` })) };
const PROGRESS = { campaign: 'dec-2026-goodwill', granted: 123, applied: 80, pending: 43, skippedAlready: 0, skippedIneligible: 1, failed: 0, done: true };

const setup = () => render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><BulkGrantPanel /></QueryClientProvider>);

const preview = async () => {
  await userEvent.type(screen.getByLabelText('Accounts created before (UTC date)'), '2026-12-20');
  await userEvent.type(screen.getByLabelText('Campaign key'), 'dec-2026-goodwill');
  await userEvent.click(screen.getByRole('button', { name: 'Preview' }));
  await screen.findByTestId('bulk-preview-count');
};
const fillGrant = async () => {
  await userEvent.type(screen.getByLabelText('Amount per organization (dollars)'), '100');
  await userEvent.type(screen.getByLabelText('Reason'), 'December goodwill credit');
};

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(api.post).mockImplementation((url: string) => Promise.resolve({ data: url.endsWith('/preview') ? PREVIEW : PROGRESS } as never));
});

describe('Grant to many', () => {
  test('Preview posts the filter and shows the count and the first rows only', async () => {
    setup();
    expect(screen.getByRole('button', { name: 'Preview' })).toBeDisabled();
    await preview();
    expect(vi.mocked(api.post)).toHaveBeenCalledWith('/admin/console/credits/bulk-grants/preview',
      { filter: { createdBefore: '2026-12-20T00:00:00Z', excludeGranted: false }, campaign: 'dec-2026-goodwill' });
    expect(screen.getByTestId('bulk-preview-count')).toHaveTextContent('123 organizations match');
    const rows = within(screen.getByRole('region', { name: 'Preview' })).getAllByRole('row');
    expect(rows).toHaveLength(1 + 10);
    expect(screen.getByText('owner0@example.test')).toBeInTheDocument();
    expect(screen.queryByText('owner11@example.test')).toBeNull();
    expect(screen.getByText(/Showing the first 10 of 123/)).toBeInTheDocument();
  });

  test('nothing can be granted before a preview, and an empty audience offers no grant', async () => {
    setup();
    expect(screen.queryByLabelText('Amount per organization (dollars)')).toBeNull();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { count: 0, rows: [], truncated: false } } as never);
    await preview();
    expect(screen.queryByLabelText('Amount per organization (dollars)')).toBeNull();
  });

  test('the grant button names the problem until the key, amount and reason are right', async () => {
    setup();
    await preview();
    const grant = screen.getByRole('button', { name: /Grant to 123 organizations/ });
    expect(grant).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Amount per organization (dollars)'), '1.005');
    expect(screen.getByText(/dollars and cents/)).toBeInTheDocument();
    await userEvent.clear(screen.getByLabelText('Amount per organization (dollars)'));
    await userEvent.type(screen.getByLabelText('Amount per organization (dollars)'), '100');
    expect(screen.getByText(/reason of at least 8/)).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText('Reason'), 'December goodwill credit');
    expect(grant).toBeEnabled();
  });

  test('changing the filter after a preview throws the preview away', async () => {
    setup();
    await preview();
    await userEvent.type(screen.getByLabelText('Campaign key'), 'x');
    expect(screen.queryByTestId('bulk-preview-count')).toBeNull();
    expect(screen.queryByLabelText('Amount per organization (dollars)')).toBeNull();
  });

  test('confirming sends cents, the reason, the campaign and the two-step code, then shows the result', async () => {
    setup();
    await preview();
    await fillGrant();
    await userEvent.click(screen.getByRole('button', { name: /Grant to 123 organizations/ }));
    const dialog = screen.getByRole('dialog', { name: 'Confirm bulk grant', hidden: true });
    await userEvent.type(within(dialog).getByLabelText(/to confirm/), '123');
    await userEvent.type(within(dialog).getByLabelText('Two-step code'), '654321');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Grant credit' }));
    await waitFor(() => expect(screen.getByRole('region', { name: 'Result' })).toBeInTheDocument());
    expect(vi.mocked(api.post)).toHaveBeenLastCalledWith('/admin/console/credits/bulk-grants', {
      filter: { createdBefore: '2026-12-20T00:00:00Z', excludeGranted: false }, amountCents: 10000,
      reason: 'December goodwill credit', campaign: 'dec-2026-goodwill', stepUpCode: '654321',
    });
    const result = screen.getByRole('region', { name: 'Result' });
    expect(result).toHaveTextContent('80 applied now, 43 waiting for terms');
    expect(screen.getByRole('status')).toHaveTextContent('Done');
  });

  test('a refused code keeps the dialog open with the server reason and shows no result', async () => {
    setup();
    await preview();
    await fillGrant();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 403, data: { error: 'a current two-step code is required' } } });
    await userEvent.click(screen.getByRole('button', { name: /Grant to 123 organizations/ }));
    const dialog = screen.getByRole('dialog', { name: 'Confirm bulk grant', hidden: true });
    await userEvent.type(within(dialog).getByLabelText(/to confirm/), '123');
    await userEvent.type(within(dialog).getByLabelText('Two-step code'), '000000');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Grant credit' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('a current two-step code is required');
    expect(screen.queryByRole('region', { name: 'Result' })).toBeNull();
  });

  test('a run that stopped early says so and can be run again', async () => {
    setup();
    await preview();
    await fillGrant();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { ...PROGRESS, done: false, granted: 5000 } } as never);
    await userEvent.click(screen.getByRole('button', { name: /Grant to 123 organizations/ }));
    const dialog = screen.getByRole('dialog', { name: 'Confirm bulk grant', hidden: true });
    await userEvent.type(within(dialog).getByLabelText(/to confirm/), '123');
    await userEvent.type(within(dialog).getByLabelText('Two-step code'), '111111');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Grant credit' }));
    expect(await screen.findByText(/Stopped before the end of the list/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Run again' }));
    expect(screen.getByRole('dialog', { name: 'Confirm bulk grant', hidden: true })).toBeInTheDocument();
  });
});
