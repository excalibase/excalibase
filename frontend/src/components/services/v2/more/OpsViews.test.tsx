import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { database, plane, renderTab, resetPlane, settle } from '../dbTabTestKit';
import { MigrationsView } from './MigrationsView';
import { SnapshotsView } from './SnapshotsView';
import { AdvisorsView } from './AdvisorsView';
import { DocumentsView } from './DocumentsView';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
vi.mock('../../../advisors/ProjectAdvisors', () => ({
  ADVISORS_NOTE: 'Read-only checks',
  ProjectAdvisors: ({ Header }: { Header?: React.ComponentType<{ actions: React.ReactNode }> }) => <div data-testid="advisors-body">{Header && <Header actions={null} />}findings</div>,
}));

const HISTORY = [
  { id: 'm1', projectId: 'p1', version: 'V1', name: 'init', description: 'first one', sql: 'x', status: 'APPLIED', appliedAt: '2026-12-01T10:00:00Z', executionTimeMs: 12, checksum: 'abcdef1234567890', appliedBy: 'ana' },
  { id: 'm2', projectId: 'p1', version: 'V2', name: 'bad', sql: 'y', status: 'FAILED', appliedAt: '2026-12-02T10:00:00Z', executionTimeMs: 3, errorMessage: 'syntax error', checksum: 'ffffffff00' },
];

beforeEach(() => {
  resetPlane();
  plane.routes['/provision/p1'] = database();
});

const dialog = () => within(screen.getByRole('dialog'));
const post = (plan: unknown, applied?: unknown) => vi.mocked(api.post).mockImplementation(((url: string) => {
  if (url.endsWith('/migrations/pending')) return typeof plan === 'function' ? (plan as () => Promise<unknown>)() : Promise.resolve({ data: { migrations: [plan] } });
  return Promise.resolve({ data: applied });
}) as never);

async function fill(version = 'V2') {
  await userEvent.click(await screen.findByRole('button', { name: 'New migration' }));
  await userEvent.clear(screen.getByLabelText('Version'));
  await userEvent.type(screen.getByLabelText('Version'), version);
  await userEvent.type(screen.getByLabelText('Name'), 'add_orders');
  await userEvent.clear(screen.getByLabelText('SQL'));
  await userEvent.type(screen.getByLabelText('SQL'), 'select 1;');
}

