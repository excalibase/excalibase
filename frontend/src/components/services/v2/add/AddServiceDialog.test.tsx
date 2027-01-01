import { useState } from 'react';
import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { AddServiceDialog } from './AddServiceDialog';
import type { AddKind } from './addModel';
import type { ProjectServices } from '../useProjectServices';
import { api } from '../../../../api/client';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));
vi.mock('../../../ProjectPasswordPanel', () => ({ ProjectPasswordPanel: ({ password, onDone }: { password: string; onDone: () => void }) => <button onClick={onDone}>saved {password}</button> }));

const services = (over: Partial<ProjectServices> = {}): ProjectServices => ({
  project: { projectId: 'p1', noDatabase: true, canAddDatabase: true } as never,
  database: undefined, apps: [], sites: [], buckets: [], functions: [],
  appHosting: true, sitesOn: true, storageOffered: true, functionsOffered: true, canDevelop: true, canAdmin: true, loading: false, error: null, ...over,
});

const FREE_TIER = { tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', instances: 1 };
const STANDARD_TIER = { tier: 'STANDARD', cpu: '2', memory: '4Gi', storageSize: '50Gi', instances: 3 };

const Where = () => <output data-testid="where">{useLocation().pathname}</output>;

function setup(opts: { services?: ProjectServices; kind?: AddKind; step?: 1 | 2; databaseResponse?: unknown; fit?: unknown; tiers?: unknown[]; serverless?: boolean } = {}) {
  vi.clearAllMocks();
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url === '/postgres/catalog') return { data: { majors: [{ major: '16', available: true, documentDb: true }] } };
    if (url === '/mysql/catalog') return { data: { defaultVersion: '8.4', versions: [{ version: '8.4' }] } };
    if (url === '/config') return { data: { deploymentMode: 'cloud', mysql: true, features: {}, serverless: opts.serverless === true } };
    if (url === '/tiers') return { data: opts.tiers ?? [] };
    if (url.includes('app-templates')) return { data: opts.fit ? [{ fit: opts.fit }] : [] };
    return { data: [] };
  }) as never);
  vi.mocked(api.post).mockImplementation((async (url: string) => {
    if (url.includes('/provision/p1/database')) return { data: opts.databaseResponse ?? { projectId: 'p1', noDatabase: false, status: 'PROVISIONING' } };
    if (url.endsWith('/storage/buckets')) return { data: { name: 'avatars' } };
    return { data: { id: 'api' } };
  }) as never);
  const onClose = vi.fn();
  const onCreated = vi.fn();
  const changes: Array<[AddKind, number]> = [];
  function Harness() {
    const [state, setState] = useState({ kind: opts.kind ?? ('database' as AddKind), step: opts.step ?? (1 as 1 | 2) });
    return (
      <>
        <AddServiceDialog projectId="p1" services={opts.services ?? services()} kind={state.kind} step={state.step}
          onChange={(kind, step) => { changes.push([kind, step]); setState({ kind, step }); }} onClose={onClose} onCreated={onCreated} />
        <Where />
      </>
    );
  }
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter><Harness /></MemoryRouter>
    </QueryClientProvider>,
  );
  return { user: userEvent.setup(), onClose, onCreated, changes };
}

