import { beforeEach, describe, test, expect, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { api } from '../../api/client';
import { AccessStep } from './AccessStep';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const LIMITED_ANON = { table: 'app.orders', role: 'anon', select: { filter: { a: { _eq: 1 } }, columns: ['a'] } };
const rules = (...tables: unknown[]) => ({ projectId: 'p1', version: 1, tables, functions: [], functionPermissions: [] }) as never;

const show = (doc?: never, canWrite = true) => render(
  <QueryClientProvider client={new QueryClient()}>
    <MemoryRouter>
      <AccessStep projectId="p1" table={{ schema: 'app', name: 'orders' } as never} canWrite={canWrite} doc={doc} />
    </MemoryRouter>
  </QueryClientProvider>,
);
const saveButton = () => screen.getByRole('button', { name: 'Save access' });

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
});

describe('saving the access in the first steps', () => {
  test('the first visit says what the save opens, and looking at it sends nothing', () => {
    show(rules());
    expect(screen.getByTestId('opens-all-rows').textContent).toBe('After the save anyone, without signing in, can read all rows and all columns of orders.');
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a limited rule that was not loaded yet is not written over', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: rules(LIMITED_ANON) } as never);
    show();
    await userEvent.click(saveButton());
    await waitFor(() => expect(saveButton()).toBeEnabled());
    expect(api.get).toHaveBeenCalled();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('the second of two saves is refused: the reason shows', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: rules() } as never);
    const refusal = Object.assign(new Error('refused'), { response: { status: 507, data: { error: 'disk full' } } });
    vi.mocked(api.put).mockResolvedValueOnce({ data: {} } as never).mockRejectedValueOnce(refusal);
    show(rules());
    await userEvent.click(screen.getByRole('checkbox', { name: /Signed-in/ }));
    await userEvent.click(saveButton());
    expect(await screen.findByRole('alert')).toHaveTextContent('disk full');
    expect(api.put).toHaveBeenCalledTimes(2);
  });

  test('a double click while the rules are being read saves once', async () => {
    let answer: (value: unknown) => void = () => {};
    vi.mocked(api.get).mockReturnValue(new Promise((resolve) => { answer = resolve; }) as never);
    show(rules());
    await userEvent.dblClick(saveButton());
    expect(saveButton()).toBeDisabled();
    expect(api.put).not.toHaveBeenCalled();
    answer({ data: rules() });
    await waitFor(() => expect(api.put).toHaveBeenCalledTimes(1));
    expect(api.get).toHaveBeenCalledTimes(1);
  });

  test('without the right to write there is no button and nothing is announced', () => {
    show(rules(), false);
    expect(screen.queryByTestId('opens-all-rows')).toBeNull();
    expect(screen.queryByRole('button')).toBeNull();
  });
});
