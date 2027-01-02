import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { DeleteDatabaseModal } from './DeleteDatabaseModal';
import { api } from '../../api/client';
import type { DatabaseInstance } from '../../types';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const LEGACY_MESSAGE = 'legacy message';
const database = (id: string, name: string, databaseName: string) => ({
  kind: 'database',
  id,
  name,
  status: 'ACTIVE',
  databaseName,
});
const instance = (id: string, databaseName: string, kind?: string) => ({
  projectId: id,
  projectName: id,
  databaseName,
  status: 'ACTIVE',
  kind,
});

interface World {
  multi: boolean;
  listFails?: boolean;
  listCalls: number;
  listDelayMs?: number;
  instancesFail?: boolean;
  instancesHang?: boolean;
  appsFail?: boolean;
  appsHang?: boolean;
  replicaKind?: string;
  leavingAppsRefused?: boolean;
  services: { kind: string; id: string; name: string; status: string }[];
  apps: Record<string, unknown>[];
}
let world: World;

const listAnswer = () => ({
  data: [
    {
      id: 'prj-1',
      orgId: 'o1',
      name: 'shop',
      status: 'ACTIVE',
      namespace: 'n',
      createdAt: 'x',
      services: world.services,
    },
  ],
});

function install() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') {
      return Promise.resolve({
        data: {
          deploymentMode: 'cloud',
          appHosting: true,
          features: { projectcontainers: true, multidatabase: world.multi },
        },
      } as never);
    }
    if (url === '/projects') {
      world.listCalls += 1;
      if (world.listFails) return Promise.reject(new Error('down'));
      if (world.listDelayMs)
        return new Promise((resolve) =>
          setTimeout(() => resolve(listAnswer() as never), world.listDelayMs),
        );
      return Promise.resolve(listAnswer() as never);
    }
    if (url === '/provision' && world.instancesHang) return new Promise(() => undefined);
    if (url === '/provision' && world.instancesFail) return Promise.reject(new Error('down'));
    if (url === '/provision')
      return Promise.resolve({
        data: [
          instance('db-1', 'shop_db'),
          instance('db-2', 'ledger_db'),
          instance('rep-1', 'shop_db', world.replicaKind),
        ],
      } as never);
    // the server refuses to list the apps of a project that is being deleted
    if (url === '/projects/db-1/apps/' && world.leavingAppsRefused)
      return Promise.reject(new Error('refused'));
    if (url.endsWith('/apps/') && world.appsHang) return new Promise(() => undefined);
    if (url.endsWith('/apps/') && world.appsFail) return Promise.reject(new Error('down'));
    if (url.endsWith('/apps/')) return Promise.resolve({ data: world.apps } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function open(projectId: string, onConfirm = vi.fn(), onClose = vi.fn(), failureMessage?: string, engine: Partial<DatabaseInstance> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DeleteDatabaseModal
          open
          project={{ projectId, projectName: projectId, failureMessage, ...engine } as DatabaseInstance}
          legacyMessage={LEGACY_MESSAGE}
          onClose={onClose}
          onConfirm={onConfirm}
          loading={false}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return onConfirm;
}

const two = [
  database('db-1', 'shop', 'shop_db'),
  database('db-2', 'ledger', 'ledger_db'),
  { kind: 'app', id: 'web', name: 'web', status: 'RUNNING' },
];

describe('DeleteDatabaseModal', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    world = { multi: true, services: two, apps: [], listCalls: 0 };
    install();
  });

  test('one database: the modal is what it was, typing the project id', async () => {
    world.services = [two[0]];
    open('db-1');
    expect(await screen.findByText(LEGACY_MESSAGE)).toBeTruthy();
    expect(screen.getByPlaceholderText('db-1')).toBeTruthy();
  });


  test('one database: the 7-day wait is the default and delete now is a second choice', async () => {
    world.services = [two[0]];
    const onConfirm = open('db-1');
    expect(await screen.findByText(LEGACY_MESSAGE)).toBeTruthy();
    expect((screen.getByTestId('delete-timing-wait') as HTMLInputElement).checked).toBe(true);
    expect((screen.getByTestId('delete-timing-now') as HTMLInputElement).checked).toBe(false);
    fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: false });
  });

  test('delete now: says what it does, deletes the backups too, and needs the project id typed again', async () => {
    world.services = [two[0]];
    const onConfirm = open('db-1');
    await screen.findByText(LEGACY_MESSAGE);
    fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
    fireEvent.click(screen.getByTestId('delete-timing-now'));

    const text = document.body.textContent ?? '';
    expect(text).toMatch(/now, with no 7-day wait/);
    expect(text).toMatch(/can.t be undone/);
    const backups = screen.getByRole('checkbox') as HTMLInputElement;
    expect(backups.checked).toBe(true);
    expect(backups.disabled).toBe(true);
    const confirm = screen.getByRole('button', { name: 'Delete now' }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
    expect(confirm.disabled).toBe(false);
    fireEvent.click(confirm);
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: true, deleteNow: true });
  });

  test('delete now: choosing the wait again gives back the backups choice and the default', async () => {
    world.services = [two[0]];
    const onConfirm = open('db-1');
    await screen.findByText(LEGACY_MESSAGE);
    fireEvent.click(screen.getByTestId('delete-timing-now'));
    fireEvent.click(screen.getByTestId('delete-timing-wait'));
    expect((screen.getByRole('checkbox') as HTMLInputElement).disabled).toBe(false);
    fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: false });
  });

  const lastBackupFailed = 'The project was not deleted: a last backup could not be made. There is no earlier backup of this database.';

  test('after a last backup failed: the person can choose to delete without one', async () => {
    world.services = [two[0]];
    const onConfirm = open('db-1', vi.fn(), vi.fn(), lastBackupFailed);
    await screen.findByText(LEGACY_MESSAGE);
    const choice = screen.getByTestId('delete-without-last-backup') as HTMLInputElement;
    expect(choice.checked).toBe(false);
    fireEvent.click(choice);
    fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: false, withoutLastBackup: true });
  });

  test('after a last backup failed: several databases offer the same choice, and deleting the backups hides it', async () => {
    const onConfirm = open('db-2', vi.fn(), vi.fn(), lastBackupFailed);
    await screen.findByPlaceholderText('ledger');
    fireEvent.click(screen.getByTestId('delete-without-last-backup'));
    fireEvent.click(screen.getByRole('checkbox', { name: /Also delete the backups/ }));
    expect(screen.queryByTestId('delete-without-last-backup')).toBeNull();
    fireEvent.change(screen.getByPlaceholderText('ledger'), { target: { value: 'ledger' } });
    fireEvent.click(screen.getByRole('button', { name: 'Delete database' }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: false, confirmDeleteBackups: true });
  });

  test('with no failed backup there is no such choice', async () => {
    world.services = [two[0]];
    open('db-1');
    await screen.findByText(LEGACY_MESSAGE);
    expect(screen.queryByTestId('delete-without-last-backup')).toBeNull();
  });

  test('several databases: there is no delete now choice for one database of a project', async () => {
    open('db-2');
    await screen.findByPlaceholderText('ledger');
    expect(screen.queryByTestId('delete-timing-now')).toBeNull();
  });

  test('several databases: names which database goes and what stays, and asks for the database name', async () => {
    open('db-2');
    await screen.findByPlaceholderText('ledger');
    const text = document.body.textContent ?? '';
    expect(text).toContain('Delete database ledger');
    expect(text).toContain('ledger_db');
    expect(text).toContain('shop');
    expect(text).toMatch(/What stays/);
    expect(text).toMatch(
      /its data, end users, files, functions, access rules, S3 keys, secrets, sign-in settings and public address/,
    );
    expect(text).toMatch(/backups are kept for 13 days/);
    expect(text).not.toMatch(/files, apps and members stay/i);
    expect(text).toMatch(/its apps and its members/);
    expect(screen.getByPlaceholderText('ledger')).toBeTruthy();
    expect(screen.queryByPlaceholderText('db-2')).toBeNull();
  });

  test('several databases: the project id does not confirm, the database name does', async () => {
    const onConfirm = open('db-2');
    const input = await screen.findByPlaceholderText('ledger');
    fireEvent.change(input, { target: { value: 'db-2' } });
    const button = screen.getByRole('button', { name: /Delete database/ });
    expect((button as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(input, { target: { value: 'ledger' } });
    expect((button as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(button);
    expect(onConfirm).toHaveBeenCalled();
  });

  test('several databases: says which apps read the database that goes', async () => {
    world.apps = [
      {
        id: 'web',
        name: 'web',
        env: [
          {
            name: 'LEDGER_URL',
            kind: 'reference',
            reference: {
              sourceKind: 'database',
              sourceName: 'ledger_db',
              variable: 'DATABASE_URL',
            },
          },
        ],
      },
    ];
    open('db-2');
    expect(await screen.findByText(/read it and lose it: web/)).toBeTruthy();
  });

  test('a sibling already being deleted does not stay: deleting the other says it is the last database', async () => {
    world.services = [two[0], { ...(two[1] as object), status: 'DELETING' } as never, two[2]];
    const onConfirm = open('db-1');
    expect(await screen.findByText(/last database/)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/The project shop stays/);
    fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: false });
  });

  test('several databases: tells the server it is not the last', async () => {
    const onConfirm = open('db-2');
    fireEvent.change(await screen.findByPlaceholderText('ledger'), { target: { value: 'ledger' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete database/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: false, confirmDeleteBackups: false });
  });


  describe('the backups checkbox', () => {
    const box = () => screen.getByRole('checkbox', { name: /Also delete the backups\. This can't be undone\./ }) as HTMLInputElement;

    test('is off by default, and says what is kept when it stays off', async () => {
      world.services = [two[0], two[2]];
      const onConfirm = open('db-1');
      await screen.findByPlaceholderText('db-1');
      expect(box().checked).toBe(false);
      const text = screen.getByTestId('delete-backups-effect').textContent ?? '';
      expect(text).toMatch(/copy of the disk of each app/);
      expect(text).toMatch(/kept for 13 days/);
      fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
      fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
      expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: false });
    });

    test('ticked it says no copy is made and sends the choice', async () => {
      world.services = [two[0], two[2]];
      const onConfirm = open('db-1');
      await screen.findByPlaceholderText('db-1');
      fireEvent.click(box());
      const text = screen.getByTestId('delete-backups-effect').textContent ?? '';
      expect(text).toMatch(/No copy of any app's disk is made/);
      expect(text).toMatch(/deleted with the project/);
      expect(text).not.toMatch(/kept for 13 days/);
      fireEvent.change(screen.getByPlaceholderText('db-1'), { target: { value: 'db-1' } });
      fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
      expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: true });
    });

    test('one database of several: the apps and their disks stay in both cases', async () => {
      const onConfirm = open('db-2');
      await screen.findByPlaceholderText('ledger');
      expect(screen.getByTestId('delete-backups-effect').textContent).toMatch(/apps and their disks stay/);
      fireEvent.click(box());
      expect(screen.getByTestId('delete-backups-effect').textContent).toMatch(/apps and their disks stay/);
      fireEvent.change(screen.getByPlaceholderText('ledger'), { target: { value: 'ledger' } });
      fireEvent.click(screen.getByRole('button', { name: /Delete database/ }));
      expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: false, confirmDeleteBackups: true });
    });

    test('a reopened window starts off again', async () => {
      world.services = [two[0], two[2]];
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const view = (isOpen: boolean) => (
        <QueryClientProvider client={client}>
          <MemoryRouter>
            <DeleteDatabaseModal open={isOpen} project={{ projectId: 'db-1', projectName: 'db-1' } as DatabaseInstance}
              legacyMessage={LEGACY_MESSAGE} onClose={() => undefined} onConfirm={vi.fn()} loading={false} />
          </MemoryRouter>
        </QueryClientProvider>
      );
      const { rerender } = render(view(true));
      await screen.findByPlaceholderText('db-1');
      fireEvent.click(box());
      expect(box().checked).toBe(true);
      rerender(view(false));
      rerender(view(true));
      await screen.findByPlaceholderText('db-1');
      expect(box().checked).toBe(false);
    });
  });

  test('while the project is loading nothing can be confirmed', async () => {
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config')
        return Promise.resolve({
          data: {
            deploymentMode: 'cloud',
            features: { projectcontainers: true, multidatabase: true },
          },
        } as never);
      return new Promise(() => undefined);
    });
    open('db-2');
    expect(await screen.findByTestId('delete-database-unknown')).toBeTruthy();
    expect(screen.queryByRole('button', { name: /^Delete/ })).toBeNull();
    expect(screen.queryByPlaceholderText('db-2')).toBeNull();
  });

  test('the unknown state is a modal dialog named Delete database; Cancel closes it, Escape does not, a late close is ignored', async () => {
    world.listFails = true;
    const onClose = vi.fn();
    open('db-2', vi.fn(), onClose);
    const dialog = await screen.findByRole('dialog', { name: 'Delete database' });
    expect(dialog.tagName).toBe('DIALOG');
    expect(dialog.getAttribute('data-testid')).toBe('delete-database-unknown');
    const escape = new Event('cancel', { cancelable: true });
    dialog.dispatchEvent(escape);
    expect(escape.defaultPrevented).toBe(true);
    dialog.dispatchEvent(new Event('close'));
    expect((dialog as HTMLDialogElement).open).toBe(true);
    expect(onClose).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  test('the confirmation closes on Escape and confirms with the typed name', async () => {
    const onClose = vi.fn();
    const onConfirm = open('db-2', vi.fn(), onClose);
    fireEvent.change(await screen.findByPlaceholderText('ledger'), { target: { value: 'ledger' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete database/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: false, confirmDeleteBackups: false });
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  test('when the project cannot be read: an error and a retry, no confirmation', async () => {
    world.listFails = true;
    open('db-2');
    expect(await screen.findByRole('alert')).toBeTruthy();
    expect(screen.queryByPlaceholderText('db-2')).toBeNull();
    world.listFails = false;
    const before = world.listCalls;
    fireEvent.click(screen.getByRole('button', { name: /Try again/ }));
    expect(await screen.findByPlaceholderText('ledger')).toBeTruthy();
    expect(world.listCalls).toBeGreaterThan(before);
  });

  test('the project is read afresh when the modal opens, not taken from a minute ago', async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
    });
    client.setQueryData(
      ['instances', 'containers'],
      [
        {
          id: 'prj-1',
          orgId: 'o1',
          name: 'shop',
          status: 'ACTIVE',
          namespace: 'n',
          createdAt: 'x',
          services: [two[0], two[1], two[2]],
        },
      ],
    );
    world.services = [two[1], two[2]];
    world.listDelayMs = 150;
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <DeleteDatabaseModal
            open
            project={{ projectId: 'db-2', projectName: 'db-2' } as DatabaseInstance}
            legacyMessage={LEGACY_MESSAGE}
            onClose={() => undefined}
            onConfirm={vi.fn()}
            loading={false}
          />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(world.listCalls).toBeGreaterThan(0));
    expect(screen.queryByPlaceholderText('ledger')).toBeNull();
    expect(await screen.findByText(/last database/)).toBeTruthy();
    expect(world.listCalls).toBeGreaterThan(0);
  });

  test('the name and the apps that read it are known before anything can be confirmed', async () => {
    world.instancesHang = true;
    open('db-2');
    await waitFor(() => expect(world.listCalls).toBeGreaterThan(0));
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(screen.getByTestId('delete-database-unknown')).toBeTruthy();
    expect(screen.queryByPlaceholderText('ledger')).toBeNull();
  });

  test('the apps that read the database are known before anything can be confirmed', async () => {
    world.appsHang = true;
    open('db-2');
    await waitFor(() => expect(world.listCalls).toBeGreaterThan(0));
    await new Promise((resolve) => setTimeout(resolve, 100));
    expect(screen.getByTestId('delete-database-unknown')).toBeTruthy();
    expect(screen.queryByPlaceholderText('ledger')).toBeNull();
  });

  test('a failed list of databases or apps is an error with a retry, not a confirmation', async () => {
    world.appsFail = true;
    open('db-2');
    expect(await screen.findByRole('alert')).toBeTruthy();
    expect(screen.queryByPlaceholderText('ledger')).toBeNull();
    expect(screen.getByRole('button', { name: /Try again/ })).toBeTruthy();
  });

  test('a read replica is not a database that stays: deleting the last real database says so', async () => {
    world.replicaKind = 'READ_REPLICA';
    world.services = [
      two[1],
      { kind: 'database', id: 'rep-1', name: 'replica', status: 'ACTIVE' },
      two[2],
    ];
    const onConfirm = open('db-2');
    expect(await screen.findByText(/last database/)).toBeTruthy();
    fireEvent.change(screen.getByPlaceholderText('db-2'), { target: { value: 'db-2' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete Project/ }));
    expect(onConfirm).toHaveBeenCalledWith({ lastDatabase: true, confirmDeleteBackups: false });
  });

  test('the apps are read from a database that is not leaving, so deleting the others is not blocked', async () => {
    world.leavingAppsRefused = true;
    world.services = [{ ...(two[0] as object), status: 'DELETING' } as never, two[1], two[2]];
    open('db-2');
    expect(await screen.findByText(/last database/)).toBeTruthy();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  test('the last database of a project says the apps, files and members go too', async () => {
    world.services = [two[1], two[2]];
    open('db-2');
    expect(await screen.findByText(/last database/)).toBeTruthy();
    expect(document.body.textContent).toMatch(/apps, files and members go with it/);
    expect(screen.getByPlaceholderText('db-2')).toBeTruthy();
  });
});

// EXC-1653
describe('DeleteDatabaseModal: a project without a database', () => {
  test('names what goes, and no database', async () => {
    vi.clearAllMocks();
    world = { multi: true, services: [two[0], two[2]], apps: [], listCalls: 0 };
    install();
    open('db-1', vi.fn(), vi.fn(), undefined, { noDatabase: true } as Partial<DatabaseInstance>);
    expect(await screen.findByText(/apps, files and members go with it/)).toBeTruthy();
    expect(screen.queryByText(/last database/)).toBeNull();
  });
});

// EXC-1331: the backup kept of a MySQL database leaves the app's users behind, said before the delete.
const NOT_KEPT = "The kept backup does not hold your app's users and sign-in data. They are deleted for good.";

describe('DeleteDatabaseModal: what a MySQL kept backup leaves out', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    world = { multi: true, services: two, apps: [], listCalls: 0 };
    install();
  });

  test.each([
    ['the only database', 'db-1', [two[0]], 'db-1'],
    ['one database of several', 'db-2', two, 'ledger'],
  ])('%s: said while the backups are kept, not once they go too', async (_name, id, services, placeholder) => {
    world.services = services;
    open(id, vi.fn(), vi.fn(), undefined, { databaseType: 'MYSQL' } as Partial<DatabaseInstance>);
    await screen.findByPlaceholderText(placeholder);
    expect(screen.getByRole('dialog', { hidden: true })).toHaveTextContent(NOT_KEPT);
    fireEvent.click(screen.getByRole('checkbox', { name: /Also delete the backups/ }));
    expect(screen.queryByText(NOT_KEPT)).toBeNull();
  });

  test('delete now keeps no backup, so it says nothing of one', async () => {
    world.services = [two[0]];
    open('db-1', vi.fn(), vi.fn(), undefined, { databaseType: 'MYSQL' } as Partial<DatabaseInstance>);
    await screen.findByPlaceholderText('db-1');
    fireEvent.click(screen.getByTestId('delete-timing-now'));
    expect(screen.queryByText(NOT_KEPT)).toBeNull();
  });

  test.each([
    ['Postgres', { databaseType: 'POSTGRESQL' }],
    ['DocumentDB', { databaseType: 'POSTGRESQL', documentDb: true }],
  ])('%s keeps its users, so it is not said', async (_name, engine) => {
    world.services = [two[0]];
    open('db-1', vi.fn(), vi.fn(), undefined, engine as Partial<DatabaseInstance>);
    await screen.findByPlaceholderText('db-1');
    expect(screen.queryByText(NOT_KEPT)).toBeNull();
  });
});
