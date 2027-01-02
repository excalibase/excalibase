import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { ApiAccessView } from './ApiAccessView';
import { plane, renderTab, resetPlane, settle } from '../dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const DOC = {
  projectId: 'p1', version: 2, functions: [], functionPermissions: [],
  tables: [
    { table: 'public.orders', role: 'user', select: { filter: { customer_id: { _eq: 'X-Excalibase-User-Id' } }, columns: '*' }, insert: { check: {}, columns: '*' } },
    { table: 'public.orders', role: 'editor', select: { filter: {}, columns: '*' } },
  ],
};

function open(tables = ['orders', 'customers'].map((name) => ({ name, schema: 'public' }))) {
  plane.routes['/provision/p1/permissions/'] = DOC;
  plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1' };
  plane.routes['/schema/p1/tables/orders/columns'] = [{ name: 'customer_id', dataType: 'uuid', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1 }];
  return renderTab(<ApiAccessView projectId="p1" tables={tables} />);
}

beforeEach(resetPlane);

describe('API access grid', () => {
  test('a row for every table and role: anon, user, and any role the rules name', async () => {
    open();
    await screen.findByRole('checkbox', { name: 'orders anon read' });
    for (const label of ['orders anon read', 'orders user read', 'orders editor read', 'customers anon read', 'customers user read', 'customers editor read']) {
      expect(screen.getByRole('checkbox', { name: label })).toBeInTheDocument();
    }
    expect(screen.getByRole('checkbox', { name: 'orders user insert' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'orders user update' })).not.toBeChecked();
  });

  test('shows the row filter of a read rule, and all rows where there is none', async () => {
    open();
    expect(await screen.findByText('{"customer_id":{"_eq":"X-Excalibase-User-Id"}}')).toBeInTheDocument();
    expect(screen.getAllByText('reads all rows, no filter')).toHaveLength(1);
    expect(screen.getAllByText('no rights')).toHaveLength(4);
  });

  test('Save rules is off until something is ticked, and sends nothing for an untouched custom rule', async () => {
    open();
    const save = await screen.findByRole('button', { name: 'Save rules' });
    expect(save).toBeDisabled();
    const read = screen.getByRole('checkbox', { name: 'orders user read' });
    await userEvent.click(read);
    await userEvent.click(read);
    expect(save).toBeDisabled();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a refused save says why and keeps the ticks, so nothing is lost', async () => {
    open();
    vi.mocked(api.put).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 403, data: { error: 'Not allowed to change rules' } } }));
    await userEvent.click(await screen.findByRole('checkbox', { name: 'customers anon read' }));
    await userEvent.click(screen.getByRole('button', { name: 'Save rules' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Allow all rows' }));
    expect(await screen.findByTestId('api-access-error')).toHaveTextContent('Not allowed to change rules');
    expect(screen.getByRole('checkbox', { name: 'customers anon read' })).toBeChecked();
    expect(screen.getByRole('button', { name: 'Save rules' })).toBeEnabled();
  });

  test('a custom role can be added; a bad or repeated name is refused', async () => {
    open();
    const input = await screen.findByLabelText('New role');
    await userEvent.type(input, 'Bad Name');
    await userEvent.click(screen.getByRole('button', { name: 'Add role' }));
    expect(screen.getByTestId('add-role-error')).toBeInTheDocument();
    await userEvent.clear(input);
    await userEvent.type(input, 'user');
    await userEvent.click(screen.getByRole('button', { name: 'Add role' }));
    expect(screen.getByTestId('add-role-error')).toHaveTextContent('already in the grid');
    await userEvent.clear(input);
    await userEvent.type(input, 'auditor');
    await userEvent.click(screen.getByRole('button', { name: 'Add role' }));
    expect(await screen.findByRole('checkbox', { name: 'orders auditor read' })).toBeInTheDocument();
    expect(screen.queryByTestId('add-role-error')).not.toBeInTheDocument();
  });

  test('the row filter opens the read rule editor', async () => {
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Edit read rule of user on orders' }));
    expect(await screen.findByTestId('sidepanel')).toBeInTheDocument();
  });

  test('no tables says there is nothing to open up', async () => {
    open([]);
    expect(await screen.findByText(/No tables yet/)).toBeInTheDocument();
  });

  test('rules that cannot be read show the error with a retry', async () => {
    plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1' };
    plane.failing.add('/provision/p1/permissions/');
    renderTab(<ApiAccessView projectId="p1" tables={[{ name: 'orders', schema: 'public' }]} />);
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    await settle();
    expect(screen.getByRole('button', { name: 'Try again' })).toBeInTheDocument();
    expect(within(screen.getByRole('alert')).queryByRole('checkbox')).not.toBeInTheDocument();
    await waitFor(() => expect(screen.queryByRole('checkbox')).not.toBeInTheDocument());
  });
});
