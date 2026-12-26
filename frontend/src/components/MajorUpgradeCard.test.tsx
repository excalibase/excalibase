import { describe, test, expect, beforeEach, afterEach, vi } from 'vitest';
import { act, render, screen, waitFor, fireEvent } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MajorUpgradeCard } from './MajorUpgradeCard';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';
import type { DatabaseInstance, MajorUpgradeInfo, MajorUpgradeRun } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const UPGRADE_URL = '/provision/p-1/major-upgrade';

const project = {
  projectId: 'p-1',
  projectName: 'shop',
  orgId: 'o1',
  status: 'ACTIVE',
  postgresVersion: '16',
} as DatabaseInstance;

function info(overrides: Partial<MajorUpgradeInfo> = {}): MajorUpgradeInfo {
  return {
    engine: 'POSTGRESQL',
    deploymentMode: 'k8s',
    currentVersion: '16',
    targets: ['17'],
    supported: true,
    reason: '',
    blockers: [],
    downtime: 'The database is offline for a few minutes while the data is converted.',
    latest: null,
    ...overrides,
  };
}

function run(overrides: Partial<MajorUpgradeRun> = {}): MajorUpgradeRun {
  return {
    id: 'mu-1',
    projectId: 'p-1',
    engine: 'POSTGRESQL',
    fromVersion: '16',
    toVersion: '17',
    status: 'RUNNING',
    step: 'UPGRADE_CONVERTING',
    safetyBackupId: 'backup-42',
    converted: false,
    warnings: [],
    startedAt: '2026-10-29T10:00:00Z',
    ...overrides,
  };
}

async function acknowledge(user: ReturnType<typeof userEvent.setup>) {
  await user.click(await screen.findByTestId('major-upgrade-way-back-ack'));
}

const refusal = (status: number, data: unknown) => Object.assign(new Error('x'), { response: { status, data } });

function renderCard({
  responses = [info()] as Array<MajorUpgradeInfo | Error>,
  orgRole = 'admin',
}: { responses?: Array<MajorUpgradeInfo | Error>; orgRole?: string } = {}) {
  let call = 0;
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === UPGRADE_URL) {
      const answer = responses[Math.min(call, responses.length - 1)];
      call += 1;
      return answer instanceof Error ? Promise.reject(answer) : Promise.resolve({ data: answer } as never);
    }
    if (url === '/provision/p-1') return Promise.resolve({ data: project } as never);
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'O', slug: 'o', role: orgRole }] } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const invalidate = vi.spyOn(client, 'invalidateQueries');
  const card = (shown: DatabaseInstance) => (
    <QueryClientProvider client={client}>
      <MajorUpgradeCard project={shown} />
    </QueryClientProvider>
  );
  const view = render(card(project));
  const show = (shown: DatabaseInstance) => view.rerender(card(shown));
  return { show, client, invalidate, upgradeCalls: () => vi.mocked(api.get).mock.calls.filter(([url]) => url === UPGRADE_URL).length };
}

