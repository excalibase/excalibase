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
  features?: Record<string, boolean>;
}

function renderPage({ role = 'developer', roleFails = false, tables, databaseType = 'POSTGRESQL', features = {} }: World = {}, path = '/project/p1/sql') {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url.startsWith('/provision/')) return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1', databaseType, status: 'ACTIVE' } } as never);
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features } } as never);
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

const run = () => screen.getByRole('button', { name: /^Run\s*Ctrl/ });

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

  test('Ctrl+Enter in the editor runs the query and adds no line', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { columns: [{ name: 'id', dataType: 'INT4' }], rows: [[1]] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'SELECT id FROM users');
    await userEvent.click(container.querySelector('.cm-content') as HTMLElement);
    await userEvent.keyboard('{Control>}{Enter}{/Control}');
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/schema/p1/query', { query: 'SELECT id FROM users' }));
    expect(editorText(container)).toBe('SELECT id FROM users');
  });

  test('a MySQL project quotes names with backticks', async () => {
    const { container } = renderPage({ databaseType: 'MYSQL' });
    await userEvent.click(await screen.findByRole('button', { name: 'users' }));
    expect(editorText(container)).toBe('SELECT * FROM `users` LIMIT 100;');
  });

  test('the MySQL dialect note is marked Alpha', async () => {
    renderPage({ databaseType: 'MYSQL' });
    await screen.findByRole('button', { name: 'users' });
    expect(screen.getByTestId('sql-dialect').parentElement).toHaveTextContent(/MySQL\s*Alpha/);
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
    expect(editorText(second.container)).toBe('SELECT now();');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).toBeNull();
  });

  test("another person does not see the previous person's tabs", async () => {
    localStorage.setItem(sqlTabsKey('u1', 'p1'), JSON.stringify([{ id: '1', title: 'Query 1', content: 'SELECT private', result: null }]));
    useAuthStore.getState().setAuth({ id: 'u2', username: 'b', email: 'b@x.test', role: 'user' });
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    expect(editorText(container)).toBe('SELECT now();');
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
    await waitFor(() => expect(editorText(container)).toBe('SELECT now();'));
    typeIntoEditor(container, 'SELECT only_p2');
    await userEvent.click(screen.getByRole('button', { name: 'New query' }));
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).toContain('only_p2');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p2'))).not.toContain('only_p1');
    expect(localStorage.getItem(sqlTabsKey('u1', 'p1')) ?? '').not.toContain('only_p2');
  });
});

