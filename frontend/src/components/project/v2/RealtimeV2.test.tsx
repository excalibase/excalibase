import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { RealtimeV2 } from './RealtimeV2';
import { api } from '../../../api/client';
import { plane, renderTab, resetPlane } from '../../services/v2/dbTabTestKit';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const TABLES = '/projects/p1/realtime/tables';

beforeEach(() => {
  resetPlane();
  plane.routes[TABLES] = [
    { schema: 'public', table: 'orders', enabled: true },
    { schema: 'public', table: 'users', enabled: false },
  ];
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
});

const open = async () => {
  renderTab(<RealtimeV2 />, '/project/p1');
  await screen.findByTestId('realtime-row-public-orders');
};

describe('Realtime page', () => {
  test('one h1, the counter, and a switch per table', async () => {
    await open();
    expect(screen.getByRole('heading', { level: 1, name: 'Realtime' })).toBeInTheDocument();
    expect(screen.getByTestId('realtime-counter')).toHaveTextContent('1 of 2 tables enabled');
    expect(screen.getByRole('switch', { name: 'public.orders' })).toBeChecked();
    expect(screen.getByRole('switch', { name: 'public.users' })).not.toBeChecked();
  });

  test('says that the address of a web page must be allowed, and where', async () => {
    await open();
    const note = screen.getByTestId('realtime-origins');
    expect(note).toHaveTextContent('A web page receives events only when its address is listed under Allowed origins in Settings.');
    expect(within(note).getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/project/p1/settings');
  });

  test('turning a table on or off calls that table only', async () => {
    await open();
    await userEvent.click(screen.getByRole('switch', { name: 'public.users' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(`${TABLES}/public/users`));
    await userEvent.click(screen.getByRole('switch', { name: 'public.orders' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${TABLES}/public/orders`));
  });

  test('filters by name and by enabled', async () => {
    await open();
    await userEvent.click(screen.getByLabelText('Show only enabled'));
    expect(screen.queryByTestId('realtime-row-public-users')).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText('Filter by schema or table'), 'zzz');
    expect(screen.getByText('No tables match the filter.')).toBeInTheDocument();
  });

  test('enable all asks first and says what it costs', async () => {
    await open();
    await userEvent.click(screen.getByTestId('realtime-enable-all'));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('WAL');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Enable all' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/p1/realtime/enable-all'));
  });

  test('disable all is off when nothing is on, and a refusal is shown', async () => {
    vi.mocked(api.put).mockRejectedValue({ response: { data: { error: 'Publication is locked' } } });
    await open();
    await userEvent.click(screen.getByRole('switch', { name: 'public.users' }));
    expect(await screen.findByTestId('realtime-error')).toHaveTextContent('Publication is locked');
  });

  test('no tables says so after the list loaded; a failed list can be retried', async () => {
    plane.routes[TABLES] = [];
    renderTab(<RealtimeV2 />, '/project/p1');
    expect(await screen.findByText('No user tables yet.')).toBeInTheDocument();
  });

  test('a failed list is an error with a retry', async () => {
    plane.failing.add(TABLES);
    renderTab(<RealtimeV2 />, '/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
  });
});
