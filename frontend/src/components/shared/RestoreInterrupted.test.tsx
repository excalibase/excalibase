import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../../api/client';
import { database, plane, renderTab, resetPlane, settle } from '../services/v2/dbTabTestKit';
import { RestoreInterruptedBanner } from './RestoreInterrupted';
import { DatabaseRunning } from '../DatabaseRunning';
import { DbBackupsTab } from '../services/v2/DbBackupsTab';
import { DbSettingsTab } from '../services/v2/DbSettingsTab';
import { ReadReplicasCard } from '../ReadReplicasCard';
import { databaseServiceStatus } from '../services/serviceStatus';
import { StatusBadge } from './StatusBadge';
import { attentionItems, healthCounts, projectStatus, rowAction } from '../../pages/home/model';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// EXC-1171: the server's own sentences (service/backup_restore_orchestrator.go).
const IN_PLACE = "the restore replacing this project's database was interrupted; restore again from Backups — the backup taken just before the restore holds the data as it was";
const NEW_PROJECT = 'the restore that was building this project was interrupted and cannot be resumed; delete this project and start the restore again';
const REPLICA = "the replica's build was interrupted by a restart of the platform and what it had made was removed; delete this replica and create it again";

const interrupted = (failureMessage = IN_PLACE) =>
  database({ status: 'RESTORING', currentStep: 'RESTORE_INTERRUPTED', failureMessage, backupEnabled: true, projectName: 'shop' });
const restoring = () => database({ status: 'RESTORING', currentStep: 'REPLACING_DATABASE', backupEnabled: true });
const services = { apps: 0, sites: 0 };

beforeEach(resetPlane);

describe('the notice on every project page', () => {
  test.each([['in place', IN_PLACE], ['into a new project', NEW_PROJECT]])('shows the server sentence, restore %s, with the ways on', async (_name, sentence) => {
    plane.routes['/provision/p1'] = interrupted(sentence);
    renderTab(<RestoreInterruptedBanner projectId="p1" />);
    expect(await screen.findByRole('alert')).toHaveTextContent(sentence);
    expect(screen.getByRole('link', { name: 'Open Backups' })).toHaveAttribute('href', '/project/p1/operations/backups');
    expect(screen.getByRole('link', { name: 'Project settings' })).toHaveAttribute('href', '/project/p1/settings');
  });

  test('a sentence that says not to restore again does not offer Backups first', async () => {
    plane.routes['/provision/p1'] = interrupted('the platform stopped. Do not restore again: that would remove what was written since');
    renderTab(<RestoreInterruptedBanner projectId="p1" />);
    await screen.findByRole('alert');
    expect(screen.getAllByRole('link').map((link) => link.textContent)).toEqual(['Project settings', 'Open Backups']);
  });

  test('any other interrupted restore offers Backups first', async () => {
    plane.routes['/provision/p1'] = interrupted();
    renderTab(<RestoreInterruptedBanner projectId="p1" />);
    await screen.findByRole('alert');
    expect(screen.getAllByRole('link').map((link) => link.textContent)).toEqual(['Open Backups', 'Project settings']);
  });

  test('a protected project is told what to do before it can be deleted', async () => {
    plane.routes['/provision/p1'] = { ...interrupted(NEW_PROJECT), deletionProtection: true };
    renderTab(<RestoreInterruptedBanner projectId="p1" />);
    expect(await screen.findByRole('alert')).toHaveTextContent('To delete it, turn off deletion protection in Project settings first.');
  });

  test('a restore that is still running has no notice', async () => {
    plane.routes['/provision/p1'] = restoring();
    renderTab(<RestoreInterruptedBanner projectId="p1" />);
    await settle();
    expect(screen.queryByRole('alert')).toBeNull();
  });
});

