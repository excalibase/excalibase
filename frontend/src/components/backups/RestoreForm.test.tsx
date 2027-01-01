import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RestoreForm } from './RestoreForm';
import { api } from '../../api/client';
import { toLocalInput } from '../../utils/zonedInstant';
import { withLocalTimes } from '../../utils/instant';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const IN_PLACE_JOB = {
  id: 'job-9',
  sourceProjectId: 'p1',
  newProjectId: 'p1',
  mode: 'in_place',
  status: 'RUNNING',
  targetKind: 'time',
};
const LIMIT = {
  message: 'Request failed with status code 409',
  response: {
    status: 409,
    data: {
      error: 'Your plan allows 1 project and it is in use by "shop" (running); delete one to free a slot, or move to a larger plan; restore into this project instead, which replaces its current data',
      code: 'project_limit_reached',
    },
  },
};

function stubJob(job: Record<string, unknown>) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url.startsWith('/provision/p1/backup/restore/')) return Promise.resolve({ data: job } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderPage(props: Partial<React.ComponentProps<typeof RestoreForm>> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <RestoreForm projectId="p1" {...props} />
    </QueryClientProvider>,
  );
}

async function openRestoreTab() {
  renderPage();
}

describe('RestoreForm on a plan at its project limit', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the refusal stays on screen and offers restoring into this project', async () => {
    stubJob(IN_PLACE_JOB);
    vi.mocked(api.post).mockRejectedValueOnce(LIMIT);
    await openRestoreTab();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'copy');
    await userEvent.click(screen.getByRole('button', { name: /Restore Latest Backup/i }));

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('Your plan allows 1 project');
    await userEvent.click(within(alert).getByRole('button', { name: /Restore into this project instead/i }));

    expect(screen.getByRole('radio', { name: /This project/i })).toBeChecked();
    expect(screen.queryByLabelText(/New project name/i)).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Replace this project's data/i })).toBeDisabled();
  });

  test('restoring into this project asks for consent, then sends the replace once', async () => {
    stubJob({ ...IN_PLACE_JOB, currentStep: 'SAFETY_BACKUP' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: IN_PLACE_JOB } as never);
    await openRestoreTab();
    await userEvent.click(screen.getByRole('radio', { name: /This project/i }));
    const submit = screen.getByRole('button', { name: /Replace this project's data/i });
    expect(submit).toBeDisabled();

    await userEvent.click(screen.getByRole('checkbox', { name: /I understand/i }));
    await userEvent.click(submit);

    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/restore', {
      mode: 'in_place',
      confirmReplace: true,
      targetTime: undefined,
    });
    const result = await screen.findByTestId('restore-result');
    expect(result).toHaveTextContent(/Taking a backup of the current data first/);
    expect(screen.getByRole('button', { name: /Restore running/i })).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: /Restore running/i }));
    expect(api.post).toHaveBeenCalledTimes(1);
  });

  // EXC-1252: what the project's own visitors see meanwhile, said before the click and only for a replace.
  test('replacing this project says what visitors see until it is finished', async () => {
    await openRestoreTab();
    const sentence = /visitors may see "not found" or "being restored"/i;
    expect(screen.queryByText(sentence)).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole('radio', { name: /This project/i }));

    expect(screen.getByText(sentence)).toBeInTheDocument();
  });

  test('says that the database is closed while the database is replaced', async () => {
    stubJob({ ...IN_PLACE_JOB, currentStep: 'STOPPING_WRITES' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: IN_PLACE_JOB } as never);
    await openRestoreTab();
    await userEvent.click(screen.getByRole('radio', { name: /This project/i }));
    await userEvent.click(screen.getByRole('checkbox', { name: /I understand/i }));
    await userEvent.click(screen.getByRole('button', { name: /Replace this project's data/i }));

    expect(await screen.findByTestId('restore-result')).toHaveTextContent(/It is offline until the restore ends/);
  });

  test('a completed replace says the project now holds the restored data', async () => {
    stubJob({ ...IN_PLACE_JOB, status: 'COMPLETED' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: IN_PLACE_JOB } as never);
    await openRestoreTab();
    await userEvent.click(screen.getByRole('radio', { name: /This project/i }));
    await userEvent.click(screen.getByRole('checkbox', { name: /I understand/i }));
    await userEvent.click(screen.getByRole('button', { name: /Replace this project's data/i }));

    expect(await screen.findByText(/This project's data has been restored/)).toBeInTheDocument();
    expect(screen.queryByText(/New instance/)).not.toBeInTheDocument();
  });

  test('a rolled-back replace shows its reason', async () => {
    stubJob({ ...IN_PLACE_JOB, status: 'FAILED', failureReason: 'the restore did not complete, so the project was put back as it was just before it (backup b-1)' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: IN_PLACE_JOB } as never);
    await openRestoreTab();
    await userEvent.click(screen.getByRole('radio', { name: /This project/i }));
    await userEvent.click(screen.getByRole('checkbox', { name: /I understand/i }));
    await userEvent.click(screen.getByRole('button', { name: /Replace this project's data/i }));

    expect(await screen.findByText(/put back as it was just before it/)).toBeInTheDocument();
  });
});

describe('RestoreForm progress', () => {
  beforeEach(() => vi.clearAllMocks());

  test('an internal step name is never shown', async () => {
    stubJob({ id: 'job-1', status: 'RUNNING', newProjectId: 'proj-new', currentStep: 'delegate-to-adapter' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: { id: 'job-1', status: 'RUNNING', newProjectId: 'proj-new' } } as never);
    await openRestoreTab();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'copy');
    await userEvent.click(screen.getByRole('button', { name: /Restore Latest Backup/i }));

    const result = await screen.findByTestId('restore-result');
    expect(result).toHaveTextContent(/Restore started/);
    expect(document.body).not.toHaveTextContent('delegate-to-adapter');
  });

  test('a copy that is running cannot be started again', async () => {
    stubJob({ id: 'job-1', status: 'RUNNING', newProjectId: 'proj-new', currentStep: 'RESTORING_DATABASE' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: { id: 'job-1', status: 'RUNNING', newProjectId: 'proj-new' } } as never);
    await openRestoreTab();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'copy');
    await userEvent.click(screen.getByRole('button', { name: /Restore Latest Backup/i }));

    await screen.findByTestId('restore-result');
    expect(screen.getByRole('button', { name: /Restore running/i })).toBeDisabled();
    expect(screen.getByTestId('restore-result')).toHaveTextContent(/Restoring the database/);
  });

  test('a duplicate the server refuses is explained', async () => {
    stubJob(IN_PLACE_JOB);
    vi.mocked(api.post).mockRejectedValueOnce({
      response: { status: 409, data: { error: 'a restore of this project is already running; wait for it to finish' } },
    });
    await openRestoreTab();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'copy');
    await userEvent.click(screen.getByRole('button', { name: /Restore Latest Backup/i }));

    expect(await screen.findByRole('alert')).toHaveTextContent('already running');
    expect(screen.queryByRole('button', { name: /Restore into this project instead/i })).not.toBeInTheDocument();
  });
});

// Owner decision (ADR 0041): a MySQL project restores to a time inside its
// backup window, and says which window that is.
describe('RestoreForm on a MySQL project', () => {
  beforeEach(() => vi.clearAllMocks());

  function renderMySQL(window?: { earliest: string; latest: string; gaps?: { from: string; to: string }[] }) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <RestoreForm projectId="p1" engine="mysql" restoreWindow={window} />
      </QueryClientProvider>,
    );
  }

  test('names the backup window and bounds the time to it', () => {
    const window = { earliest: '2026-10-11T00:00:00Z', latest: '2026-10-11T12:00:00Z' };
    renderMySQL(window);
    const note = screen.getByTestId('restore-window');
    expect(note).toHaveTextContent(
      `Point-in-time within the backup window: ${new Date(window.earliest).toLocaleString()} – ${new Date(window.latest).toLocaleString()}`,
    );
    const time = screen.getByLabelText(/Target time/i);
    expect(time).toHaveAttribute('min', toLocalInput(window.earliest));
    expect(time).toHaveAttribute('max', toLocalInput(window.latest));
    expect(screen.queryByText(/Point-in-Time Recovery \(PITR\)/)).not.toBeInTheDocument();
  });

  test('names the stretches inside the window that cannot be restored to', () => {
    const gap = { from: '2026-10-11T02:00:00Z', to: '2026-10-11T06:00:00Z' };
    renderMySQL({ earliest: '2026-10-11T00:00:00Z', latest: '2026-10-11T12:00:00Z', gaps: [gap] });
    expect(screen.getByTestId('restore-window')).toHaveTextContent(
      `Not restorable: after ${new Date(gap.from).toLocaleString()} and before ${new Date(gap.to).toLocaleString()}.`,
    );
  });

  test('says when no backup has completed yet', () => {
    renderMySQL(undefined);
    expect(screen.getByTestId('restore-window')).toHaveTextContent('No backup has completed yet');
  });

  test('an empty confirmation name never confirms, typed or not', async () => {
    renderPage({ initialMode: 'in_place', confirmName: '' });
    expect(screen.getByRole('button', { name: /Replace this project's data/i })).toBeDisabled();
  });
});

// EXC-1561: a paused Postgres or DocumentDB database has an end it can be restored to.
describe('RestoreForm on a paused database', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each([false, true])('says the latest time and lets no later one be chosen (DocumentDB: %s)', (documentDb) => {
    const window = { earliest: '2026-10-10T12:00:30Z', latest: '2026-10-11T12:13:14.123456Z' };
    renderPage({ restoreWindow: window, documentDb });
    expect(screen.getByTestId('restore-window')).toHaveTextContent(
      `This database is paused. The latest time it can be restored to is ${withLocalTimes(window.latest)}.`,
    );
    const time = screen.getByLabelText(/Target time/i);
    expect(time).toHaveAttribute('max', toLocalInput(window.latest));
    expect(time).not.toHaveAttribute('min');
  });

  test('a running database has no such end', () => {
    renderPage();
    expect(screen.queryByTestId('restore-window')).not.toBeInTheDocument();
    expect(screen.getByLabelText(/Target time/i)).not.toHaveAttribute('max');
  });
});

describe('RestoreForm with nothing chosen says which backup it goes back to', () => {
  beforeEach(() => vi.clearAllMocks());
  const LATEST = { id: 'proj-backup-20261220-073953', at: '2026-12-20T07:40:20Z' };

  test('names the backup and says later changes are lost, before the click', () => {
    renderPage({ initialMode: 'in_place', confirmName: 'desk-pg', latestBackup: LATEST });
    const note = screen.getByTestId('restore-latest');
    expect(note).toHaveTextContent(LATEST.id);
    expect(note).toHaveTextContent(/Everything written after that time is lost/);
  });

  test('with no completed backup the restore cannot be started', async () => {
    renderPage({ initialMode: 'in_place', confirmName: 'desk-pg', latestBackup: null });
    expect(screen.getByTestId('restore-latest-none')).toHaveTextContent(/nothing to go back to/);
    await userEvent.type(screen.getByLabelText(/Type desk-pg to confirm/i), 'desk-pg');
    expect(screen.getByRole('button', { name: /Replace this project's data/i })).toBeDisabled();
  });

  test('a chosen backup hides the time field and the sentence about leaving it blank', () => {
    renderPage({ initialMode: 'in_place', confirmName: 'desk-pg', latestBackup: LATEST, backupId: 'older' });
    expect(screen.queryByLabelText(/Target Time/)).not.toBeInTheDocument();
    expect(screen.queryByText(/target time/i)).not.toBeInTheDocument();
  });

  test('a chosen time or backup does not show it', async () => {
    renderPage({ initialMode: 'in_place', confirmName: 'desk-pg', latestBackup: LATEST, backupId: 'older' });
    expect(screen.queryByTestId('restore-latest')).toBeNull();
  });
});

describe('the latest backup of a run started by hand (EXC-1070)', () => {
  test.each(['manual-20261224-101010', 'moco-backup-proj-abc-mysql-manual-20261224101010', 'scheduled-100001'])('is named by its date and time, not as %s', (id) => {
    renderPage({ latestBackup: { id, at: '2026-12-24T10:10:10Z' } });
    expect(screen.getByTestId('restore-latest')).toHaveTextContent(/Goes back to the backup from .*2026/);
    expect(screen.getByTestId('restore-latest')).not.toHaveTextContent(/manual|moco|scheduled-/);
  });
});