describe('MajorUpgradeCard', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'u1', username: 'u', role: 'user' } as never });
  });
  afterEach(() => vi.useRealTimers());

  test('a single host keeps its backups, and offers no snapshot it cannot make', async () => {
    renderCard({ responses: [info({ deploymentMode: 'docker' })] });
    const warning = await screen.findByTestId('major-upgrade-warning');
    expect(warning).toHaveTextContent(/new project on PostgreSQL 16/i);
    expect(warning).not.toHaveTextContent(/cannot be restored/i);
    expect(screen.queryByRole('button', { name: 'Download snapshot' })).not.toBeInTheDocument();
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    expect(screen.getByTestId('major-upgrade-card')).not.toHaveTextContent(/snapshot/i);
    await waitFor(() => expect(screen.getByTestId('major-upgrade-btn')).toBeEnabled());
  });

  test('says the older backups are lost and offers a snapshot', async () => {
    renderCard();
    const warning = await screen.findByTestId('major-upgrade-warning');
    expect(warning).toHaveTextContent(/the backups from before it, this one too, cannot be restored/i);
    expect(warning).toHaveTextContent(/cannot go back to a moment before the upgrade/i);
    expect(warning).toHaveTextContent(/to keep a copy of your data, download a snapshot now/i);
    expect(warning).toHaveTextContent(/does not hold everything/i);
    expect(warning).not.toHaveTextContent(/way back is/i);
    expect(warning).not.toHaveTextContent(/new project/i);
    const snapshot = screen.getByTestId('major-upgrade-snapshot');
    expect(snapshot).toHaveTextContent(/pg_restore/);
    expect(snapshot).toHaveTextContent(/users and sign-in data \(the auth schema\)/i);
    expect(snapshot).toHaveTextContent(/database logins and any other database/i);
  });

  test('a project that stops running can no longer be downloaded', async () => {
    const { show } = renderCard();
    const button = await screen.findByRole('button', { name: 'Download snapshot' });
    await waitFor(() => expect(button).toBeEnabled());
    show({ ...project, status: 'PAUSED' } as DatabaseInstance);
    expect(screen.getByRole('button', { name: 'Download snapshot' })).toBeDisabled();
  });

  test('a download that answers with a page says so in the card, until the next try', async () => {
    renderCard();
    const button = await screen.findByRole('button', { name: 'Download snapshot' });
    await waitFor(() => expect(button).toBeEnabled());
    const form = button.closest('form') as HTMLFormElement;
    const frame = screen.getByTitle('Snapshot download') as HTMLIFrameElement;
    expect(form.target).toBe(frame.name);

    fireEvent.load(frame); // the empty frame itself
    expect(screen.queryByTestId('major-upgrade-snapshot-failed')).not.toBeInTheDocument();
    fireEvent.submit(form);
    fireEvent.load(frame);
    expect(screen.getByTestId('major-upgrade-snapshot-failed')).toHaveTextContent(/did not start/i);
    fireEvent.submit(form);
    expect(screen.queryByTestId('major-upgrade-snapshot-failed')).not.toBeInTheDocument();
  });

  test('a dialog whose target is taken away cannot be confirmed', async () => {
    const user = userEvent.setup();
    const { client } = renderCard({ responses: [info(), info({ targets: ['18'] })] });
    await acknowledge(user);
    const button = screen.getByTestId('major-upgrade-btn');
    await waitFor(() => expect(button).toBeEnabled());
    await user.click(button);
    await user.type(screen.getByTestId('confirm-input'), 'p-1');
    expect(screen.getByTestId('modal-confirm')).toBeEnabled();
    void client.invalidateQueries({ queryKey: ['major-upgrade', 'p-1'] });
    await waitFor(() => expect(screen.getByTestId('modal-confirm')).toBeDisabled());
  });

  test('the snapshot button posts the complete custom export of this project', async () => {
    renderCard();
    const button = await screen.findByRole('button', { name: 'Download snapshot' });
    await waitFor(() => expect(button).toBeEnabled());
    const form = button.closest('form') as HTMLFormElement;
    expect(form).toHaveAttribute('method', 'post');
    expect(form.getAttribute('action')).toMatch(/\/provision\/p-1\/snapshot\/export$/);
    expect([...new FormData(form).entries()]).toEqual([['format', 'custom']]);
  });

  test('a member below Admin cannot download the snapshot', async () => {
    renderCard({ orgRole: 'developer' });
    await screen.findByTestId('major-upgrade-admin-only');
    expect(screen.getByRole('button', { name: 'Download snapshot' })).toBeDisabled();
  });

  test('the upgrade needs the tick, and another target clears it', async () => {
    const user = userEvent.setup();
    renderCard({ responses: [info({ currentVersion: '15', targets: ['16', '17'] })] });
    const button = await screen.findByTestId('major-upgrade-btn');
    const box = screen.getByRole('checkbox', { name: 'I have downloaded a snapshot, or I do not need a way back' });
    expect(box).not.toBeChecked();
    expect(button).toBeDisabled();
    await user.click(box);
    await waitFor(() => expect(button).toBeEnabled());

    await user.selectOptions(screen.getByTestId('major-upgrade-target'), '16');
    expect(box).not.toBeChecked();
    expect(button).toBeDisabled();
    await user.selectOptions(screen.getByTestId('major-upgrade-target'), '17');
    expect(box).not.toBeChecked();
  });

  test('another project starts unticked', async () => {
    const user = userEvent.setup();
    const other = { ...project, projectId: 'p-2' } as DatabaseInstance;
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url.endsWith('/major-upgrade')) return Promise.resolve({ data: info() } as never);
      if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'O', slug: 'o', role: 'admin' }] } as never);
      return Promise.resolve({ data: url.endsWith('p-2') ? other : project } as never);
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const card = (shown: DatabaseInstance) => (
      <QueryClientProvider client={client}>
        <MajorUpgradeCard project={shown} />
      </QueryClientProvider>
    );
    // Both projects are read once first, so neither switch passes through a spinner.
    const view = render(card(other));
    await screen.findByRole('checkbox');
    view.rerender(card(project));
    await acknowledge(user);
    view.rerender(card(other));
    await waitFor(() => expect(screen.getByRole('checkbox')).not.toBeChecked());
    view.rerender(card(project));
    await waitFor(() => expect(screen.getByRole('checkbox')).not.toBeChecked());
  });

  test('the dialog says the same', async () => {
    const user = userEvent.setup();
    renderCard();
    await acknowledge(user);
    const button = screen.getByTestId('major-upgrade-btn');
    await waitFor(() => expect(button).toBeEnabled());
    await user.click(button);
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent(/backups from before it cannot be restored/i);
    expect(dialog).toHaveTextContent(/cannot be undone/i);
    expect(dialog).not.toHaveTextContent(/backup is taken first/i);
  });

  test('a single host dialog keeps its text and needs no tick', async () => {
    const user = userEvent.setup();
    renderCard({ responses: [info({ deploymentMode: 'docker' })] });
    await screen.findByTestId('major-upgrade-warning');
    const button = screen.getByTestId('major-upgrade-btn');
    await waitFor(() => expect(button).toBeEnabled());
    await user.click(button);
    expect(screen.getByRole('dialog')).toHaveTextContent('A backup is taken first. The upgrade cannot be undone in place.');
    await user.type(screen.getByTestId('confirm-input'), 'p-1');
    expect(screen.getByTestId('modal-confirm')).toBeEnabled();
  });

  test.each(['FAILED', 'RUNNING'] as const)('a %s run adds no restore advice of its own where backups are dropped', async (status) => {
    const latest = run({ status, step: 'UPGRADE_WAITING', error: 'The server said what is true.' });
    renderCard({ responses: [info({ latest })] });
    const outcome = await screen.findByTestId(status === 'FAILED' ? 'major-upgrade-failed' : 'major-upgrade-waiting');
    expect(outcome).toHaveTextContent('The server said what is true.');
    expect(outcome).not.toHaveTextContent('backup-42');
    expect(outcome).not.toHaveTextContent('new project');
  });

  test('shows the current version, the downtime and what cannot be undone', async () => {
    renderCard();
    const card = await screen.findByTestId('major-upgrade-card');
    await waitFor(() => expect(card).toHaveTextContent('PostgreSQL 16'));
    expect(screen.getByTestId('major-upgrade-downtime')).toHaveTextContent('offline for a few minutes');
    const warning = screen.getByTestId('major-upgrade-warning');
    expect(warning).toHaveTextContent(/backup is taken first/i);
    expect(warning).toHaveTextContent(/cannot be undone/i);
  });

  test('an unsupported project shows the reason and no controls', async () => {
    renderCard({
      responses: [info({ engine: 'MYSQL', supported: false, targets: [], reason: 'MySQL projects cannot be upgraded to a new major yet.' })],
    });
    expect(await screen.findByTestId('major-upgrade-reason')).toHaveTextContent('MySQL projects cannot be upgraded');
    expect(screen.queryByTestId('major-upgrade-btn')).not.toBeInTheDocument();
    expect(screen.queryByTestId('major-upgrade-target')).not.toBeInTheDocument();
  });

  test('a project on the newest major says so and offers nothing', async () => {
    renderCard({ responses: [info({ currentVersion: '18', targets: [] })] });
    expect(await screen.findByTestId('major-upgrade-reason')).toHaveTextContent(/already on the newest/i);
    expect(screen.queryByTestId('major-upgrade-btn')).not.toBeInTheDocument();
  });

  test('defaults the target to the newest major offered and sends the one chosen', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { upgrade: run({ fromVersion: '15', toVersion: '16' }) } } as never);
    renderCard({ responses: [info({ currentVersion: '15', targets: ['16', '17'] })] });
    const select = await screen.findByTestId('major-upgrade-target');
    expect(select).toHaveValue('17');

    await user.selectOptions(select, '16');
    const button = screen.getByTestId('major-upgrade-btn');
    await acknowledge(user);
    await waitFor(() => expect(button).toBeEnabled());
    await user.click(button);
    await user.click(screen.getByTestId('modal-cancel'));
    expect(api.post).not.toHaveBeenCalled();

    await user.click(button);
    await user.type(screen.getByTestId('confirm-input'), 'p-1');
    await user.click(screen.getByTestId('modal-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(UPGRADE_URL, { targetVersion: '16', confirm: true }),
    );
  });

  test('blockers are listed and keep the button disabled', async () => {
    renderCard({ responses: [info({ blockers: ['the extension "foo" is not offered on newer majors'] })] });
    const list = await screen.findByTestId('major-upgrade-blockers');
    expect(list).toHaveTextContent(/fixed before/i);
    expect(list).toHaveTextContent('the extension "foo" is not offered');
    await waitFor(() => expect(screen.getByTestId('major-upgrade-btn')).toBeDisabled());
  });

  test('a member below Admin sees the card but cannot start an upgrade', async () => {
    renderCard({ orgRole: 'developer' });
    expect(await screen.findByTestId('major-upgrade-admin-only')).toBeInTheDocument();
    expect(screen.getByTestId('major-upgrade-btn')).toBeDisabled();
  });


  test('a run left open says why, with no spinner, and names the backup and the way out', async () => {
    const error =
      'the upgraded database has not started serving yet; the old one is kept and the upgrade is checked again every few minutes';
    renderCard({ responses: [info({ deploymentMode: 'docker', latest: run({ step: 'UPGRADE_WAITING', converted: true, error }) })] });

    const waiting = await screen.findByTestId('major-upgrade-waiting');
    expect(waiting).toHaveTextContent(error);
    expect(waiting).toHaveTextContent('backup-42');
    expect(waiting).toHaveTextContent('new project');
    expect(waiting).not.toHaveTextContent('Still converting');
    expect(waiting.querySelector('.animate-spin')).toBeNull();
    expect(screen.queryByTestId('major-upgrade-running')).toBeNull();
  });

  test('a run left open from before the error was kept still says it is waiting', async () => {
    renderCard({ responses: [info({ latest: run({ step: 'UPGRADE_WAITING', safetyBackupId: undefined }) })] });

    const waiting = await screen.findByTestId('major-upgrade-waiting');
    expect(waiting).toHaveTextContent('checked again every few minutes');
    expect(waiting).not.toHaveTextContent('new project');
  });

  test('starts only after the project name is typed exactly, and sends confirm', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { upgrade: run({ step: 'UPGRADE_CHECKING' }) } } as never);
    renderCard();

    const button = await screen.findByTestId('major-upgrade-btn');
    await acknowledge(user);
    await waitFor(() => expect(button).toBeEnabled());
    await user.click(button);

    // The project ID, as for a delete and a restore: the name does not confirm.
    await user.type(screen.getByTestId('confirm-input'), 'shop');
    expect(screen.getByTestId('modal-confirm')).toBeDisabled();
    await user.clear(screen.getByTestId('confirm-input'));
    await user.type(screen.getByTestId('confirm-input'), 'p-1');
    await user.click(screen.getByTestId('modal-confirm'));

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(UPGRADE_URL, { targetVersion: '17', confirm: true }),
    );
    expect(await screen.findByTestId('major-upgrade-running')).toHaveTextContent('Checking');
  });

  test('a refusal shows the server reason and its blockers', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(
      refusal(409, { error: 'The project has blockers.', blockers: ['the extension "bar" is not offered'] }),
    );
    renderCard();

    const button = await screen.findByTestId('major-upgrade-btn');
    await acknowledge(user);
    await waitFor(() => expect(button).toBeEnabled());
    await user.click(button);
    await user.type(screen.getByTestId('confirm-input'), 'p-1');
    await user.click(screen.getByTestId('modal-confirm'));

    const error = await screen.findByTestId('major-upgrade-start-error');
    expect(error).toHaveTextContent('The project has blockers.');
    expect(error).toHaveTextContent('the extension "bar" is not offered');
  });

  test('a running upgrade shows its step, polls every 5 s and refreshes the project when it ends', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { invalidate, upgradeCalls } = renderCard({
      responses: [
        info({ latest: run({ step: 'UPGRADE_CONVERTING' }) }),
        info({ currentVersion: '17', targets: [], latest: run({ status: 'COMPLETED', step: 'UPGRADE_FINISHING' }) }),
      ],
    });

    expect(await screen.findByTestId('major-upgrade-running')).toHaveTextContent('Converting the data');
    expect(screen.queryByTestId('major-upgrade-btn')).not.toBeInTheDocument();
    expect(upgradeCalls()).toBe(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });

    expect(await screen.findByTestId('major-upgrade-completed')).toBeInTheDocument();
    expect(upgradeCalls()).toBe(2);
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['project', 'p-1'] });
  });

  test('a finished upgrade stops polling', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const { upgradeCalls } = renderCard({
      responses: [info({ currentVersion: '17', targets: [], latest: run({ status: 'COMPLETED' }) })],
    });
    await screen.findByTestId('major-upgrade-completed');
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(upgradeCalls()).toBe(1);
  });

  test('a completed upgrade names the new version and lists its warnings', async () => {
    renderCard({
      responses: [
        info({
          currentVersion: '17',
          targets: [],
          latest: run({ status: 'COMPLETED', warnings: ['statistics are still being rebuilt'] }),
        }),
      ],
    });
    const done = await screen.findByTestId('major-upgrade-completed');
    expect(done).toHaveTextContent('PostgreSQL 17');
    expect(done).toHaveTextContent('statistics are still being rebuilt');
  });

  test('a rolled back upgrade says the database is back on the old version', async () => {
    renderCard({
      responses: [
        info({ latest: run({ status: 'ROLLED_BACK', step: 'UPGRADE_ROLLING_BACK', error: 'The data could not be converted.' }) }),
      ],
    });
    const outcome = await screen.findByTestId('major-upgrade-rolled-back');
    expect(outcome).toHaveTextContent('The upgrade did not complete; the database was put back on PostgreSQL 16');
    expect(outcome).toHaveTextContent('The data could not be converted.');
  });

  test('a failed upgrade shows the error and the backup taken before it', async () => {
    renderCard({
      responses: [info({ deploymentMode: 'docker', latest: run({ status: 'FAILED', error: 'The database did not start on 17.' }) })],
    });
    const outcome = await screen.findByTestId('major-upgrade-failed');
    expect(outcome).toHaveAttribute('role', 'alert');
    expect(outcome).toHaveTextContent('The database did not start on 17.');
    expect(outcome).toHaveTextContent('backup-42');
  });

  test('a failed read shows the server reason', async () => {
    renderCard({ responses: [refusal(500, { error: 'The upgrade state could not be read.' })] });
    expect(await screen.findByTestId('major-upgrade-load-error')).toHaveTextContent('The upgrade state could not be read.');
  });
  test('a running run without a step yet still reads as working', async () => {
    renderCard({ responses: [info({ latest: run({ step: undefined }) }), info({ latest: run({ status: 'COMPLETED' }) })] });
    expect(await screen.findByTestId('major-upgrade-running')).toHaveTextContent('Upgrading to PostgreSQL 17: Working');
  });

  test('a project that is not running cannot be upgraded and says why', async () => {
    vi.mocked(api.get).mockReset();
    const paused = { ...project, status: 'PAUSED' } as DatabaseInstance;
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === UPGRADE_URL) return Promise.resolve({ data: info() } as never);
      if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'O', slug: 'o', role: 'admin' }] } as never);
      return Promise.resolve({ data: paused } as never);
    });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MajorUpgradeCard project={paused} />
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId('major-upgrade-not-active')).toBeInTheDocument();
    expect(screen.getByTestId('major-upgrade-btn')).toBeDisabled();
  });

  test('a refused start reloads what the card shows', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(refusal(409, { error: 'a major upgrade of this project is already running' }));
    const { invalidate } = renderCard();
    await acknowledge(user);
    await waitFor(() => expect(screen.getByTestId('major-upgrade-btn')).toBeEnabled());
    await user.click(screen.getByTestId('major-upgrade-btn'));
    await user.type(screen.getByTestId('confirm-input'), 'p-1');
    await user.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByTestId('major-upgrade-start-error')).toHaveTextContent('already running');
    expect(invalidate).toHaveBeenCalledWith({ queryKey: expect.arrayContaining(['p-1']) });
  });
});
