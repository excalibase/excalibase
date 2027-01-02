import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../api/client';
import { DbBackupsTab } from './DbBackupsTab';
import { calledWith, database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const LIST = {
  backupEnabled: true,
  schedule: '0 2 * * *',
  retentionDays: 14,
  backups: [
    { id: 'b-old', timestamp: '2026-10-01T02:00:00Z', status: 'COMPLETED', type: 'SCHEDULED', sizeBytes: 2048 },
    { id: 'b-new', timestamp: '2026-10-03T02:00:00Z', status: 'FAILED', type: 'MANUAL', error: 'disk full' },
  ],
};

function open(extra = {}) {
  plane.routes['/provision/p1/backup/list'] = LIST;
  plane.routes['/provision/p1'] = database(extra);
  return renderTab(<DbBackupsTab project={database(extra)} />);
}

beforeEach(resetPlane);

describe('backups tab', () => {
  test('shows the schedule, retention and the backups newest first', async () => {
    open();
    expect(await screen.findByText('Nightly backups at 02:00 UTC')).toBeInTheDocument();
    expect(screen.getByText(/Backups are kept for 14 days/)).toBeInTheDocument();
    const rows = screen.getAllByTestId(/^backup-row-/);
    expect(rows.map((row) => row.dataset.testid)).toEqual(['backup-row-b-new', 'backup-row-b-old']);
    expect(within(rows[0]).getByText(/Failed/)).toBeInTheDocument();
    expect(within(rows[0]).queryByText('disk full')).not.toBeInTheDocument();
    expect(within(rows[1]).getByText(/2\.0 KB/)).toBeInTheDocument();
  });

  // EXC-1546: a DocumentDB project's live collections are not in its database, so a restore leaves them as they are.
  test.each([['Postgres', false], ['DocumentDB', true]])('the restore box of %s says what realtime does only where it goes back', async (_name, documentDb) => {
    open({ documentDb });
    const note = await screen.findByTestId('restore-goes-back');
    expect(note.textContent?.includes('Realtime is on for the tables it was on for then.')).toBe(!documentDb);
  });

  test('says so when there are no backups yet', async () => {
    plane.routes['/provision/p1/backup/list'] = { ...LIST, backups: [] };
    plane.routes['/provision/p1'] = database();
    renderTab(<DbBackupsTab project={database()} />);
    expect(await screen.findByText(/No backups yet/)).toBeInTheDocument();
  });

  test('a backup can be started and the answer is shown', async () => {
    open();
    const button = await screen.findByRole('button', { name: 'Back up now' });
    expect(screen.queryByText('Backup started')).not.toBeInTheDocument();
    await userEvent.click(button);
    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/trigger');
    expect(await screen.findByText('Backup started')).toBeInTheDocument();
  });

  test('a backup the server refuses shows why', async () => {
    open();
    vi.mocked(api.post).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 409, data: { error: 'A backup is already running' } } }));
    await userEvent.click(await screen.findByRole('button', { name: 'Back up now' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('A backup is already running');
  });

  test('a paused database says nightly backups stop and names the final backup', async () => {
    open({ status: 'PAUSED', pauseBackupId: 'b-old' });
    await waitFor(() => expect(screen.getByTestId('paused-backups')).toHaveTextContent('the pause took a final backup b-old'));
  });

  test('a restore into a new project needs a name, then starts', async () => {
    open();
    await userEvent.click(await screen.findByRole('radio', { name: /A new project/ }));
    const start = await screen.findByRole('button', { name: 'Restore Latest Backup' });
    expect(start).toBeDisabled();
    await userEvent.type(screen.getAllByLabelText(/New project name/)[0], 'orders restored');
    await userEvent.click(start);
    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/restore', { newProjectName: 'orders restored', targetTime: undefined });
  });

  test('a point in time is offered and changes the restore', async () => {
    open();
    await userEvent.click(await screen.findByRole('radio', { name: /A new project/ }));
    await userEvent.type(await screen.findByLabelText(/Target Time/), '2026-10-02T03:04:05');
    expect(await screen.findByRole('button', { name: 'Restore to Point in Time' })).toBeInTheDocument();
  });

  test('the restore starts as "this database" and stays disabled until the project ID is typed, as a delete does', async () => {
    open({ projectName: 'Shop' });
    expect(await screen.findByRole('radio', { name: /This project/ })).toBeChecked();
    const replace = screen.getByRole('button', { name: "Replace this project's data" });
    expect(replace).toBeDisabled();
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText(/Type p1 to confirm/), 'Shop');
    expect(replace).toBeDisabled();
    await userEvent.clear(screen.getByLabelText(/Type p1 to confirm/));
    await userEvent.type(screen.getByLabelText(/Type p1 to confirm/), 'p1');
    expect(replace).toBeEnabled();
    await userEvent.click(replace);
    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/restore', expect.objectContaining({ mode: 'in_place', confirmReplace: true }));
  });

  test('a project with an empty name is confirmed by its id, never by nothing', async () => {
    open({ projectName: '' });
    const replace = await screen.findByRole('button', { name: "Replace this project's data" });
    expect(replace).toBeDisabled();
    await userEvent.type(screen.getByLabelText(/Type p1 to confirm/), 'p1');
    expect(replace).toBeEnabled();
  });

  test('the list says when, type, result and size, and offers Restore only on a completed backup', async () => {
    open();
    const rows = await screen.findAllByTestId(/^backup-row-/);
    expect(screen.getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['When', 'Type', 'Result', 'Size', '']);
    expect(within(rows[0]).queryByRole('button', { name: /^Restore/ })).not.toBeInTheDocument();
    expect(within(rows[1]).getByRole('button', { name: 'Restore b-old' })).toBeInTheDocument();
  });

  test('a copy a restore took is named as one', async () => {
    plane.routes['/provision/p1/backup/list'] = { ...LIST, backups: [
      { id: 'b-before', timestamp: '2026-10-02T02:00:00Z', status: 'COMPLETED', type: 'MANUAL', restoreCopy: 'BEFORE_RESTORE' },
      { id: 'b-check', timestamp: '2026-10-01T02:00:00Z', status: 'COMPLETED', type: 'MANUAL', restoreCopy: 'DURING_RESTORE_CHECK' },
    ] };
    plane.routes['/provision/p1'] = database();
    renderTab(<DbBackupsTab project={database()} />);
    const rows = await screen.findAllByTestId(/^backup-row-/);
    expect(rows[0]).toHaveTextContent('Copy from before a restore');
    expect(rows[1]).toHaveTextContent('Copy of a restore that was undone');
  });

  test('Restore on a row restores from that backup and can be turned back to the latest', async () => {
    open({ projectName: 'Shop' });
    await userEvent.click(await screen.findByRole('button', { name: 'Restore b-old' }));
    expect(screen.getByText(/Restoring from backup b-old/)).toBeInTheDocument();
    expect(screen.queryByLabelText(/Target Time/)).not.toBeInTheDocument();
    await userEvent.type(screen.getByLabelText(/Type p1 to confirm/), 'p1');
    await userEvent.click(screen.getByRole('button', { name: "Replace this project's data" }));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/backup/restore', { mode: 'in_place', confirmReplace: true, targetTime: undefined, backupId: 'b-old' });
    await userEvent.click(screen.getByRole('button', { name: 'Use the latest backup instead' }));
    expect(screen.queryByText(/Restoring from backup b-old/)).not.toBeInTheDocument();
    expect(screen.getByLabelText(/Target Time/)).toBeInTheDocument();
  });

  test('copy appears with the feature on', async () => {
    plane.features = { dbcopy: true };
    open();
    expect(await screen.findByRole('heading', { name: 'Copy into a new project' })).toBeInTheDocument();
  });

  test('a MySQL project restores inside its backup window', async () => {
    plane.routes['/provision/p1/backup/list'] = { ...LIST, restoreWindow: { earliest: '2026-10-01T00:00:00Z', latest: '2026-10-03T00:00:00Z' } };
    const mysql = database({ databaseType: 'MYSQL' });
    plane.routes['/provision/p1'] = mysql;
    renderTab(<DbBackupsTab project={mysql} />);
    expect(await screen.findByTestId('restore-window')).toBeInTheDocument();
  });

  test.each([['PAUSED', true], ['ACTIVE', false]])('a %s Postgres shows the latest time it can be restored to: %s', async (status, shown) => {
    const pausedList = { ...LIST, restoreWindow: { earliest: '2026-10-01T00:00:00Z', latest: '2026-10-03T00:00:00Z' } };
    plane.routes['/provision/p1/backup/list'] = pausedList;
    plane.routes['/provision/p1'] = database({ status });
    renderTab(<DbBackupsTab project={database({ status })} />);
    expect(await screen.findByText('b-old')).toBeInTheDocument();
    if (shown) expect(screen.getByTestId('restore-window')).toHaveTextContent('This database is paused');
    else expect(screen.queryByTestId('restore-window')).not.toBeInTheDocument();
  });

  test('a developer cannot back up or restore, and is told who can', async () => {
    plane.role = 'developer';
    open();
    expect(await screen.findByText(/Only an admin of this organization can back up or restore/)).toBeInTheDocument();
    await settle();
    expect(screen.queryByRole('button', { name: 'Back up now' })).not.toBeInTheDocument();
    expect(screen.queryByLabelText(/New project name/)).not.toBeInTheDocument();
    expect(calledWith('/backup/list')).toBe(false);
  });

  test('a viewer sees no restore, no trigger and no backup list', async () => {
    plane.role = 'viewer';
    open();
    expect(await screen.findByText(/Only an admin of this organization can back up or restore/)).toBeInTheDocument();
    await settle();
    expect(screen.queryByRole('button', { name: /Restore|Replace|Back up now/ })).not.toBeInTheDocument();
    expect(screen.queryByTestId(/^backup-row-/)).not.toBeInTheDocument();
    expect(calledWith('/backup/list')).toBe(false);
  });

  test('while the role loads an admin sees a spinner, not the admin-only notice', async () => {
    plane.role = 'admin';
    open();
    expect(screen.queryByText(/Only an admin of this organization/)).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Back up now' })).not.toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Back up now' })).toBeEnabled();
    expect(screen.queryByText(/Only an admin of this organization/)).not.toBeInTheDocument();
  });

  test('an admin has the controls', async () => {
    plane.role = 'admin';
    open();
    expect(await screen.findByRole('button', { name: 'Back up now' })).toBeEnabled();
  });
});

