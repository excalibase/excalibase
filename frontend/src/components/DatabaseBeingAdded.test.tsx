import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen } from '@testing-library/react';
import { DatabaseRequired } from './DatabaseRequired';
import { DatabaseRunning } from './DatabaseRunning';
import { SettingsV2 } from './project/v2/settings/SettingsV2';
import { plane, renderTab, resetPlane, settle } from './services/v2/dbTabTestKit';
import { AppVariables } from './services/v2/add/AppVariables';
import { engineLabel } from '../utils/engine';
import { containsLabel } from '../pages/home/model';
import { emptyEnvRow, initialValues, validateAppForm } from './containers/appFormModel';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

// EXC-1317: what a fresh read of a project says while its database is being added. A reload, a second tab and a
// second member are each such a read.
const project = (extra: Record<string, unknown> = {}) => ({
  projectId: 'p1', projectName: 'shop', orgId: 'org-1', databaseType: 'POSTGRESQL', tier: 'FREE',
  status: 'PROVISIONING', currentStage: 'CLUSTER_CREATION', noDatabase: true, ...extra,
});

const ENGINES = [
  ['PostgreSQL', {}],
  ['MySQL', { databaseType: 'MYSQL' }],
  ['DocumentDB', { documentDb: true }],
] as const;

const SAYS_NONE = /has no database/i;

function openRequired(extra: Record<string, unknown> = {}, mysql = false) {
  plane.routes['/provision/p1'] = project(extra);
  return renderTab(<DatabaseRequired mysql={mysql}><p>the page itself</p></DatabaseRequired>, '/project/p1');
}

beforeEach(() => resetPlane());

describe('a database page while the database is being added', () => {
  test.each(ENGINES)('says a %s database is being added and names Reset password', async (_name, extra) => {
    openRequired(extra, true);
    const view = await screen.findByTestId('database-being-added');
    expect(view).toHaveTextContent('A database is being added');
    expect(view).toHaveTextContent('Reset password');
    expect(document.body).not.toHaveTextContent(SAYS_NONE);
    expect(screen.queryByText('the page itself')).not.toBeInTheDocument();
  });

  // The build passes the namespace stage as a project's own create does; only the engine tells them apart.
  test('still says it is being added an hour on, whatever stage the build hangs at', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      openRequired({ currentStage: 'NAMESPACE_CREATION' });
      await screen.findByTestId('database-being-added');
      await act(() => vi.advanceTimersByTimeAsync(60 * 60_000));
      expect(screen.getByTestId('database-being-added')).toBeInTheDocument();
      expect(document.body).not.toHaveTextContent(SAYS_NONE);
    } finally {
      vi.useRealTimers();
    }
  });

  test('says so on a page a MySQL database has no use for, too', async () => {
    openRequired({ databaseType: 'MYSQL' });
    expect(await screen.findByTestId('postgres-required')).toBeInTheDocument();
    expect(document.body).not.toHaveTextContent(SAYS_NONE);
  });

  test('gives a member with read rights the same words and no way to add', async () => {
    plane.role = 'viewer';
    openRequired({ canAddDatabase: false });
    expect(await screen.findByTestId('database-being-added')).toHaveTextContent('an owner or admin can use Reset password');
    await settle();
    expect(screen.queryByRole('link', { name: /add/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });

  test('says nothing about the database when the API cannot be reached', async () => {
    plane.failing.add('/provision/p1');
    renderTab(<DatabaseRequired><p>the page itself</p></DatabaseRequired>, '/project/p1');
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    expect(document.body).not.toHaveTextContent(SAYS_NONE);
    expect(document.body).not.toHaveTextContent('being added');
  });

  test.each(ENGINES)('says there is no database again once adding a %s one failed', async (_name, extra) => {
    openRequired({ ...extra, status: 'ACTIVE', failureReason: 'no room', canAddDatabase: true }, true);
    expect(await screen.findByTestId('database-required')).toHaveTextContent('This project has no database');
    expect(screen.queryByTestId('database-being-added')).not.toBeInTheDocument();
  });

  test('does not call a project that is itself still being created one a database is being added to', async () => {
    openRequired({ databaseType: '', currentStage: 'NAMESPACE_CREATION' });
    expect(await screen.findByTestId('database-required')).toBeInTheDocument();
    expect(screen.queryByTestId('database-being-added')).not.toBeInTheDocument();
  });
});

test('a database still being set up names Reset password too (a second database of a project)', async () => {
  plane.routes['/provision/p1'] = project({ noDatabase: false });
  renderTab(<DatabaseRunning><p>the page itself</p></DatabaseRunning>, '/project/p1');
  expect(await screen.findByTestId('database-not-running')).toHaveTextContent('Reset password');
});

test('a paused database names no password', async () => {
  plane.routes['/provision/p1'] = project({ noDatabase: false, status: 'PAUSED' });
  renderTab(<DatabaseRunning><p>the page itself</p></DatabaseRunning>, '/project/p1');
  expect(await screen.findByTestId('database-not-running')).not.toHaveTextContent('Reset password');
});

test('the settings of a project say a database is being added', async () => {
  plane.routes['/provision/p1'] = project();
  plane.routes['/projects'] = [];
  plane.routes['/provision'] = [];
  renderTab(<SettingsV2 />, '/project/p1');
  expect(await screen.findByTestId('database-being-added')).toHaveTextContent('Reset password');
  await settle();
  expect(document.body).not.toHaveTextContent(SAYS_NONE);
});

test('the engine label and the projects list name the database being added', () => {
  expect(engineLabel(project())).toBe('Database being added');
  expect(engineLabel(project({ status: 'ACTIVE' }))).toBe('No database');
  const row = project() as unknown as DatabaseInstance;
  expect(containsLabel(row, { apps: 0, sites: 0, failed: [] })).toBe('Database being added');
  expect(containsLabel(row, { apps: 1, sites: 0, failed: [] })).toBe('Database being added + 1 app');
});

test('a reference made while no database is ready is refused without saying the project has none', () => {
  const values = { ...initialValues(), env: [{ ...emptyEnvRow(), name: 'DB_URL', kind: 'reference' as const }] };
  expect(validateAppForm(values, 1, undefined).env?.[0]).toBe('No database is ready to connect to yet.');
});

test('a failed MySQL add leaves a Postgres-only page saying there is no database', async () => {
  openRequired({ databaseType: 'MYSQL', status: 'ACTIVE', failureReason: 'no room' });
  expect(await screen.findByTestId('database-required')).toHaveTextContent('This project has no database');
  expect(screen.queryByTestId('postgres-required')).not.toBeInTheDocument();
});

// A replica never gave a password, and the server refuses to reset one.
test('a read replica being built is not told to use Reset password', async () => {
  plane.routes['/provision/p1'] = project({ noDatabase: false, kind: 'READ_REPLICA' });
  renderTab(<DatabaseRunning><p>the page itself</p></DatabaseRunning>, '/project/p1');
  expect(await screen.findByTestId('database-not-running')).not.toHaveTextContent('password');
});

test('the reference list of an app says why it is off without saying the project has no database', () => {
  renderTab(<AppVariables rows={[]} onRows={() => undefined} onDraft={() => undefined} />, '/project/p1');
  expect(screen.getByRole('combobox', { name: 'Reference' })).toHaveAttribute('title', 'No database is ready to reference yet');
});