describe('migrations', () => {
  test('shows the history with every column the old page had', async () => {
    plane.routes['/provision/p1/migrations'] = HISTORY;
    plane.routes['/orgs/org-1/members'] = [{ userId: 'ana', username: 'Ana' }];
    renderTab(<MigrationsView project={database()} />);
    const row = (await screen.findByText('init')).closest('tr') as HTMLElement;
    expect(within(row).getByText('first one')).toBeInTheDocument();
    expect(await within(row).findByText('Ana')).toBeInTheDocument();
    expect(within(row).getByText('12ms')).toBeInTheDocument();
    expect(within(row).getByText('abcdef12')).toBeInTheDocument();
    for (const name of ['Version', 'Name', 'Status', 'Applied at', 'Applied by', 'Duration', 'Checksum']) expect(screen.getByRole('columnheader', { name })).toBeInTheDocument();
    expect(screen.getByText('1 applied')).toBeInTheDocument();
    expect(within(row).getByText('Applied')).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
  });

  describe('Applied by', () => {
    const history = (appliedBy?: string) => [{ ...HISTORY[0], appliedBy }];
    beforeEach(() => { plane.routes['/orgs/org-1/members'] = [{ userId: 'ana', username: 'Ana' }]; });

    test("shows the member's name, not the id", async () => {
      plane.routes['/provision/p1/migrations'] = history('ana');
      renderTab(<MigrationsView project={database()} />);
      expect(await screen.findByText('Ana')).toBeInTheDocument();
      expect(screen.queryByText('ana')).not.toBeInTheDocument();
    });

    test('the signed-in account sees its own username', async () => {
      plane.routes['/provision/p1/migrations'] = history('1');
      renderTab(<MigrationsView project={database()} />);
      expect(await screen.findByText('u')).toBeInTheDocument();
    });

    test('an id nobody can read shows Another account, never the id', async () => {
      plane.routes['/provision/p1/migrations'] = history('stranger-id');
      renderTab(<MigrationsView project={database()} />);
      expect(await screen.findByText('init')).toBeInTheDocument();
      await settle();
      expect(screen.getByText('Another account')).toBeInTheDocument();
      expect(screen.queryByText('stranger-id')).not.toBeInTheDocument();
    });

    test('an empty applied-by stays empty', async () => {
      plane.routes['/provision/p1/migrations'] = history(undefined);
      renderTab(<MigrationsView project={database()} />);
      expect(await screen.findByText('init')).toBeInTheDocument();
      await settle();
      expect(screen.queryByText('Another account')).not.toBeInTheDocument();
    });
  });

  test('says when none have run, and a failed load is an error', async () => {
    plane.routes['/provision/p1/migrations'] = [];
    const { unmount } = renderTab(<MigrationsView project={database()} />);
    expect(await screen.findByText('No migrations applied yet')).toBeInTheDocument();
    unmount();
    plane.failing.add('/provision/p1/migrations');
    renderTab(<MigrationsView project={database()} />);
    expect(await screen.findByText('The migrations could not be loaded')).toBeInTheDocument();
    expect(screen.queryByText('No migrations applied yet')).not.toBeInTheDocument();
  });

  test('suggests the next version and applies only after the confirm names it', async () => {
    plane.routes['/provision/p1/migrations'] = HISTORY;
    post({ version: 'V2', state: 'pending', checksum: 'c' }, { ...HISTORY[0], version: 'V2', status: 'APPLIED', executionTimeMs: 40 });
    renderTab(<MigrationsView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New migration' }));
    expect(screen.getByLabelText('Version')).toHaveValue('V2');
    await userEvent.type(screen.getByLabelText('Name'), 'add_orders');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
    expect(dialog().getByText(/V2/)).toBeInTheDocument();
    const calls = vi.mocked(api.post).mock.calls.map(([url]) => String(url));
    expect(calls).toEqual(['/provision/p1/migrations/pending']);
    await userEvent.click(dialog().getByRole('button', { name: 'Apply migration' }));
    expect(vi.mocked(api.post).mock.calls.map(([url]) => String(url))).toEqual(['/provision/p1/migrations/pending', '/provision/p1/migrations']);
    expect(await screen.findByText('V2 applied in 40ms')).toBeInTheDocument();
  });

  test('cancelling the confirm applies nothing', async () => {
    plane.routes['/provision/p1/migrations'] = [];
    post({ version: 'V1', state: 'pending', checksum: 'c' }, {});
    renderTab(<MigrationsView project={database()} />);
    await fill('V1');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    await userEvent.click((await screen.findByRole('dialog')) && dialog().getByRole('button', { name: 'Cancel' }));
    await settle();
    expect(vi.mocked(api.post).mock.calls.map(([url]) => String(url))).toEqual(['/provision/p1/migrations/pending']);
  });

  test('an already applied or drifted version is refused with the reason', async () => {
    plane.routes['/provision/p1/migrations'] = HISTORY;
    post({ version: 'V2', state: 'drifted', checksum: 'c' });
    renderTab(<MigrationsView project={database()} />);
    await fill('V2');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('V2 was applied with different SQL');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('a version whose earlier run cannot be explained is refused and not applied', async () => {
    plane.routes['/provision/p1/migrations'] = HISTORY;
    post({ version: 'V3', state: 'outcome unknown', checksum: 'c' });
    renderTab(<MigrationsView project={database()} />);
    await fill('V3');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('V3 may or may not have been applied');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('risky SQL is held with the advice; Run anyway still needs no second dialog and a safe version can be taken', async () => {
    plane.routes['/provision/p1/migrations'] = [];
    post({ version: 'V1', state: 'pending', checksum: 'c', safeSql: 'safe;', advice: [{ statement: 1, code: 'lock', severity: 'warning', message: 'takes a table lock' }] }, { ...HISTORY[0], status: 'APPLIED', executionTimeMs: 5 });
    renderTab(<MigrationsView project={database()} />);
    await fill('V1');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    expect(await screen.findByText('takes a table lock')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Use the safe version' }));
    expect(screen.getByLabelText('SQL')).toHaveValue('safe;');
    expect(screen.queryByText('takes a table lock')).not.toBeInTheDocument();
  });

  test('a migration that fails when it runs shows its error and stays on screen', async () => {
    plane.routes['/provision/p1/migrations'] = [];
    post({ version: 'V1', state: 'pending', checksum: 'c' }, { ...HISTORY[1], version: 'V1', errorMessage: 'relation "orders" already exists' });
    renderTab(<MigrationsView project={database()} />);
    await fill('V1');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    await userEvent.click(await dialog().findByRole('button', { name: 'Apply migration' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('relation "orders" already exists');
    expect(screen.getByLabelText('SQL')).toBeInTheDocument();
  });

  test('a request that errors says so', async () => {
    plane.routes['/provision/p1/migrations'] = [];
    post(() => Promise.reject(Object.assign(new Error('x'), { response: { status: 500, data: { error: 'the database is paused' } } })));
    renderTab(<MigrationsView project={database()} />);
    await fill('V1');
    await userEvent.click(screen.getByRole('button', { name: 'Review and apply' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('the database is paused');
  });
});

describe('snapshots', () => {
  test('posts the chosen options as a form to the export URL, never through a fetch', async () => {
    const { container } = renderTab(<SnapshotsView project={database()} />, '/project/p1');
    const form = container.querySelector('form') as HTMLFormElement;
    expect(form.method).toBe('post');
    expect(form.getAttribute('action')).toMatch(/\/provision\/p1\/snapshot\/export$/);
    const fields = () => [...form.querySelectorAll('input[type=hidden]')].map((i) => [(i as HTMLInputElement).name, (i as HTMLInputElement).value]);
    expect(fields()).toEqual([['format', 'custom']]);
    await waitFor(() => expect(screen.getByLabelText('Format')).toBeEnabled());
    await userEvent.selectOptions(screen.getByLabelText('Format'), 'plain');
    await userEvent.click(screen.getByRole('checkbox', { name: 'Schema only' }));
    expect(fields()).toEqual([['format', 'plain'], ['schemaOnly', 'true']]);
    await userEvent.click(screen.getByRole('checkbox', { name: 'Data only' }));
    expect(fields()).toEqual([['format', 'plain'], ['dataOnly', 'true']]);
    expect(screen.getByRole('checkbox', { name: 'Schema only' })).not.toBeChecked();
    expect(screen.getByRole('button', { name: 'Download snapshot' })).toBeEnabled();
  });

  test('says plainly that a snapshot is a download and cannot be restored here', () => {
    renderTab(<SnapshotsView project={database()} />, '/project/p1');
    expect(screen.getByText(/The dump streams to your browser/)).toBeInTheDocument();
  });
});

describe('how a snapshot is loaded (EXC-1334)', () => {
  test('the page shows the command for the custom file, and names that format for loading when plain SQL is picked', async () => {
    renderTab(<SnapshotsView project={database()} />, '/project/p1');
    expect(screen.getByTestId('snapshot-load-help')).toBeInTheDocument();
    expect(screen.getByTestId('snapshots-page')).toHaveTextContent('Scheduled functions and cron jobs are not in it either.');
    await waitFor(() => expect(screen.getByLabelText('Format')).toBeEnabled());
    await userEvent.selectOptions(screen.getByLabelText('Format'), 'plain');
    expect(screen.queryByTestId('snapshot-load-help')).not.toBeInTheDocument();
    expect(screen.getByTestId('snapshots-page')).toHaveTextContent('pick Custom');
  });

  test('a DocumentDB project, whose snapshot is a bundle, gets no pg_restore command', () => {
    renderTab(<SnapshotsView project={database({ documentDb: true })} />, '/project/p1');
    expect(screen.queryByTestId('snapshot-load-help')).not.toBeInTheDocument();
  });
});

describe('what a snapshot leaves out (EXC-1326)', () => {
  test('the page says the app users are not in the file, and that a backup keeps them', () => {
    renderTab(<SnapshotsView project={database()} />, '/project/p1');
    const page = screen.getByTestId('snapshots-page');
    expect(page).toHaveTextContent("It leaves out your app's users and sign-in data (the auth schema), database logins and any other database.");
    expect(page).toHaveTextContent("a backup keeps your app's users and sign-in data");
  });
});

describe('snapshots of a DocumentDB project (EXC-1201)', () => {
  test('are not offered on a single host, and the page says why', () => {
    const { container } = renderTab(<SnapshotsView project={{ ...database(), documentDb: true, deploymentMode: 'docker' }} />, '/project/p1');
    expect(screen.getByText(/not available for DocumentDB projects/)).toBeInTheDocument();
    expect(container.querySelector('form')).toBeNull();
  });

  test('are offered on a cluster, where the export carries the documents', () => {
    const { container } = renderTab(<SnapshotsView project={{ ...database(), documentDb: true, deploymentMode: 'k8s' }} />, '/project/p1');
    expect(container.querySelector('form')).not.toBeNull();
  });
});

describe('advisors', () => {
  test('a Developer sees the checks', async () => {
    renderTab(<AdvisorsView project={database()} />, '/project/p1');
    expect(await screen.findByTestId('advisors-body')).toBeInTheDocument();
  });

  test('a Viewer is told why there is nothing to see', async () => {
    plane.role = 'viewer';
    renderTab(<AdvisorsView project={database()} />, '/project/p1');
    expect(await screen.findByText(/Advisors are for Developers and above/)).toBeInTheDocument();
    expect(screen.queryByTestId('advisors-body')).not.toBeInTheDocument();
  });
});

describe('documents', () => {
  test('a project that is not DocumentDB gets the explanation', async () => {
    renderTab(<DocumentsView project={database()} />);
    expect(await screen.findByText('Documents are available for projects created with DocumentDB.')).toBeInTheDocument();
  });

  const documentDb = () => database({ documentDb: true });
  const DATABASES = '/projects/p1/documentdb/databases';

  test('a database list that could not be read is not called empty', async () => {
    plane.failing.add(DATABASES);
    renderTab(<DocumentsView project={documentDb()} />);
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    expect(screen.queryByText('No databases yet')).not.toBeInTheDocument();
    expect(screen.getByRole('option', { name: 'Could not be read' })).toBeInTheDocument();
    expect(screen.queryByText('Choose a collection.')).not.toBeInTheDocument();
  });

  test('a database list still being read is not called empty', async () => {
    vi.mocked(api.get).mockImplementation((() => new Promise(() => {})) as never);
    renderTab(<DocumentsView project={documentDb()} />);
    expect(await screen.findByRole('option', { name: 'Loading…' })).toBeInTheDocument();
    expect(screen.queryByText('No databases yet')).not.toBeInTheDocument();
  });

  test('a list read and empty still says there are no databases', async () => {
    plane.routes[DATABASES] = { databases: [] };
    renderTab(<DocumentsView project={documentDb()} />);
    expect(await screen.findByRole('option', { name: 'No databases yet' })).toBeInTheDocument();
  });
});
