import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { Link, MemoryRouter, Route, Routes } from 'react-router-dom';
import { SqlEditorV2 } from './SqlEditorV2';
import { api } from '../../../api/client';
import { editorText, typeIntoEditor } from '../../../test/codemirror';
import { useAuthStore } from '../../../stores/auth-store';
import { sqlTabsKey } from '../../../utils/sqlEditorStorage';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

interface World {
  role?: string;
  roleFails?: boolean;
  tables?: unknown;
  databaseType?: string;
}

function renderPage({ role = 'developer', roleFails = false, tables, databaseType = 'POSTGRESQL' }: World = {}, path = '/project/p1/sql') {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url.startsWith('/provision/')) return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1', databaseType, status: 'ACTIVE' } } as never);
    if (url === '/orgs' && roleFails) return Promise.reject(new Error('boom'));
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Acme', role }] } as never);
    if (url === '/schema/p1/tables') {
      if (tables === 'fail') return Promise.reject({ response: { status: 409, data: { error: 'the database is paused' } } });
      return Promise.resolve({ data: tables ?? [{ name: 'users', schema: 'public', type: 'table', comment: null }] } as never);
    }
    return Promise.resolve({ data: [] } as never);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route path="/project/:projectId/sql" element={<><Link to="/project/p2/sql">other project</Link><SqlEditorV2 /></>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const run = () => screen.getByRole('button', { name: /^Run/ });

describe('SqlEditorV2', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
  });

  test('has a page heading and a labelled editor', async () => {
    const { container } = renderPage();
    expect(screen.getByRole('heading', { level: 1, name: 'SQL editor' })).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'users' })).toBeInTheDocument();
    expect(container.querySelector('.cm-content')).toHaveAttribute('aria-label', 'SQL query');
  });

  test('picking a table writes a select for it into the editor', async () => {
    const { container } = renderPage();
    await userEvent.click(await screen.findByRole('button', { name: 'users' }));
    expect(editorText(container)).toBe('SELECT * FROM "users" LIMIT 100;');
  });

  test('a MySQL project quotes names with backticks', async () => {
    const { container } = renderPage({ databaseType: 'MYSQL' });
    await userEvent.click(await screen.findByRole('button', { name: 'users' }));
    expect(editorText(container)).toBe('SELECT * FROM `users` LIMIT 100;');
  });

  test('a table list that cannot load shows the server reason', async () => {
    renderPage({ tables: 'fail' });
    expect(await screen.findByRole('alert')).toHaveTextContent('the database is paused');
  });

  test('a project with no tables says so', async () => {
    renderPage({ tables: [] });
    expect(await screen.findByText('No tables yet.')).toBeInTheDocument();
  });

  test('runs the query and shows the rows', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { columns: [{ name: 'id', dataType: 'INT4' }], rows: [[1], [2]] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'SELECT id FROM users');
    await userEvent.click(run());
    expect(await screen.findByText('2 rows')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/schema/p1/query', { query: 'SELECT id FROM users' });
  });

  test("a refused run shows the server's reason", async () => {
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'project is not running' } } });
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'SELECT 1');
    await userEvent.click(run());
    expect(await screen.findByTestId('query-error')).toHaveTextContent('project is not running');
  });

  test('a viewer cannot run SQL and is told why', async () => {
    renderPage({ role: 'viewer' });
    expect(await screen.findByTestId('sql-readonly')).toHaveTextContent(/Viewer/);
    expect(run()).toBeDisabled();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a developer sees no read-only note', async () => {
    renderPage({ role: 'developer' });
    await waitFor(() => expect(run()).toBeEnabled());
    expect(screen.queryByTestId('sql-readonly')).not.toBeInTheDocument();
  });

  test('history keeps what ran and loads it back', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { columns: [], rows: [] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'SELECT 7');
    await userEvent.click(run());
    const history = screen.getByRole('region', { name: 'History' });
    await userEvent.click(await within(history).findByRole('button', { name: 'SELECT 7' }));
    expect(editorText(container)).toBe('SELECT 7');
    await userEvent.click(within(history).getByRole('button', { name: 'Clear history' }));
    expect(within(history).queryByRole('button', { name: 'SELECT 7' })).not.toBeInTheDocument();
  });

  test('query tabs are a tab list that can grow and shrink', async () => {
    renderPage();
    const list = screen.getByRole('tablist', { name: 'Queries' });
    expect(within(list).getAllByRole('tab')).toHaveLength(1);
    await userEvent.click(screen.getByRole('button', { name: 'New query' }));
    expect(within(list).getAllByRole('tab')).toHaveLength(2);
    expect(within(list).getByRole('tab', { selected: true })).toHaveTextContent('Query 2');
    await userEvent.click(screen.getByRole('button', { name: 'Close Query 2' }));
    expect(within(list).getAllByRole('tab')).toHaveLength(1);
  });

  test('a role that cannot be read says so instead of calling the person a Viewer, and Run stays off', async () => {
    renderPage({ roleFails: true });
    const note = await screen.findByTestId('sql-readonly');
    expect(note).toHaveTextContent("couldn't load your role");
    expect(note).not.toHaveTextContent('Viewer');
    expect(run()).toBeDisabled();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('tabs are saved under the person and the project, and another project starts clean', async () => {
    const first = renderPage({}, '/project/p1/sql');
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(first.container, 'SELECT mine');
    await userEvent.click(screen.getByRole('button', { name: 'New query' }));
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1'))).toContain('SELECT mine');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).toBeNull();
    first.unmount();
    const second = renderPage({}, '/project/p2/sql');
    await waitFor(() => expect(run()).toBeEnabled());
    expect(editorText(second.container)).toBe('SELECT * FROM users;');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).toBeNull();
  });

  test("another person does not see the previous person's tabs", async () => {
    localStorage.setItem(sqlTabsKey('u1', 'p1'), JSON.stringify([{ id: '1', title: 'Query 1', content: 'SELECT private', result: null }]));
    useAuthStore.getState().setAuth({ id: 'u2', username: 'b', email: 'b@x.test', role: 'user' });
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    expect(editorText(container)).toBe('SELECT * FROM users;');
  });

  test('the page has its own test id', async () => {
    renderPage();
    expect(await screen.findByTestId('sql-editor-v2-page')).toBeInTheDocument();
  });

  test('moving to another project in place swaps the tabs, and never writes one project into the other', async () => {
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'SELECT only_p1');
    await userEvent.click(screen.getByRole('link', { name: 'other project' }));
    await waitFor(() => expect(editorText(container)).toBe('SELECT * FROM users;'));
    typeIntoEditor(container, 'SELECT only_p2');
    await userEvent.click(screen.getByRole('button', { name: 'New query' }));
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).toContain('only_p2');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).not.toContain('only_p1');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1')) ?? '').not.toContain('only_p2');
  });
});