describe('no spinner and no "restoring" for an interrupted restore', () => {
  test('a database page says it was interrupted, not that it opens by itself', async () => {
    plane.routes['/provision/p1'] = interrupted();
    const view = renderTab(<DatabaseRunning><p>tables</p></DatabaseRunning>, '/project/p1');
    expect(await screen.findByText(IN_PLACE)).toBeInTheDocument();
    expect(view.container.querySelector('.animate-spin')).toBeNull();
    expect(screen.queryByText(/opens by itself/)).toBeNull();
    expect(screen.getByRole('link', { name: 'Open Backups' })).toBeInTheDocument();
  });

  test('the service card and the badge say interrupted', () => {
    expect(databaseServiceStatus(interrupted())).toEqual({ label: 'Restore interrupted', tone: 'error' });
    expect(databaseServiceStatus(restoring()).label).toBe('Restoring');
    const { container } = render(<StatusBadge status="RESTORING" step="RESTORE_INTERRUPTED" />);
    expect(container).toHaveTextContent('Restore interrupted');
    expect(container.querySelector('.animate-spin')).toBeNull();
  });

  test('Home and Projects count it as failing and point at Backups', () => {
    const project = interrupted();
    const status = projectStatus(project, services);
    expect(status).toEqual({ key: 'failed', label: 'Restore interrupted', tone: 'red' });
    expect(rowAction(project, status)).toEqual({ label: 'Backups', to: '/project/p1/operations/backups' });
    const [item] = attentionItems({ projects: [project], tokens: [], apps: [], now: new Date() });
    expect(item.after).toContain(IN_PLACE);
    expect(item.actions).toEqual([{ label: 'Open Backups', to: '/project/p1/operations/backups' }]);
    expect(healthCounts([project])).toMatchObject({ failing: 1, inProgress: 0 });
    expect(projectStatus(restoring(), services).label).toBe('Restoring');
  });

  test('database settings leave out the cards that only answer "being restored"', async () => {
    const project = interrupted();
    renderTab(<DbSettingsTab project={project} />);
    expect(await screen.findByText(/once a restore has completed/)).toBeInTheDocument();
    expect(screen.queryByText('Major version upgrade')).toBeNull();
    expect(screen.queryByText('PostgreSQL Version')).toBeNull();
  });
});

describe('Restore can be used again', () => {
  const BACKUP = { id: 'b-1', status: 'COMPLETED', timestamp: '2026-12-23T03:00:00Z', type: 'MANUAL' };
  const TOO_SOON = 'a restore of this project is already running; wait for it to finish';

  test('a restore started before the interruption no longer locks the button, and a refusal shows its reason', async () => {
    plane.routes['/provision/p1'] = database({ backupEnabled: true });
    plane.routes['/provision/p1/backup/list'] = { backups: [BACKUP], backupEnabled: true, latestBackup: { id: 'b-1', at: BACKUP.timestamp } };
    plane.routes['/provision/p1/backup/restore/job-1'] = { id: 'job-1', mode: 'in_place', status: 'RUNNING' };
    vi.mocked(api.post).mockResolvedValueOnce({ data: { id: 'job-1', mode: 'in_place', status: 'RUNNING' } } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const tab = (project: ReturnType<typeof database>) => (
      <QueryClientProvider client={client}>
        <MemoryRouter><Routes><Route path="*" element={<DbBackupsTab project={project} />} /></Routes></MemoryRouter>
      </QueryClientProvider>
    );
    const view = render(tab(database({ backupEnabled: true })));
    await userEvent.type(await screen.findByLabelText(/Type p1 to confirm/), 'p1');
    await userEvent.click(screen.getByRole('button', { name: /Replace this project's data/ }));
    expect(await screen.findByRole('button', { name: /Restore running/ })).toBeDisabled();

    view.rerender(tab(interrupted()));
    const again = await screen.findByRole('button', { name: /Replace this project's data/ });
    await waitFor(() => expect(again).toBeEnabled());

    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: TOO_SOON } } });
    await userEvent.click(again);
    expect(await screen.findByRole('alert')).toHaveTextContent(TOO_SOON);
    expect(again).toBeEnabled();
  });
});

describe('the sentences EXC-1173 added', () => {
  test('a replica whose build was interrupted says so, not "being built"', async () => {
    plane.features = { readreplicas: true };
    plane.routes['/provision/p1/replicas/'] = { replicas: [{ projectId: 'r-1', projectName: 'reports', status: 'FAILED' }] };
    plane.routes['/provision/r-1'] = database({ projectId: 'r-1', status: 'FAILED', failureMessage: REPLICA });
    renderTab(<ReadReplicasCard projectId="p1" />);
    expect(await screen.findByText(REPLICA)).toBeInTheDocument();
    expect(screen.queryByText('being built')).toBeNull();
    expect(screen.getByRole('link', { name: 'Open reports settings' })).toHaveAttribute('href', '/project/r-1/settings');
  });

  test("a failed database's page shows the server sentence, not a general one", async () => {
    plane.routes['/provision/p1'] = database({ status: 'FAILED', failureMessage: REPLICA });
    renderTab(<DatabaseRunning><p>tables</p></DatabaseRunning>, '/project/p1');
    expect(await screen.findByText(REPLICA)).toBeInTheDocument();
    expect(screen.queryByText('The overview shows which step failed.')).toBeNull();
  });
});
