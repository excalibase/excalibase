import { describe, test, expect, vi, beforeEach } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RestoreForm } from './RestoreForm';
import { useProjectRoom } from './useProjectRoom';
import { api } from '../../api/client';
import { toLocalInput } from '../../utils/zonedInstant';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('./useProjectRoom', () => ({ useProjectRoom: vi.fn() }));

function renderForm(extra: Partial<Parameters<typeof RestoreForm>[0]> = {}, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  render(
    <QueryClientProvider client={client}>
      <RestoreForm projectId="p1" initialMode="in_place" {...extra} />
    </QueryClientProvider>,
  );
}

// A half typed date as Chrome, Firefox and Safari report it: no value, no change event, only this mark.
const halfType = (field: HTMLElement, half: boolean) => {
  Object.defineProperty(field, 'validity', { configurable: true, value: { badInput: half } });
  fireEvent.keyUp(field);
};

// The owner's rule: the two ways to restore differ in downtime and cost, and both are said before the choice.
describe('the choice of where to restore', () => {
  beforeEach(() => vi.mocked(useProjectRoom).mockReturnValue({ full: false }));

  test('a full plan with several projects says so in the plural', () => {
    vi.mocked(useProjectRoom).mockReturnValue({ full: true, limit: 5 });
    renderForm();
    expect(screen.getByRole('radio', { name: /A new project/ })).toHaveAccessibleName(/Your plan allows 5 projects and they are in use:/);
  });

  test('says for each what it costs and what happens to the data, this project first and selected', () => {
    renderForm();

    const [first, second] = screen.getAllByRole('radio');
    expect(first).toBeChecked();
    expect(first).toHaveAccessibleName(/This project\s*Offline for a few minutes, no extra charge\. Your current data is replaced; the address and apps stay the same\./);
    expect(second).toHaveAccessibleName(/A new project\s*No downtime\. A new project with its own database, counted and charged like any other\. Move your app over, then delete the old one\./);
    expect(second).toHaveAccessibleName(/Changes made in the old database after the restore point are not in the new one\./);
    expect(second).toHaveAccessibleName(/Needs a free project on your plan\./);
  });

  test('a year that is too long is said beside the field, and the restore waits for a right one', async () => {
    renderForm({ initialMode: 'new_project' });
    await userEvent.type(screen.getByLabelText(/New project name/), 'orders copy');
    const time = screen.getByLabelText(/Target Time/);
    fireEvent.change(time, { target: { value: '202612-12-04T12:00' } });
    expect(screen.getByRole('button', { name: 'Restore to Point in Time' })).toBeDisabled();
    expect(screen.queryByText(/mode enabled/)).not.toBeInTheDocument();
    fireEvent.blur(time);
    expect(screen.getByRole('alert')).toHaveTextContent('This is not a complete date: fill in every part, and write the year with four digits.');
    expect(time).toHaveValue('202612-12-04T12:00');
    expect(screen.getByRole('button', { name: 'Restore to Point in Time' })).toBeDisabled();

    fireEvent.change(time, { target: { value: '2026-12-04T12:00' } });
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(screen.getByLabelText(/New project name/)).toHaveValue('orders copy');
    expect(screen.getByRole('button', { name: 'Restore to Point in Time' })).toBeEnabled();
  });

  test.each(['in_place', 'new_project'] as const)('a half typed time never means the latest backup, %s', async (initialMode) => {
    vi.mocked(api.get).mockResolvedValue({ data: { keys: [] } } as never);
    renderForm({ initialMode, confirmName: 'orders', latestBackup: { id: 'b1', at: '2026-12-03T12:00:00Z' } });
    await userEvent.type(screen.getByLabelText(initialMode === 'in_place' ? /Type orders to confirm/ : /New project name/), 'orders');
    const button = screen.getByRole('button', { name: /Replace this project's data|Restore Latest Backup/ });
    expect(button).toBeEnabled();
    const time = screen.getByLabelText(/Target Time/);

    halfType(time, true);
    expect(button).toBeDisabled();
    expect(screen.queryByText(/Goes back to the backup from/)).not.toBeInTheDocument();
    expect(screen.queryByText(/none is lost/)).not.toBeInTheDocument();
    fireEvent.blur(time);
    expect(screen.getByRole('alert')).toHaveTextContent('This is not a complete date: fill in every part, and write the year with four digits.');
    await userEvent.click(button);
    expect(api.post).not.toHaveBeenCalled();

    halfType(time, false);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(button).toBeEnabled();
  });

  test('a time is called wrong only once the field is left, and a screen reader hears it with the field', () => {
    renderForm({ initialMode: 'new_project' });
    const time = screen.getByLabelText(/Target Time/);
    halfType(time, true);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(time).not.toBeInvalid();

    fireEvent.blur(time);
    expect(screen.getByRole('alert')).toBeInTheDocument();
    expect(time).toBeInvalid();
    expect(time).toHaveAccessibleDescription(screen.getByRole('alert').textContent!);

    halfType(time, false);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    halfType(time, true);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('a half typed time that is emptied in one go switches the button on at once', async () => {
    renderForm({ initialMode: 'new_project', latestBackup: { id: 'b1', at: '2026-12-03T12:00:00Z' } });
    await userEvent.type(screen.getByLabelText(/New project name/), 'orders');
    const time = screen.getByLabelText(/Target Time/);
    halfType(time, true);
    expect(screen.getByRole('button', { name: 'Restore to Point in Time' })).toBeDisabled();

    Object.defineProperty(time, 'validity', { configurable: true, value: { badInput: false } });
    fireEvent.input(time);
    expect(screen.getByRole('button', { name: 'Restore Latest Backup' })).toBeEnabled();
  });

  test("a full plan is said in the server's words and number, and the server still decides", async () => {
    vi.mocked(useProjectRoom).mockReturnValue({ full: true, limit: 1 });
    renderForm();

    const second = screen.getByRole('radio', { name: /A new project/ });
    expect(second).toHaveAccessibleName(/Your plan allows 1 project and it is in use: restore into this project, delete one to free a slot, or move to a larger plan\./);
    expect(second).not.toHaveAccessibleName(/seems/);
    await userEvent.click(second);
    await userEvent.type(screen.getByLabelText(/New project name/i), 'copy');

    expect(screen.getByRole('button', { name: /Restore Latest Backup/i })).toBeEnabled();
  });

  test('says before a restore of this project what goes back in time and what stays revoked', async () => {
    renderForm();

    const note = screen.getByTestId('restore-goes-back');
    expect(note).toHaveTextContent('API keys made after the restore point are gone.');
    expect(note).toHaveTextContent('Everyone using your app signs in again, and users deleted or passwords changed since the restore point come back as they were.');
    expect(note).toHaveTextContent('Whether a user can sign in, and database logins you made with SQL, are as they were then too.');
    expect(note).toHaveTextContent('API keys you revoked stay revoked.');
    expect(note).toHaveTextContent('If you replaced a key since the restore point, make a new one after the restore.');

    await userEvent.click(screen.getByRole('radio', { name: /A new project/ }));
    expect(screen.queryByTestId('restore-goes-back')).toBeNull();
  });

  // EXC-1546: a site that used a newer key was refused after the restore, and the box had named no number.
  describe('names how many API keys go', () => {
    const made = (...days: number[]) => vi.mocked(api.get).mockResolvedValue({ data: { keys: days.map((d) => ({ id: d, keyPrefix: 'a', keyType: 'secret', name: 'k', createdAt: `2026-12-0${d}T10:00:00Z` })) } } as never);
    const note = () => screen.getByTestId('restore-goes-back');
    const latestBackup = { id: 'b1', at: '2026-12-03T12:00:00Z' };

    test.each([['Postgres', undefined], ['MySQL', 'mysql' as const]])('back to the latest backup, %s', async (_name, engine) => {
      made(1, 4, 5);
      renderForm({ latestBackup, engine });
      await waitFor(() => expect(note()).toHaveTextContent('2 API keys made after the restore point are gone.'));
      if (engine) expect(note()).not.toHaveTextContent('Realtime');
      else expect(note()).toHaveTextContent('Realtime is on for the tables it was on for then.');
    });

    test('the number follows the chosen time', async () => {
      made(1, 4, 5);
      renderForm({ latestBackup });
      await waitFor(() => expect(note()).toHaveTextContent('2 API keys made'));
      fireEvent.change(screen.getByLabelText(/Target Time/), { target: { value: toLocalInput('2026-12-04T12:00:00Z') } });
      expect(note()).toHaveTextContent('1 API key made after the restore point is gone.');
      fireEvent.change(screen.getByLabelText(/Target Time/), { target: { value: toLocalInput('2026-12-06T12:00:00Z') } });
      expect(note()).toHaveTextContent('No API key was made after the restore point, so none is lost.');
      fireEvent.change(screen.getByLabelText(/Target Time/), { target: { value: '' } });
      expect(note()).toHaveTextContent('2 API keys made after the restore point are gone.');
    });

    test('a backup chosen from the list counts from its own time, not from the latest', async () => {
      made(1, 4, 5);
      renderForm({ latestBackup, backupId: 'b0', backupAt: '2026-11-30T12:00:00Z' });
      await waitFor(() => expect(note()).toHaveTextContent('Up to 3 API keys made after the restore point are gone.'));
    });

    test('a MySQL backup from the list is its start, so the number is exact', async () => {
      made(1, 4, 5);
      renderForm({ engine: 'mysql', backupId: 'b0', backupAt: '2026-11-30T12:00:00Z' });
      await waitFor(() => expect(note()).toHaveTextContent(/^3 API keys made after the restore point are gone\./));
    });

    test('DocumentDB: the live collections are not in the database, so nothing is said of realtime', async () => {
      made(1, 4, 5);
      renderForm({ latestBackup, documentDb: true });
      await waitFor(() => expect(note()).toHaveTextContent('2 API keys made after the restore point are gone.'));
      expect(note()).not.toHaveTextContent('Realtime');
    });

    describe('claims no number, and never that none is lost', () => {
      const SAFE = /^API keys made after the restore point are gone\./;
      // The list as another page of this tab read it a moment ago: one old key.
      const readBefore = () => {
        const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
        client.setQueryData(['sdk-keys', 'p1'], [{ id: 1, keyPrefix: 'a', keyType: 'secret', name: 'k', createdAt: '2026-12-01T10:00:00Z' }]);
        return client;
      };

      test('when the new read fails and an earlier list is there', async () => {
        vi.mocked(api.get).mockRejectedValue(new Error('down'));
        const client = readBefore();
        renderForm({ latestBackup }, client);
        expect(note()).toHaveTextContent(SAFE);
        await waitFor(() => expect(client.getQueryState(['sdk-keys', 'p1'])?.status).toBe('error'));
        expect(note()).toHaveTextContent(SAFE);
      });

      test('from a list under a minute old: it is asked again, and a key made since is counted', async () => {
        made(1, 4);
        renderForm({ latestBackup }, readBefore());
        expect(note()).toHaveTextContent(SAFE);
        await waitFor(() => expect(note()).toHaveTextContent('1 API key made after the restore point is gone.'));
      });

      test.each(['12026-12-04T12:00', '202612-12-04T12:00'])('while the typed year is too long (%s), and the box stays with what was typed', async (typed) => {
        made(1, 4, 5);
        renderForm({ latestBackup, confirmName: 'orders' });
        await userEvent.type(screen.getByLabelText(/Type orders to confirm/), 'orders');
        await waitFor(() => expect(note()).toHaveTextContent('2 API keys made'));
        const time = screen.getByLabelText(/Target Time/);
        fireEvent.change(time, { target: { value: typed } });
        expect(note()).toHaveTextContent(SAFE);
        expect(time).toHaveValue(typed);
        expect(screen.getByLabelText(/Type orders to confirm/)).toHaveValue('orders');
        fireEvent.change(time, { target: { value: toLocalInput('2026-12-04T12:00:00Z') } });
        expect(note()).toHaveTextContent('1 API key made after the restore point is gone.');
      });

      test("when a key's time cannot be read", async () => {
        vi.mocked(api.get).mockResolvedValue({ data: { keys: [{ id: 1, keyPrefix: 'a', keyType: 'secret', name: 'k', createdAt: '' }] } } as never);
        const client = readBefore();
        renderForm({ latestBackup }, client);
        await waitFor(() => expect(client.getQueryData<{ createdAt: string }[]>(['sdk-keys', 'p1'])?.[0].createdAt).toBe(''));
        expect(note()).toHaveTextContent(SAFE);
      });
    });

    test('with no list or no known time it says that newer keys go, and claims no number', async () => {
      vi.mocked(api.get).mockRejectedValue(new Error('down'));
      renderForm({ latestBackup });
      await waitFor(() => expect(api.get).toHaveBeenCalled());
      expect(note()).toHaveTextContent('API keys made after the restore point are gone.');
      expect(note()).not.toHaveTextContent(/\d|No API key/);
    });
  });
});