// EXC-933: DDL is read for what it would lock or break before it runs. Advisory: the original can still run.
describe('SqlEditorV2 migration advice', () => {
  const lockyIndex = 'CREATE INDEX i ON users (a)';
  const safeIndex = 'CREATE INDEX CONCURRENTLY i ON users (a)';
  const advice = {
    advice: [{ code: 'index_locks_writes', severity: 'lock', message: 'CREATE INDEX blocks writes on the table.', statement: 1, safeSql: safeIndex, runOutsideTransaction: true }],
    safeQuery: safeIndex,
  };

  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
  });

  async function runLocky() {
    const view = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(view.container, lockyIndex);
    await userEvent.click(run());
    return view;
  }

  test('holds a risky statement, shows why, and runs nothing yet', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: advice } as never);
    await runLocky();
    expect(await screen.findByTestId('sql-advice')).toHaveTextContent('CREATE INDEX blocks writes on the table.');
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(api.post).toHaveBeenCalledWith('/schema/p1/check', { query: lockyIndex });
  });

  test('"Use the safe version" puts it in the editor without running it', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: advice } as never);
    const { container } = await runLocky();
    await userEvent.click(await screen.findByRole('button', { name: 'Use the safe version' }));
    expect(editorText(container)).toBe(safeIndex);
    expect(screen.queryByTestId('sql-advice')).not.toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  test('"Run anyway" runs the original', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: advice } as never)
      .mockResolvedValueOnce({ data: { command: 'EXEC', affectedRows: 0 } } as never);
    await runLocky();
    await userEvent.click(await screen.findByRole('button', { name: 'Run anyway' }));
    expect(await screen.findByTestId('query-success')).toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/schema/p1/query', { query: lockyIndex });
  });

  test('a safe statement runs at once', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: {} } as never)
      .mockResolvedValueOnce({ data: { command: 'EXEC', affectedRows: 0 } } as never);
    await runLocky();
    expect(await screen.findByTestId('query-success')).toBeInTheDocument();
    expect(screen.queryByTestId('sql-advice')).not.toBeInTheDocument();
  });

  test('a check that cannot be made does not stop the run', async () => {
    vi.mocked(api.post)
      .mockRejectedValueOnce(new Error('boom'))
      .mockResolvedValueOnce({ data: { command: 'EXEC', affectedRows: 0 } } as never);
    await runLocky();
    expect(await screen.findByTestId('query-success')).toBeInTheDocument();
  });

  test('a read is never checked', async () => {
    vi.mocked(api.post).mockResolvedValueOnce({ data: { columns: [], rows: [] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'SELECT 1');
    await userEvent.click(run());
    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(1));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/query', { query: 'SELECT 1' });
  });

  test('the safe CONCURRENTLY statement runs outside a transaction, through the DDL route', async () => {
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: { advice: [] } } as never)
      .mockResolvedValueOnce({ data: { success: true, updateCount: 0 } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, safeIndex);
    await userEvent.click(run());
    expect(await screen.findByTestId('query-success')).toBeInTheDocument();
    expect(api.post).toHaveBeenLastCalledWith('/schema/p1/ddl', { sql: safeIndex });
  });

  test('a SELECT that only mentions concurrently in a literal runs through the SQL route', async () => {
    const select = "SELECT * FROM notes WHERE body LIKE '%concurrently%'";
    vi.mocked(api.post).mockResolvedValueOnce({ data: { columns: [], rows: [] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, select);
    await userEvent.click(run());
    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(1));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/query', { query: select });
  });

  test('a statement that must run on its own says so, and a script holding it offers no safe version', async () => {
    const script = 'CREATE INDEX i ON users (a);\nCREATE TABLE u (id int);';
    vi.mocked(api.post).mockResolvedValueOnce({ data: { advice: [{ ...advice.advice[0] }] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, script);
    await userEvent.click(run());
    const panel = await screen.findByTestId('sql-advice');
    expect(within(panel).getByTestId('sql-advice-own-run')).toHaveTextContent(`Run on its own, outside a transaction: ${safeIndex}`);
    expect(within(panel).getByRole('button', { name: 'Run anyway' })).toBeInTheDocument();
    expect(within(panel).queryByRole('button', { name: 'Use the safe version' })).not.toBeInTheDocument();
  });

  test('lists the GraphQL fields and REST endpoints a change breaks', async () => {
    const apiAdvice = { advice: [{ code: 'api_column_dropped', severity: 'breaking', message: 'Column orders.note is dropped.', statement: 0, graphql: ['PublicOrders.note'], rest: ['GET /api/v1/orders?select=note'] }] };
    vi.mocked(api.post).mockResolvedValueOnce({ data: apiAdvice } as never);
    await runLocky();
    const panel = await screen.findByTestId('sql-advice');
    expect(panel).toHaveTextContent('PublicOrders.note');
    expect(panel).toHaveTextContent('GET /api/v1/orders?select=note');
  });

  test('a note alone does not hold the run', async () => {
    const noteOnly = { advice: [{ code: 'api_unchecked', severity: 'note', message: 'Not checked against the API: DO.', statement: 0 }] };
    vi.mocked(api.post)
      .mockResolvedValueOnce({ data: noteOnly } as never)
      .mockResolvedValueOnce({ data: { command: 'EXEC', rows: [], columns: [] } } as never);
    await runLocky();
    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId('sql-advice')).not.toBeInTheDocument();
  });
});

// EXC-935: batched backfills are offered to Developers while the feature is on.
describe('SqlEditorV2 backfills', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
  });

  test('the panel is there for a Developer', async () => {
    renderPage({});
    expect(await screen.findByTestId('backfill-panel')).toBeInTheDocument();
  });


  test('a Viewer never sees it', async () => {
    renderPage({ role: 'viewer' });
    expect(await screen.findByTestId('sql-readonly')).toBeInTheDocument();
    expect(screen.queryByTestId('backfill-panel')).not.toBeInTheDocument();
  });
});

