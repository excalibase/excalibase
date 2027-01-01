import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useEffect, useState } from 'react';
import { api } from '../../../api/client';
import type { DatabaseInstance } from '../../../types';
import { DbBackupsTab } from './DbBackupsTab';
import { database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const LIST = {
  backupEnabled: true, schedule: '0 2 * * *', retentionDays: 14, latestBackup: { id: 'b1', at: '2026-10-01T02:00:00Z' },
  backups: [{ id: 'b1', timestamp: '2026-10-01T02:00:00Z', status: 'COMPLETED', type: 'SCHEDULED', sizeBytes: 2048 }],
};
const PAUSED = 'This database is paused. Resume it to restore into this project.';
const RESUMING = 'This database is being resumed. You can restore into this project once it is running.';
const PAUSING = 'This database is being paused. Once it is paused, resume it to restore into this project.';

// The panel reads the project every few seconds: this stands for the next read.
let read: (extra: Partial<DatabaseInstance>) => void;
function Panel({ first }: { readonly first: Partial<DatabaseInstance> }) {
  const [extra, setExtra] = useState(first);
  useEffect(() => { read = setExtra; }, []);
  return <DbBackupsTab project={database({ projectName: 'shop', ...extra })} />;
}
const becomes = (extra: Partial<DatabaseInstance>) => act(async () => read(extra));

function open(extra: Partial<DatabaseInstance>) {
  plane.routes['/provision/p1/backup/list'] = LIST;
  plane.routes['/provision/p1'] = database(extra);
  return renderTab(<Panel first={extra} />);
}

const choice = async () => within(await screen.findByRole('group', { name: 'Restore into' }));
const resume = () => screen.queryByRole('button', { name: 'Resume shop' });
const replace = () => screen.getByRole('button', { name: "Replace this project's data" });
const confirm = () => userEvent.type(screen.getByLabelText(/Type p1 to confirm/), 'p1');

beforeEach(resetPlane);

describe('a restore into this project while the database does not run', () => {
  test.each(['POSTGRESQL', 'MYSQL'] as const)('%s paused: the choice says it and offers Resume before anything is typed', async (databaseType) => {
    open({ status: 'PAUSED', databaseType });
    const group = await choice();
    expect(group.getByText(PAUSED)).toBeVisible();
    expect(group.getByRole('button', { name: 'Resume shop' })).toBeEnabled();
    await confirm();
    expect(replace()).toBeDisabled();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('Resume calls the resume of this project, once for two clicks, and stays busy while no answer comes', async () => {
    open({ status: 'PAUSED' });
    await choice();
    vi.mocked(api.post).mockReturnValue(new Promise(() => {}) as never);
    await userEvent.click(resume()!);
    await userEvent.click(resume()!);
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(vi.mocked(api.post).mock.calls[0][0]).toBe('/provision/p1/resume');
    expect(resume()).toBeDisabled();
    expect(resume()).toHaveTextContent('Resuming…');
  });

  test('a refused resume shows the server’s words', async () => {
    open({ status: 'PAUSED', pauseReason: 'credits' });
    await choice();
    vi.mocked(api.post).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 402, data: { error: 'Add credit to resume' } } }));
    await userEvent.click(resume()!);
    expect(await screen.findByRole('alert')).toHaveTextContent('Add credit to resume');
    expect(replace()).toBeDisabled();
  });

  test('a resume that fails part way is still said after the database is back to paused', async () => {
    open({ status: 'PAUSED' });
    await choice();
    let fail!: (reason: Error) => void;
    vi.mocked(api.post).mockReturnValue(new Promise((_, reject) => { fail = reject; }) as never);
    await userEvent.click(resume()!);
    await becomes({ status: 'RESUMING' });
    expect(screen.getByText(RESUMING)).toBeVisible();
    await becomes({ status: 'PAUSED' });
    await act(async () => fail(Object.assign(new Error('x'), { response: { status: 500, data: { error: 'The database did not start' } } })));
    expect(await screen.findByRole('alert')).toHaveTextContent('The database did not start');
  });

  test.each([['RESUMING', RESUMING], ['PAUSING', PAUSING]])('%s is said plainly, with no button', async (status, sentence) => {
    open({ status });
    expect((await choice()).getByText(sentence)).toBeVisible();
    expect(resume()).not.toBeInTheDocument();
    await confirm();
    expect(replace()).toBeDisabled();
  });

  test('a pause that stopped part way offers Resume', async () => {
    open({ status: 'PAUSING', canResume: true, failureMessage: 'This project did not finish pausing.' });
    expect((await choice()).getByText('This project did not finish pausing.')).toBeVisible();
    expect(resume()).toBeEnabled();
  });

  test('paused while the form is open, then resumed elsewhere: said, then gone, and what was typed stays', async () => {
    open({ status: 'ACTIVE' });
    await choice();
    await confirm();
    expect(replace()).toBeEnabled();
    expect(screen.queryByTestId('restore-not-running')).not.toBeInTheDocument();
    await becomes({ status: 'PAUSED' });
    expect(screen.getByText(PAUSED)).toBeVisible();
    expect(replace()).toBeDisabled();
    await becomes({ status: 'ACTIVE' });
    expect(screen.queryByTestId('restore-not-running')).not.toBeInTheDocument();
    expect(replace()).toBeEnabled();
  });

  test('a new project is still offered and can be started while paused', async () => {
    open({ status: 'PAUSED' });
    await userEvent.click((await choice()).getByRole('radio', { name: /A new project/ }));
    await userEvent.type(screen.getAllByLabelText(/New project name/)[0], 'copy');
    expect(screen.getByRole('button', { name: 'Restore Latest Backup' })).toBeEnabled();
  });

  test('a restore that was interrupted is not called paused', async () => {
    open({ status: 'RESTORING', currentStep: 'RESTORE_STOPPED' });
    await choice();
    expect(screen.queryByTestId('restore-not-running')).not.toBeInTheDocument();
  });

  test('somebody below admin gets neither the form nor Resume', async () => {
    plane.role = 'developer';
    open({ status: 'PAUSED' });
    await settle();
    expect(screen.queryByRole('group', { name: 'Restore into' })).not.toBeInTheDocument();
    expect(resume()).not.toBeInTheDocument();
  });
});
