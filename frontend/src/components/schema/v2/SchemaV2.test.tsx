import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SchemaV2 } from './SchemaV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));
vi.mock('../SchemaCanvas', () => ({ SchemaCanvas: () => <div data-testid="schema-canvas" /> }));

const TABLES = [
  { name: 'users', schema: 'public', type: 'table', comment: null },
  { name: 'orders', schema: 'public', type: 'table', comment: null },
];
const column = (name: string, over: object = {}) => ({ name, dataType: 'int4', nullable: false, primaryKey: false, unique: false, defaultValue: null, ordinalPosition: 1, comment: null, ...over });
const COLUMNS: Record<string, unknown[]> = {
  users: [column('id', { primaryKey: true }), column('email', { dataType: 'text', nullable: true })],
  orders: [column('id', { primaryKey: true }), column('user_id')],
};
const RELS = [{ constraintName: 'fk_user', sourceTable: 'orders', sourceColumn: 'user_id', targetTable: 'users', targetColumn: 'id', onDelete: 'CASCADE', onUpdate: 'NO ACTION' }];

function fail(status: number, error: string) {
  return Promise.reject({ response: { status, data: { error } } });
}

function renderPage(over: Record<string, () => Promise<unknown>> = {}) {
  vi.mocked(api.get).mockImplementation(((url: string) => {
    if (over[url]) return over[url]();
    if (url === '/schema/p1/tables') return Promise.resolve({ data: TABLES });
    if (url === '/schema/p1/relationships') return Promise.resolve({ data: RELS });
    const match = /tables\/(\w+)\/columns/.exec(url);
    if (match) return Promise.resolve({ data: COLUMNS[match[1]] });
    return Promise.resolve({ data: [] });
  }) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/schema']}>
        <Routes>
          <Route path="/project/:projectId/schema" element={<SchemaV2 />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('SchemaV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows a heading and the diagram by default', async () => {
    renderPage();
    expect(screen.getByRole('heading', { level: 1, name: 'Schema' })).toBeInTheDocument();
    expect(await screen.findByTestId('schema-canvas')).toBeInTheDocument();
  });

  test('the Tables view lists each table with its columns, keys and nullability', async () => {
    renderPage();
    await userEvent.click(await screen.findByRole('tab', { name: 'Tables' }));
    const users = await screen.findByRole('region', { name: 'users' });
    expect(within(users).getByText('email')).toBeInTheDocument();
    expect(within(users).getByText('text')).toBeInTheDocument();
    expect(within(users).getByText('Primary key')).toBeInTheDocument();
    expect(within(users).getByText('Nullable')).toBeInTheDocument();
  });

  test('relationships are listed with their target and delete rule', async () => {
    renderPage();
    await userEvent.click(await screen.findByRole('tab', { name: 'Tables' }));
    const rels = await screen.findByRole('region', { name: 'Relationships' });
    expect(rels).toHaveTextContent('orders.user_id');
    expect(rels).toHaveTextContent('users.id');
    expect(rels).toHaveTextContent('CASCADE');
  });

  test('an empty schema points to the SQL editor', async () => {
    renderPage({ '/schema/p1/tables': () => Promise.resolve({ data: [] }) });
    expect(await screen.findByText('No tables yet.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Open the SQL editor' })).toHaveAttribute('href', '/project/p1/sql');
  });

  test('a table list that fails shows the server reason', async () => {
    renderPage({ '/schema/p1/tables': () => fail(409, 'the database is paused') });
    expect(await screen.findByRole('alert')).toHaveTextContent('the database is paused');
  });

  test('a relationships failure is shown, not dropped', async () => {
    renderPage({ '/schema/p1/relationships': () => fail(500, 'boom') });
    expect(await screen.findByRole('alert')).toHaveTextContent('Relationships');
  });

  test('a columns failure is shown, not dropped', async () => {
    renderPage({ '/schema/p1/tables/users/columns': () => fail(403, 'no access') });
    expect(await screen.findByRole('alert')).toHaveTextContent('no access');
  });

  test('a table name is encoded in the columns path so it cannot redirect the request', async () => {
    const nasty = 'a/../b?x#y';
    renderPage({ '/schema/p1/tables': () => Promise.resolve({ data: [{ name: nasty, schema: 'public', type: 'table', comment: null }] }) });
    await screen.findByRole('heading', { level: 1, name: 'Schema' });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(`/schema/p1/tables/${encodeURIComponent(nasty)}/columns`, expect.anything()));
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('../'))).toBe(false);
  });
});
