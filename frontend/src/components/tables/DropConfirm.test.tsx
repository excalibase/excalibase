import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DropConfirm } from './DropConfirm';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { post: vi.fn() } }));

const COLUMN = { type: 'column' as const, name: 'note' };

function renderConfirm(target = COLUMN, onConfirm = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <DropConfirm projectId="p1" table="orders" target={target} onClose={vi.fn()} onConfirm={onConfirm} loading={false} />
    </QueryClientProvider>,
  );
  return onConfirm;
}

function answer(data: unknown) {
  vi.mocked(api.post).mockResolvedValue({ data } as never);
}

beforeEach(() => vi.clearAllMocks());

describe('DropConfirm', () => {
  test('asks what the drop breaks before it can be confirmed, and shows progress', async () => {
    vi.mocked(api.post).mockReturnValue(new Promise(() => undefined) as never);
    renderConfirm();
    expect(await screen.findByRole('status')).toHaveTextContent(/checking/i);
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
    expect(api.post).toHaveBeenCalledWith('/schema/p1/api-impact', { changes: [{ op: 'drop_column', table: 'orders', column: 'note' }] });
  });

  test('a breaking change cannot be confirmed until the warning is acknowledged', async () => {
    answer({ breaking: true, checked: true, advice: [{ code: 'api_column_dropped', severity: 'breaking', statement: 1, message: 'orders.note is read by the API', graphql: ['orders.note'] }] });
    const onConfirm = renderConfirm();
    const user = userEvent.setup();
    expect(await screen.findByText(/will break your api/i)).toBeInTheDocument();
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
    await user.click(screen.getByRole('checkbox', { name: /break/i }));
    await user.click(screen.getByTestId('modal-confirm'));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  test('a check that could not be made says so and also needs an acknowledgement', async () => {
    answer({ breaking: false, checked: false, advice: [{ code: 'api_unavailable', severity: 'note', statement: 0, message: 'The schema could not be read' }] });
    const onConfirm = renderConfirm();
    const user = userEvent.setup();
    expect(await screen.findByText(/couldn.t check/i)).toBeInTheDocument();
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
    await user.click(screen.getByRole('checkbox', { name: /not been checked/i }));
    await user.click(screen.getByTestId('modal-confirm'));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  test('a failed call is a check that could not be made, never a safe one', async () => {
    vi.mocked(api.post).mockRejectedValue(new Error('network'));
    renderConfirm();
    expect(await screen.findByText(/couldn.t check/i)).toBeInTheDocument();
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
  });

  test('a change that breaks nothing confirms without an acknowledgement', async () => {
    answer({ breaking: false, checked: true, advice: [] });
    const onConfirm = renderConfirm();
    const user = userEvent.setup();
    expect(await screen.findByText(/no graphql field or rest endpoint breaks/i)).toBeInTheDocument();
    await waitFor(() => expect(screen.getByTestId('modal-confirm')).toBeEnabled());
    await user.click(screen.getByTestId('modal-confirm'));
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  test('dropping a table asks about the table and still demands its name', async () => {
    answer({ breaking: false, checked: true, advice: [] });
    renderConfirm({ type: 'table', name: 'orders' } as never);
    const user = userEvent.setup();
    await screen.findByText(/no graphql field or rest endpoint breaks/i);
    expect(api.post).toHaveBeenCalledWith('/schema/p1/api-impact', { changes: [{ op: 'drop_table', table: 'orders' }] });
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
    await user.type(screen.getByTestId('confirm-input'), 'orders');
    expect(screen.getByTestId('modal-confirm')).toBeEnabled();
  });

  test('an acknowledgement does not carry over to the next drop', async () => {
    answer({ breaking: true, checked: true, advice: [] });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = (name: string) => (
      <QueryClientProvider client={client}>
        <DropConfirm projectId="p1" table="orders" target={{ type: 'column', name }} onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />
      </QueryClientProvider>
    );
    const { rerender } = render(view('note'));
    const user = userEvent.setup();
    await user.click(await screen.findByRole('checkbox', { name: /break/i }));
    expect(screen.getByTestId('modal-confirm')).toBeEnabled();
    rerender(view('total'));
    await screen.findByRole('checkbox', { name: /break/i });
    expect(screen.getByRole('checkbox', { name: /break/i })).not.toBeChecked();
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
  });

  test('the answer for one column is never taken for another', async () => {
    vi.mocked(api.post).mockImplementation(((_url: string, body: { changes: { column?: string }[] }) =>
      body.changes[0].column === 'note'
        ? Promise.resolve({ data: { breaking: false, checked: true, advice: [] } })
        : new Promise(() => undefined)) as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = (name: string) => (
      <QueryClientProvider client={client}>
        <DropConfirm projectId="p1" table="orders" target={{ type: 'column', name }} onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />
      </QueryClientProvider>
    );
    const { rerender } = render(view('note'));
    expect(await screen.findByText(/no graphql field or rest endpoint breaks/i)).toBeInTheDocument();
    rerender(view('total'));
    expect(screen.queryByText(/no graphql field or rest endpoint breaks/i)).not.toBeInTheDocument();
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
  });

  test('deleting a row asks nothing: a row is not part of the API shape', async () => {
    renderConfirm({ type: 'row', name: '5', pkCol: 'id' } as never);
    expect(screen.getByTestId('modal-confirm')).toBeEnabled();
    expect(api.post).not.toHaveBeenCalled();
  });
});
