import { describe, test, expect, vi, beforeEach } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { CopyDatabaseForm } from './CopyDatabaseForm';
import { api } from '../../api/client';
import { toLocalInput } from '../../utils/zonedInstant';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

// EXC-667: copy this database into a new project, as it is now, from its
// latest backup, or at a time.

const RUNNING = { id: 'job-1', sourceProjectId: 'p1', newProjectId: 'copy-1', mode: 'new_project', status: 'RUNNING', targetKind: 'now' };

function stubJob(job: Record<string, unknown>) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/provision/p1/backup/restore/job-1') return Promise.resolve({ data: job } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderForm(props: Partial<Parameters<typeof CopyDatabaseForm>[0]> = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <CopyDatabaseForm projectId="p1" {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const submit = () => screen.getByRole('button', { name: /Copy database/i });

// A half typed date as Chrome, Firefox and Safari report it: no value, no change event, only this mark.
const halfType = (field: HTMLElement, half: boolean) => {
  Object.defineProperty(field, 'validity', { configurable: true, value: { badInput: half } });
  fireEvent.keyUp(field);
};

describe('CopyDatabaseForm', () => {
  beforeEach(() => vi.clearAllMocks());

  test('copies the database as it is now by default, once named', async () => {
    stubJob(RUNNING);
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();

    expect(screen.getByRole('radio', { name: /As it is now/i })).toBeChecked();
    expect(screen.queryByLabelText(/Copy at/i)).not.toBeInTheDocument();
    expect(submit()).toBeDisabled();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'staging');
    await userEvent.click(submit());

    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/copy', { name: 'staging', point: 'now' });
  });

  test('copies the latest backup', async () => {
    stubJob(RUNNING);
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();

    await userEvent.click(screen.getByRole('radio', { name: /Latest backup/i }));
    await userEvent.type(screen.getByLabelText(/New project name/i), 'nightly');
    await userEvent.click(submit());

    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/copy', { name: 'nightly', point: 'latest' });
  });

  test('a copy at a time needs the time and sends it with its zone', async () => {
    stubJob(RUNNING);
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();

    await userEvent.click(screen.getByRole('radio', { name: /A point in time/i }));
    await userEvent.type(screen.getByLabelText(/New project name/i), 'before');
    expect(submit()).toBeDisabled();
    const at = '2026-10-29T10:00:00.000Z';
    await userEvent.type(screen.getByLabelText(/Copy at/i), toLocalInput(at));
    await userEvent.click(submit());

    const [url, body] = vi.mocked(api.post).mock.calls[0] as [string, { name: string; point: string; targetTime: string }];
    expect(url).toBe('/provision/p1/backup/copy');
    expect(body.point).toBe('time');
    expect(new Date(body.targetTime).toISOString()).toBe(at);
  });

  test('a year that is too long is said beside the field, and the copy waits for a right one', async () => {
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'then');
    await userEvent.click(screen.getByRole('radio', { name: /time/i }));
    const time = screen.getByLabelText(/Copy at/i);
    fireEvent.change(time, { target: { value: '12026-12-04T12:00' } });
    fireEvent.blur(time);
    expect(screen.getByRole('alert')).toHaveTextContent('This is not a complete date: fill in every part, and write the year with four digits.');
    expect(time).toHaveValue('12026-12-04T12:00');
    expect(submit()).toBeDisabled();

    fireEvent.change(time, { target: { value: '2026-12-04T12:00' } });
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.getByLabelText(/New project name/i)).toHaveValue('then');
    expect(submit()).toBeEnabled();
  });

  test('a half typed time is said beside the field, and is forgotten with it', async () => {
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'then');
    await userEvent.click(screen.getByRole('radio', { name: /time/i }));
    halfType(screen.getByLabelText(/Copy at/i), true);
    expect(submit()).toBeDisabled();
    fireEvent.blur(screen.getByLabelText(/Copy at/i));
    expect(screen.getByRole('alert')).toHaveTextContent(/not a complete date/);
    expect(screen.getByLabelText(/Copy at/i)).toBeInvalid();

    await userEvent.click(screen.getByRole('radio', { name: /As it is now/i }));
    expect(submit()).toBeEnabled();
    await userEvent.click(screen.getByRole('radio', { name: /time/i }));
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('a MySQL copy at a time is bounded by the backup window', async () => {
    const backupWindow = { earliest: '2026-10-11T00:00:00Z', latest: '2026-10-11T12:00:00Z' };
    renderForm({ engine: 'mysql', restoreWindow: backupWindow });
    await userEvent.click(screen.getByRole('radio', { name: /A point in time/i }));

    const field = screen.getByLabelText(/Copy at/i);
    expect(field).toHaveAttribute('min', toLocalInput(backupWindow.earliest));
    expect(field).toHaveAttribute('max', toLocalInput(backupWindow.latest));
  });

  test('a copy of a paused database at a time ends at its latest moment', async () => {
    const backupWindow = { earliest: '2026-10-11T00:00:00Z', latest: '2026-10-11T12:00:00Z' };
    renderForm({ restoreWindow: backupWindow });
    await userEvent.click(screen.getByRole('radio', { name: /A point in time/i }));
    const field = screen.getByLabelText(/Copy at/i);
    expect(field).toHaveAttribute('max', toLocalInput(backupWindow.latest));
    expect(field).not.toHaveAttribute('min');
  });

  test('says that logins created inside the database keep their passwords', () => {
    renderForm();
    expect(screen.getByTestId('copy-logins-note')).toHaveTextContent(/keep their passwords/i);
  });

  test('a refusal is shown as the server words it', async () => {
    vi.mocked(api.post).mockRejectedValueOnce({
      message: 'Request failed with status code 409',
      response: { status: 409, data: { error: 'copies are made from backups; turn on backups for this database first' } },
    });
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'x');
    await userEvent.click(submit());

    expect(await screen.findByRole('alert')).toHaveTextContent('turn on backups for this database first');
  });

  test('reports the backup taken for the copy while it runs', async () => {
    stubJob({ ...RUNNING, currentStep: 'SOURCE_BACKUP' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'staging');
    await userEvent.click(submit());

    expect(await screen.findByText(/Taking a backup of the database as it is now/i)).toBeInTheDocument();
    expect(submit()).toBeDisabled();
  });

  test('links the copy once it is ready', async () => {
    stubJob({ ...RUNNING, status: 'COMPLETED' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'staging');
    await userEvent.click(submit());

    const link = await screen.findByRole('link', { name: /Open the copy/i });
    expect(link).toHaveAttribute('href', '/project/copy-1');
    // The name is cleared so a second click does not make a second copy.
    expect(screen.getByLabelText(/New project name/i)).toHaveValue('');
    expect(submit()).toBeDisabled();
  });

  test('a progress check that fails says so instead of spinning', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('network down'));
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'staging');
    await userEvent.click(submit());

    expect(await screen.findByRole('alert')).toHaveTextContent(/Could not check the copy's progress/i);
  });

  test('a failed copy says why', async () => {
    stubJob({ ...RUNNING, status: 'FAILED', failureReason: 'the backup taken for the copy did not complete, so no copy was made; try again' });
    vi.mocked(api.post).mockResolvedValueOnce({ data: RUNNING } as never);
    renderForm();
    await userEvent.type(screen.getByLabelText(/New project name/i), 'staging');
    await userEvent.click(submit());

    expect(await screen.findByText(/The copy failed: the backup taken for the copy did not complete/i)).toBeInTheDocument();
  });
});