describe('AddServiceDialog', () => {
  beforeEach(() => vi.clearAllMocks());

  test('is a modal dialog named Add a service with one radio per offered service', () => {
    setup();
    const dialog = screen.getByRole('dialog', { name: 'Add a service' });
    expect(dialog).toHaveAttribute('aria-modal', 'true');
    expect(screen.getAllByRole('radio').map((r) => (r as HTMLInputElement).value)).toEqual(['database', 'app', 'site', 'functions', 'storage']);
    expect(screen.getByRole('radio', { name: /Database/ })).toBeChecked();
  });

  test('an app states the size it gets on the plan, not the database size', async () => {
    setup({ kind: 'app', fit: { plan: 'FREE', appCpu: '250m', appMemory: '256Mi' } });
    expect(await screen.findByText(/each app gets 0\.25 vCPU · 256 MiB/)).toBeInTheDocument();
    expect(screen.queryByText(/0\.5 vCPU/)).toBeNull();
  });

  const FREE_FIT = { plan: 'FREE', appCpu: '250m', appMemory: '256Mi', appsAllowed: 2 };
  const holding = (...names: string[]) => services({ apps: names.map((id) => ({ id, name: id })) as never });

  test('a project that holds all the apps of its plan is told before the form, and cannot go on to it', async () => {
    const { user, changes } = setup({ kind: 'app', fit: FREE_FIT, services: holding('web', 'umami') });
    expect(await screen.findByRole('alert')).toHaveTextContent('Free plan: this project uses 2 of its 2 apps. Delete one to add another.');
    expect(screen.queryByLabelText('Name')).toBeNull();
    expect(screen.getByRole('button', { name: 'Continue' })).toBeDisabled();
    await user.click(screen.getByRole('radio', { name: /Storage bucket/ }));
    expect(screen.queryByTestId('apps-used')).toBeNull();
    expect(screen.getByRole('button', { name: 'Create bucket' })).toBeEnabled();
    expect(changes).toEqual([['storage', 1]]);
  });

  test('a project with room is told how many apps it uses, and goes on', async () => {
    const { user } = setup({ kind: 'app', fit: FREE_FIT, services: holding('web') });
    expect(await screen.findByTestId('apps-used')).toHaveTextContent('Free plan: this project uses 1 of its 2 apps.');
    expect(screen.queryByRole('alert')).toBeNull();
    await user.type(screen.getByLabelText('Name'), 'api');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(await screen.findByText('Step 2 of 2')).toBeInTheDocument();
  });

  test('while the plan is not known nothing is said and the server decides', async () => {
    setup({ kind: 'app', services: holding('web', 'umami') });
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('app-templates'))).toBe(true));
    expect(screen.queryByTestId('apps-used')).toBeNull();
    expect(screen.getByRole('button', { name: 'Continue' })).toBeEnabled();
  });

  test('a Free org with serverless on sees its sizes and the idle line', async () => {
    setup({ kind: 'database', fit: { plan: 'FREE' }, tiers: [FREE_TIER, STANDARD_TIER], serverless: true });
    expect(await screen.findByText(/Each database on the Free plan: 0\.5 vCPU · 512 MiB · 5 GiB disk\./)).toBeInTheDocument();
    expect(await screen.findByText(/Pauses when idle; you pay disk only while paused/)).toBeInTheDocument();
  });

  test('a Free org with serverless off sees its sizes and no idle line', async () => {
    setup({ kind: 'database', fit: { plan: 'FREE' }, tiers: [FREE_TIER, STANDARD_TIER], serverless: false });
    expect(await screen.findByText(/Each database on the Free plan: 0\.5 vCPU/)).toBeInTheDocument();
    expect(screen.queryByText(/Pauses when idle/)).toBeNull();
  });

  test('a Standard org sees the Standard sizes and no idle line', async () => {
    setup({ kind: 'database', fit: { plan: 'STANDARD' }, tiers: [FREE_TIER, STANDARD_TIER], serverless: true });
    expect(await screen.findByText(/Each database on the Standard plan: 2 vCPU · 4 GiB · 50 GiB disk, 3 copies\./)).toBeInTheDocument();
    expect(screen.queryByText(/0\.5 vCPU/)).toBeNull();
    expect(screen.queryByText(/Pauses when idle/)).toBeNull();
  });

  test('before the plan is known the note names no size and no idle line', async () => {
    setup({ kind: 'database', tiers: [FREE_TIER, STANDARD_TIER], serverless: true });
    await waitFor(() => expect(vi.mocked(api.get)).toHaveBeenCalledWith('/tiers'));
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('app-templates'))).toBe(true));
    expect(await screen.findByText(/size follows your organization's plan/)).toBeInTheDocument();
    expect(screen.queryByText(/vCPU/)).toBeNull();
    expect(screen.queryByText(/Pauses when idle/)).toBeNull();
  });

  test('an install with no plan rows names no size and no idle line', async () => {
    setup({ kind: 'database', fit: { plan: 'FREE' }, tiers: [], serverless: true });
    await waitFor(() => expect(vi.mocked(api.get)).toHaveBeenCalledWith('/tiers'));
    expect(await screen.findByText(/size follows your organization's plan/)).toBeInTheDocument();
    expect(screen.queryByText(/vCPU/)).toBeNull();
    expect(screen.queryByText(/Pauses when idle/)).toBeNull();
  });

  test('an app note carries no idle line', async () => {
    setup({ kind: 'app', fit: { plan: 'FREE', appCpu: '250m', appMemory: '256Mi' }, serverless: true });
    expect(await screen.findByText(/each app gets 0\.25 vCPU/)).toBeInTheDocument();
    expect(screen.queryByText(/Pauses when idle/)).toBeNull();
  });

  test('offers only what the install allows', () => {
    setup({ services: services({ appHosting: false, sitesOn: false, functionsOffered: false, storageOffered: false }) });
    expect(screen.getAllByRole('radio')).toHaveLength(1);
  });

  test('Escape, the close button and Cancel close it', async () => {
    const { user, onClose } = setup();
    await user.keyboard('{Escape}');
    await user.click(screen.getByRole('button', { name: 'Close' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onClose).toHaveBeenCalledTimes(3);
  });

  test('a database cannot be created until an engine is chosen, and is created with that choice', async () => {
    const { user, onCreated } = setup();
    const create = screen.getByRole('button', { name: 'Create database' });
    expect(create).toBeDisabled();
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.click(create);
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(null));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/database', { databaseType: 'POSTGRESQL', postgresVersion: '16', documentDb: false }, expect.anything());
  });

  test('a MySQL choice is marked Alpha and says so beside the field; a Postgres one does not', async () => {
    const { user } = setup();
    await waitFor(() => expect(screen.getByRole('option', { name: 'MySQL 8.4 (Alpha)' })).toBeInTheDocument());
    const engine = screen.getByLabelText('Engine and version');
    await user.selectOptions(engine, 'mysql:8.4');
    expect(engine).toHaveAccessibleDescription('MySQL is in alpha, an early stage. Things can change, so do not keep important data in it yet. For production, we recommend Postgres. After one very large change, you can restore to a moment before it or to a backup taken after it.');
    await user.selectOptions(engine, 'pg:16');
    expect(screen.queryByText('MySQL is in alpha, an early stage. Things can change, so do not keep important data in it yet. For production, we recommend Postgres. After one very large change, you can restore to a moment before it or to a backup taken after it.')).not.toBeInTheDocument();
  });

  test('the one-time password is shown before the dialog moves on', async () => {
    const { user, onCreated } = setup({ databaseResponse: { projectId: 'p1', noDatabase: false, status: 'PROVISIONING', password: 'pw-once-123' } });
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    await user.click(await screen.findByRole('button', { name: 'saved pw-once-123' }));
    expect(onCreated).toHaveBeenCalledWith(null);
  });

  test('Escape and the close button cannot dismiss the one-time password', async () => {
    const { user, onClose, onCreated } = setup({ databaseResponse: { projectId: 'p1', noDatabase: false, status: 'PROVISIONING', password: 'pw-once-123' } });
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    const saved = await screen.findByRole('button', { name: 'saved pw-once-123' });
    await user.keyboard('{Escape}');
    expect(screen.queryByRole('button', { name: 'Close' })).not.toBeInTheDocument();
    expect(onClose).not.toHaveBeenCalled();
    expect(saved).toBeInTheDocument();
    await user.click(saved);
    expect(onCreated).toHaveBeenCalledWith(null);
  });

  test('a database that failed to start says why and is not reported created', async () => {
    const { user, onCreated } = setup({ databaseResponse: { projectId: 'p1', noDatabase: true, status: 'FAILED', failureMessage: 'No capacity right now' } });
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('No capacity right now');
    expect(onCreated).not.toHaveBeenCalled();
  });

  test('a failed add with no server sentence never advises deleting the project', async () => {
    const { user, onCreated } = setup({ databaseResponse: { projectId: 'p1', noDatabase: true, status: 'FAILED', failureKind: 'timeout' } });
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Try adding it again');
    expect(onCreated).not.toHaveBeenCalled();
  });

  test("a full cluster's refusal shows the server's reason, not a generic line", async () => {
    const reason = 'not enough capacity right now — try again later or contact support';
    const { user, onCreated } = setup();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 400, data: { error: reason, status: 400 } } });
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(reason);
    expect(onCreated).not.toHaveBeenCalled();
  });

  test('a password that is too short is refused before anything is sent', async () => {
    const { user } = setup();
    await waitFor(() => expect(screen.getByRole('option', { name: 'PostgreSQL 16' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Engine and version'), 'pg:16');
    await user.type(screen.getByLabelText(/Database password/), 'short');
    await user.click(screen.getByRole('button', { name: 'Create database' }));
    expect(await screen.findByTestId('password-error')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('opens on the selected service, not on Close', () => {
    setup({ kind: 'storage' });
    expect(screen.getByRole('radio', { name: /Storage bucket/ })).toHaveFocus();
  });

  test('a bucket is made in one step and opened', async () => {
    const { user, onCreated } = setup({ kind: 'storage' });
    await user.type(screen.getByLabelText('Name'), 'avatars');
    await user.click(screen.getByRole('button', { name: 'Create bucket' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith({ kind: 'storage', id: 'avatars' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/storage/buckets', { name: 'avatars', public: false });
  });

  test('a bad bucket name is refused with the server rule, and nothing is sent', async () => {
    const { user } = setup({ kind: 'storage' });
    await user.type(screen.getByLabelText('Name'), 'Bad Name');
    await user.click(screen.getByRole('button', { name: 'Create bucket' }));
    expect(await screen.findByText('Use only lowercase letters, digits and hyphens.')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a site and functions continue on their own pages', async () => {
    const { user, onClose } = setup({ kind: 'site' });
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/project/p1/sites/new');
    expect(onClose).not.toHaveBeenCalled();
  });

  test('an app asks for its name first, then continues to step 2', async () => {
    const { user, changes } = setup({ kind: 'app' });
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(await screen.findByText('Use 2 to 50 lowercase letters, digits or hyphens, starting with a letter and ending with a letter or digit. Names starting with proj- are reserved.')).toBeInTheDocument();
    expect(changes).toEqual([]);
    await user.type(screen.getByLabelText('Name'), 'api');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(await screen.findByText('Step 2 of 2')).toBeInTheDocument();
    expect(screen.getByRole('dialog', { name: 'App from an image' })).toBeInTheDocument();
    expect(changes).toEqual([['app', 2]]);
  });

  test('Back from step 2 returns to the choice with the name kept', async () => {
    const { user } = setup({ kind: 'app' });
    await user.type(screen.getByLabelText('Name'), 'api');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await user.click(await screen.findByRole('button', { name: 'Back' }));
    expect(screen.getByLabelText('Name')).toHaveValue('api');
  });

  test('a deployed app is reported so its panel opens', async () => {
    const { user, onCreated } = setup({ kind: 'app' });
    await user.type(screen.getByLabelText('Name'), 'api');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await user.type(await screen.findByLabelText('Image'), 'nginx:1.27');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith({ kind: 'app', id: 'api' }));
  });

  test('landing on step 2 without a name goes back to step 1', async () => {
    const { changes } = setup({ kind: 'app', step: 2 });
    expect(await screen.findByLabelText('Name')).toBeInTheDocument();
    expect(changes).toEqual([['app', 1]]);
  });
});

describe('another database from Add a service (EXC-1214)', () => {
  const holding = (over: Partial<ProjectServices> = {}) => services({
    project: { projectId: 'p1', noDatabase: false, orgId: 'org-1' } as never, database: { projectId: 'p1' } as never, containerId: 'prj-1', ...over,
  });

  test('an admin goes on to the page that adds it', async () => {
    const { user } = setup({ services: holding(), kind: 'sibling' });
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/projects/prj-1');
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a Developer is told who can add one', () => {
    setup({ services: holding({ canAdmin: false }), kind: 'app' });
    expect(screen.getByTestId('add-another-database-admin-only')).toHaveTextContent('Only an org admin or owner can add another database.');
  });

  test('an admin, and a project without a database, are not told that', () => {
    setup({ services: holding(), kind: 'app' });
    expect(screen.queryByTestId('add-another-database-admin-only')).not.toBeInTheDocument();
  });
});

describe('Apps are marked Alpha and Functions Beta in Add a service', () => {
  const card = (value: string) => screen.getAllByRole('radio').find((r) => (r as HTMLInputElement).value === value)!.parentElement!;

  test('on their two cards, with the sentence, and on no other card', () => {
    setup();
    expect(card('app')).toHaveTextContent('Alpha');
    expect(card('app')).toHaveTextContent('Apps are in alpha, an early stage: things can change or stop working for a while, so do not run anything important on them yet.');
    expect(card('functions')).toHaveTextContent('Beta');
    expect(card('functions')).toHaveTextContent('Functions are in beta. They work, and we are still improving them. Test a change before you rely on it.');
    for (const other of ['database', 'site', 'storage']) expect(card(other)).not.toHaveTextContent(/are in (alpha|beta)/);
  });

  test('on the second step of an app', async () => {
    const { user } = setup({ kind: 'app' });
    await user.type(screen.getByLabelText('Name'), 'api');
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    const dialog = screen.getByRole('dialog', { name: 'App from an image' });
    expect(dialog.querySelector('[data-dialog-header]')).toHaveTextContent('Alpha');
  });
});
