import { beforeEach, describe, test, expect, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { api } from '../../api/client';
import { AccessStep } from './AccessStep';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const ANON = { table: 'public.orders', role: 'anon', select: { filter: {}, columns: '*' } };
const LIMITED = { table: 'public.orders', role: 'user', select: { filter: { a: { _eq: 1 } }, columns: ['a'] } };
const rules = (tables: unknown[]) => ({ projectId: 'p1', version: 1, tables, functions: [], functionPermissions: [] }) as never;

const show = (tables: unknown[]) => render(
  <QueryClientProvider client={new QueryClient()}>
    <MemoryRouter>
      <AccessStep projectId="p1" table={{ schema: 'public', name: 'orders' } as never} canWrite doc={rules(tables)} />
    </MemoryRouter>
  </QueryClientProvider>,
);
const tickSignedIn = () => userEvent.click(screen.getByRole('checkbox', { name: /Signed-in users/ }));
const saveAccess = async () => {
  await userEvent.click(screen.getByRole('button', { name: 'Save access' }));
  await waitFor(() => expect(vi.mocked(api.get).mock.calls.length + vi.mocked(api.put).mock.calls.length).toBeGreaterThan(0));
  await waitFor(() => expect(screen.getByRole('button', { name: 'Save access' })).toBeEnabled());
};

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
});

// EXC-1616: this step gives a read over all rows; it says so beside its button, with no more clicks.
describe('AccessStep', () => {
  test('names the table and the role that can read all rows before the save', async () => {
    show([ANON]);
    expect(screen.queryByTestId('opens-all-rows')).not.toBeInTheDocument();
    await tickSignedIn();
    expect(screen.getByTestId('opens-all-rows')).toHaveTextContent('After the save every signed-in user can read all rows and all columns of orders.');
  });

  test('names both roles when both can read', async () => {
    show([]);
    await tickSignedIn();
    expect(screen.getByTestId('opens-all-rows')).toHaveTextContent('After the save anyone, without signing in, and every signed-in user can read all rows and all columns of orders.');
  });

  test('a filter saved elsewhere since the page was read is not written over', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: rules([ANON, LIMITED]) } as never);
    show([ANON]);
    await tickSignedIn();
    await saveAccess();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('the rules cannot be read: nothing is sent', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('down'));
    show([ANON]);
    await tickSignedIn();
    await saveAccess();
    expect(api.put).not.toHaveBeenCalled();
    expect(screen.getByRole('alert')).toBeInTheDocument();
  });

  test('nothing changed elsewhere: the right is saved', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: rules([ANON]) } as never);
    show([ANON]);
    await tickSignedIn();
    await saveAccess();
    expect(api.put).toHaveBeenCalledTimes(1);
  });
});