describe('backups tab on a phone', () => {
  test('a backup is a wrapped block, so Restore needs no sideways swipe', async () => {
    open();
    const restore = await screen.findByRole('button', { name: 'Restore b-old' });
    expect(restore.closest('tr')).toHaveClass('max-md:flex', 'max-md:flex-wrap');
    const table = restore.closest('table')!;
    expect(table).toHaveClass('max-md:block', 'max-md:min-w-0');
    expect(table.querySelector('thead')).toHaveClass('max-md:hidden');
  });
});

describe('a MySQL run the platform named itself (EXC-1242)', () => {
  const RUN = 'manual-20261001-020000';

  test('is shown by when it was taken, never by the internal name', async () => {
    plane.routes['/provision/p1/backup/list'] = { ...LIST, backups: [{ id: RUN, timestamp: '2026-10-01T02:00:00Z', status: 'COMPLETED', type: 'MANUAL' }] };
    plane.routes['/provision/p1'] = database();
    renderTab(<DbBackupsTab project={database()} />);
    const row = await screen.findByTestId(`backup-row-${RUN}`);
    expect(row).not.toHaveTextContent(/moco|manual-/i);
    await userEvent.click(within(row).getByRole('button', { name: /^Restore the backup of / }));
    expect(screen.getByText(/Restoring from the backup of /)).not.toHaveTextContent(/moco|manual-/i);
  });
});