// EXC-973: the advice for a bulk UPDATE offers the batched backfill, prefilled; the user confirms.
describe('SqlEditorV2 backfill offer', () => {
  const update = 'UPDATE users SET a = 1';
  const bulkAdvice = {
    advice: [{ code: 'bulk_write_locks_rows', severity: 'lock', message: 'Run it as a batched backfill.', statement: 1, backfill: { sql: update, batchSize: 1000, pauseMs: 0 } }],
  };

  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
  });

  async function runUpdate(features: Record<string, boolean>) {
    const view = renderPage({ features });
    const runSql = () => screen.getByRole('button', { name: /^Run\s*Ctrl/ });
    await waitFor(() => expect(runSql()).toBeEnabled());
    typeIntoEditor(view.container, update);
    vi.mocked(api.post).mockResolvedValueOnce({ data: bulkAdvice } as never);
    await userEvent.click(runSql());
    return screen.findByTestId('sql-advice');
  }

  test('the action opens the backfill panel with the statement and runs nothing', async () => {
    await runUpdate({ backfill: true });
    await userEvent.click(screen.getByRole('button', { name: 'Run as batched backfill' }));
    expect(await screen.findByTestId('backfill-offer')).toHaveTextContent(update);
    expect(screen.queryByTestId('sql-advice')).not.toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });

});

describe('SqlEditorV2 results and tables (EXC-1035 U8, U9, U10)', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
  });

  test('the result sits above the batch card and is scrolled to after a run', async () => {
    const scrolled: Element[] = [];
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) { scrolled.push(this); };
    vi.mocked(api.post).mockResolvedValue({ data: { columns: [{ name: 'one', dataType: 'INT4' }], rows: [[1]] } } as never);
    renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    expect(scrolled).toHaveLength(0);
    await userEvent.click(run());
    const result = await screen.findByTestId('query-results');
    expect(result.compareDocumentPosition(screen.getByTestId('backfill-panel')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    await waitFor(() => expect(scrolled.some((node) => node.contains(result))).toBe(true));
  });

  test('a table created by a run appears in the list without a reload, and the editor is not rebuilt', async () => {
    const tables = [{ name: 'users', schema: 'public', type: 'table', comment: null }];
    vi.mocked(api.post).mockImplementation((async () => {
      tables.push({ name: 'notes', schema: 'public', type: 'table', comment: null });
      return { data: { command: 'EXEC', affectedRows: 0 } };
    }) as never);
    const { container } = renderPage({ tables: [...tables] });
    const served = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(((url: string) => (url === '/schema/p1/tables' ? Promise.resolve({ data: [...tables] }) : served(url))) as never);
    await screen.findByRole('button', { name: 'users' });
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'select create_notes()');
    const editor = container.querySelector('.cm-content');
    await userEvent.click(run());
    expect(await screen.findByRole('button', { name: 'notes' })).toBeInTheDocument();
    expect(container.querySelector('.cm-content')).toBe(editor);
    expect(editorText(container)).toBe('select create_notes()');
  });

  test('a new editor starts with a query that works on an empty database', async () => {
    const { container } = renderPage({ tables: [] });
    await waitFor(() => expect(run()).toBeEnabled());
    expect(editorText(container)).toBe('SELECT now();');
  });
});

describe('SqlEditorV2 warning before a risky statement (EXC-1035 U8)', () => {
  test('is scrolled to as well, or Run looks like it did nothing', async () => {
    vi.clearAllMocks();
    localStorage.clear();
    useAuthStore.getState().setAuth({ id: 'u1', username: 'a', email: 'a@x.test', role: 'user' });
    const scrolled: Element[] = [];
    Element.prototype.scrollIntoView = function scrollIntoView(this: Element) { scrolled.push(this); };
    vi.mocked(api.post).mockResolvedValue({ data: { advice: [{ code: 'x', severity: 'warning', message: 'This locks the table', statement: 'drop table users' }] } } as never);
    const { container } = renderPage();
    await waitFor(() => expect(run()).toBeEnabled());
    typeIntoEditor(container, 'drop table users');
    await userEvent.click(run());
    const warning = await screen.findByText(/This locks the table/);
    await waitFor(() => expect(scrolled.some((node) => node.contains(warning))).toBe(true));
  });
});

