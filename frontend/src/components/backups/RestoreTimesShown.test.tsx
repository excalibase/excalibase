import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RestoreForm } from './RestoreForm';
import { CopyDatabaseForm } from './CopyDatabaseForm';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('./useProjectRoom', () => ({ useProjectRoom: () => ({ full: false }) }));

// The server names times in UTC and the field takes local time, so a UTC time read and typed is another moment
// (EXC-1603). The sentences are the server's own: server-go/internal/service, the file named with each.
const home = process.env.TZ;

const live = (form: React.ReactElement) => render(
  <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>{form}</QueryClientProvider>,
);

async function restoreTo(typed: string, engine?: 'mysql') {
  live(<RestoreForm projectId="p1" engine={engine} initialMode="in_place" confirmName="p1" />);
  await userEvent.type(screen.getByLabelText(/Type p1 to confirm/), 'p1');
  fireEvent.change(screen.getByLabelText(/Target time/i), { target: { value: typed } });
  await userEvent.click(screen.getByRole('button', { name: /Replace this project/ }));
}
const refused = async (sentence: string, engine?: 'mysql') => {
  vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: sentence } } });
  await restoreTo('2027-01-01T16:40:00', engine);
  return (await screen.findByRole('alert')).textContent;
};

describe('the times in a refused restore', () => {
  beforeEach(() => {
    process.env.TZ = 'Asia/Ho_Chi_Minh';
    vi.mocked(api.post).mockReset();
    vi.mocked(api.get).mockResolvedValue({ data: { keys: [] } } as never);
  });
  afterEach(() => { process.env.TZ = home; });

  // mysql_replay_limit.go, mysql_backup_catalog.go (twice), mysql_binlog_tail.go; backup_docker_history.go,
  // backup_adapter_docker_restore.go, backup_archive_abandoned.go, restore_stopped_source.go
  test.each<[string, 'mysql' | undefined, string, string]>([
    ['MySQL, changes lost', 'mysql', 'Some changes made before that time would be missing, so nothing was changed. You can restore to 2027-01-01T09:33:03Z or 2027-01-01T09:36:10Z, exactly a backup, or take a backup now and restore that.',
      'Some changes made before that time would be missing, so nothing was changed. You can restore to 1/1/2027, 4:33:03 PM GMT+7 or 1/1/2027, 4:36:10 PM GMT+7, exactly a backup, or take a backup now and restore that.'],
    ['MySQL, outside the window', 'mysql', '2027-01-01T09:40:00Z is outside the point-in-time within the backup window: 2026-12-30T02:00:00Z – 2027-01-01T09:33:03Z, except after 2026-12-31T01:00:00Z and before 2026-12-31T02:00:00Z',
      '1/1/2027, 4:40:00 PM GMT+7 is outside the point-in-time within the backup window: 12/30/2026, 9:00:00 AM GMT+7 – 1/1/2027, 4:33:03 PM GMT+7, except after 12/31/2026, 8:00:00 AM GMT+7 and before 12/31/2026, 9:00:00 AM GMT+7'],
    ['MySQL, not saved, over midnight', 'mysql', '2026-12-31T19:00:00Z cannot be reached: the changes made after 2026-12-31T17:30:00Z were not saved. Choose a time up to 2026-12-31T17:30:00Z, or exactly the backup of 2027-01-01T02:00:00Z',
      '1/1/2027, 2:00:00 AM GMT+7 cannot be reached: the changes made after 1/1/2027, 12:30:00 AM GMT+7 were not saved. Choose a time up to 1/1/2027, 12:30:00 AM GMT+7, or exactly the backup of 1/1/2027, 9:00:00 AM GMT+7'],
    ['Postgres, rebuilt by a restore', undefined, '2027-01-01T09:40:00Z cannot be restored: the database was rebuilt by a restore at 2027-01-01T08:00:00Z and its first backup started at 2027-01-01T09:50:00Z, so restore to a later moment than that, or to a moment before 2027-01-01T08:00:00Z, or restore from a backup',
      '1/1/2027, 4:40:00 PM GMT+7 cannot be restored: the database was rebuilt by a restore at 1/1/2027, 3:00:00 PM GMT+7 and its first backup started at 1/1/2027, 4:50:00 PM GMT+7, so restore to a later moment than that, or to a moment before 1/1/2027, 3:00:00 PM GMT+7, or restore from a backup'],
    ['Postgres, before the first backup', undefined, 'no backup was taken before 2026-12-29T20:00:00Z; restore to a later point', 'no backup was taken before 12/30/2026, 3:00:00 AM GMT+7; restore to a later point'],
    ['Postgres, inside a restore that did not succeed', undefined, 'that time falls within an earlier restore of this project that did not succeed, so the database as it was then cannot be told apart from the failed attempt; choose a time before 2027-01-01T08:00:00Z or after 2027-01-01T08:12:30Z, or restore a backup',
      'that time falls within an earlier restore of this project that did not succeed, so the database as it was then cannot be told apart from the failed attempt; choose a time before 1/1/2027, 3:00:00 PM GMT+7 or after 1/1/2027, 3:12:30 PM GMT+7, or restore a backup'],
    ['Postgres, paused', undefined, 'the database is paused and can be restored up to 2027-01-01T09:33:03Z; choose that time or an earlier one, or a backup',
      'the database is paused and can be restored up to 1/1/2027, 4:33:03 PM GMT+7; choose that time or an earlier one, or a backup'],
    ['no time in it', undefined, 'the restore point is in the future', 'the restore point is in the future'],
    ['a backup named, no time', 'mysql', "backup 20270101-093303 is not one of this project's completed backups", "backup 20270101-093303 is not one of this project's completed backups"],
  ])('are in the viewer\'s own time, with its zone: %s', async (_name, engine, said, shown) => {
    expect(await refused(said, engine)).toBe(shown);
  });

  test('typed as it is read, the time goes out as the moment the server named', async () => {
    const shown = await refused('You can restore to 2027-01-01T09:33:03Z, exactly a backup', 'mysql');
    expect(shown).toContain('1/1/2027, 4:33:03 PM GMT+7');
    fireEvent.change(screen.getByLabelText(/Target time/), { target: { value: '2027-01-01T16:33:03' } });
    await userEvent.click(screen.getByRole('button', { name: /Replace this project/ }));
    expect(vi.mocked(api.post).mock.calls.at(-1)?.[1]).toMatchObject({ targetTime: '2027-01-01T09:33:03.000Z' });
  });

  test.each([
    ['refused at once', { refusal: 'no backup was taken by 2027-01-01T09:33:03Z' }, /^no backup was taken by 1\/1\/2027, 4:33:03 PM GMT\+7$/],
    ['refused after it had started', { failure: 'no backup was taken by 2027-01-01T09:33:03Z' }, /^The copy failed: no backup was taken by 1\/1\/2027, 4:33:03 PM GMT\+7$/],
  ])('a copy to a time says them the same way, %s', async (_name, { refusal, failure }: { refusal?: string; failure?: string }, shown) => {
    if (refusal) vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: refusal } } });
    else vi.mocked(api.post).mockResolvedValue({ data: { id: 'j1', status: 'FAILED', failureReason: failure } } as never);
    live(<CopyDatabaseForm projectId="p1" engine="mysql" />);
    await userEvent.type(screen.getByLabelText(/New project name/), 'copy');
    await userEvent.click(screen.getByRole('radio', { name: /A point in time/ }));
    fireEvent.change(screen.getByLabelText('Copy at'), { target: { value: '2027-01-01T16:40:00' } });
    await userEvent.click(screen.getByRole('button', { name: /Copy database/ }));
    expect((await screen.findByRole('alert')).textContent).toMatch(shown);
  });

  test('the page of a paused database names the zone of its latest time', () => {
    live(<RestoreForm projectId="p1" restoreWindow={{ earliest: '2027-01-01T02:00:00Z', latest: '2027-01-01T09:33:03.25Z' }} />);
    expect(screen.getByTestId('restore-window')).toHaveTextContent('The latest time it can be restored to is 1/1/2027, 4:33:03 PM GMT+7.');
  });

  test('west of UTC the day before is said where it is the day before', async () => {
    process.env.TZ = 'America/New_York';
    expect(await refused('Choose a time up to 2027-01-01T02:33:03Z')).toBe('Choose a time up to 12/31/2026, 9:33:03 PM EST');
  });

  test('a restore that was refused after it had started says them so too', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { id: 'j1', status: 'FAILED', mode: 'in_place', failureReason: "restore to the backup's own time, 2027-01-01T01:00:00Z, instead" } } as never);
    await restoreTo('2027-01-01T16:40:00');
    expect(await screen.findByTestId('restore-result')).toHaveTextContent("The restore failed: restore to the backup's own time, 1/1/2027, 8:00:00 AM GMT+7, instead");
  });
});