// EXC-1335: a database with no finished backup says so, and a list that cannot be read is not "no backups".
describe('backups tab when backups do not finish', () => {
  const openList = (list: object) => {
    plane.routes['/provision/p1/backup/list'] = list;
    plane.routes['/provision/p1'] = database();
    renderTab(<DbBackupsTab project={database()} />);
  };

  test('says in plain words that none has finished for more than a day, and what to do', async () => {
    openList({ ...LIST, backupStanding: 'overdue' });
    const notice = await screen.findByTestId('backup-overdue');
    expect(notice).toHaveTextContent('No backup has finished for more than a day. Use Back up now. If that one fails too, contact support.');
  });

  test('says nothing once the server no longer calls it overdue', async () => {
    openList(LIST);
    await screen.findByText('Nightly backups at 02:00 UTC');
    expect(screen.queryByTestId('backup-overdue')).not.toBeInTheDocument();
  });

  test('a list that cannot be read says so and never that there are no backups', async () => {
    plane.routes['/provision/p1'] = database();
    plane.failing.add('/provision/p1/backup/list');
    renderTab(<DbBackupsTab project={database()} />);
    expect(await screen.findByTestId('backups-unreadable', {}, { timeout: 5000 })).toHaveTextContent('The backups cannot be read just now.');
    expect(screen.queryByText(/No backups yet/)).not.toBeInTheDocument();
    expect(screen.queryByTestId('backup-overdue')).not.toBeInTheDocument();
  });
});
