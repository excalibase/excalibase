import { describe, test, expect, beforeEach, vi } from 'vitest';
import { cleanup, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { SettingsV2 } from './SettingsV2';
import { api } from '../../../../api/client';
import { useAuthStore } from '../../../../stores/auth-store';
import { plane, renderTab, resetPlane, settle } from '../../../services/v2/dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const PROJECT = '/provision/p1';
const project = (extra: Record<string, unknown> = {}) => ({
  projectId: 'p1', projectName: 'storefront', orgId: 'org-1', databaseType: 'POSTGRESQL', postgresVersion: '17', databaseName: 'app',
  tier: 'FREE', status: 'ACTIVE', deletionProtection: false, backupEnabled: true, backupSchedule: '0 3 * * *', backupRetentionDays: 7,
  createdAt: '2026-09-27T01:00:00Z', ...extra,
});

beforeEach(() => {
  resetPlane();
  plane.routes['/orgs/org-1/my-access'] = { actions: { 'project:Delete': true, 'project:SetDeletionProtection': true } };
  plane.routes[PROJECT] = project();
  // Deleting names what goes with the project, so the modal reads the project's services first.
  plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'storefront', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services: [{ kind: 'database', id: 'p1', name: 'main', status: 'ACTIVE' }] }];
  plane.routes['/projects/p1/apps/'] = [];
  plane.routes['/provision'] = [project()];
  vi.mocked(api.post).mockResolvedValue({ data: { status: 'PAUSED' } } as never);
  vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: { status: 'PENDING_DELETION' } } as never);
});

const open = async (extra: Record<string, unknown> = {}) => {
  plane.routes[PROJECT] = project(extra);
  renderTab(<SettingsV2 />, '/project/p1');
  await screen.findByTestId('settings-page');
  await screen.findByRole('heading', { level: 1, name: 'Settings' });
  await screen.findByTestId('backup-config-card').catch(() => undefined);
};

describe('project Settings page', () => {
  test('one h1, then the project facts, backup configuration, lifecycle and the danger zone, each under an h2', async () => {
    await open();
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1);
    for (const name of ['Project', 'Backup configuration', 'Lifecycle', 'Danger zone']) {
      expect(screen.getByRole('heading', { level: 2, name })).toBeInTheDocument();
    }
    expect(screen.getByText('storefront')).toBeInTheDocument();
    expect(within(screen.getByRole('region', { name: 'Project' })).getByText('PostgreSQL Version')).toBeInTheDocument();
    expect(screen.getByTestId('backup-config-card')).toHaveTextContent('7 days');
  });

  test('the database type of a MySQL project is marked Alpha, a Postgres one is not', async () => {
    await open({ databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.9' });
    expect(within(screen.getByRole('region', { name: 'Project' })).getByText('Alpha')).toBeInTheDocument();
    cleanup();
    await open({});
    expect(within(screen.getByRole('region', { name: 'Project' })).queryByText(/^(Alpha|Beta)$/)).toBeNull();
  });

  const mysql = { databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.9' };
  const nightly = { name: 'app.nightly', definer: 'admin@%', switchOn: 'ALTER DEFINER=`admin`@`%` EVENT `app`.`nightly` ENABLE;' };

  test('the events off since a restore are named with the statement that switches each on', async () => {
    const user = userEvent.setup();
    await open({ ...mysql, eventsToCheck: [nightly,
      { name: 'app.once', definer: 'admin@%', switchOn: 'ALTER DEFINER=`admin`@`%` EVENT `app`.`once` ENABLE;', runsAtOnce: true },
      { name: 'app.orphan', definer: '' }] });
    const notice = screen.getByTestId('events-to-check');
    expect(notice).toHaveTextContent('off since the last restore');
    // One the customer had off before the backup is among them: nothing may say they were all on.
    expect(notice).toHaveTextContent('had off yourself before the backup');
    expect(notice).toHaveTextContent('signed in as the user named after DEFINER');
    const [first, once, orphan] = within(notice).getAllByRole('listitem');
    expect(first).toHaveTextContent(nightly.switchOn);
    expect(first).not.toHaveTextContent('runs it at once');
    expect(once).toHaveTextContent('runs it at once');
    expect(orphan).toHaveTextContent('no statement');
    expect(within(orphan).queryByRole('button')).toBeNull();
    await user.click(within(first).getByRole('button', { name: 'Copy the statement for app.nightly' }));
    expect(await navigator.clipboard.readText()).toBe(nightly.switchOn);
  });

  test('a viewer reads the same events and is offered nothing that changes them', async () => {
    useAuthStore.setState({ user: { role: 'viewer' } } as never);
    plane.routes['/orgs/org-1/my-access'] = { actions: {} };
    await open({ ...mysql, eventsToCheck: [nightly] });
    const buttons = within(screen.getByTestId('events-to-check')).getAllByRole('button');
    expect(buttons.map((button) => button.textContent)).toEqual(['Copy']);
  });

  test('a project with no event off since a restore has no such notice', async () => {
    await open({ ...mysql, eventsToCheck: [] });
    expect(screen.queryByTestId('events-to-check')).toBeNull();
    cleanup();
    await open({});
    expect(screen.queryByTestId('events-to-check')).toBeNull();
  });

  test('a MySQL project has the card its disk grows from', async () => {
    await open({ databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.9' });
    expect(await screen.findByTestId('cluster-settings-card')).toBeInTheDocument();
  });

  test('a project with no database says so, offers Add a database and shows no backup or lifecycle cards', async () => {
    await open({ noDatabase: true, canAddDatabase: true });
    expect(screen.getByTestId('settings-no-database')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Add a database' })).toHaveAttribute('href', '/project/p1/database/add');
    expect(screen.queryByTestId('backup-config-card')).not.toBeInTheDocument();
    expect(screen.queryByTestId('lifecycle-section')).not.toBeInTheDocument();
    expect(screen.getByTestId('delete-project-btn')).toBeInTheDocument();
  });

  test('a failed project shows the stage, and the rollback log to platform staff only', async () => {
    await open({ status: 'FAILED', failureStage: 'CRD_DEPLOYMENT', rollbackLog: '[{"name":"drop role","ok":false}]' });
    expect(screen.getByTestId('settings-failed')).not.toHaveTextContent('Rollback log');
    useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'platform_admin' } } as never);
    cleanup();
    await open({ status: 'FAILED', failureStage: 'CRD_DEPLOYMENT', rollbackLog: JSON.stringify([{ name: 'delete namespace', ok: true }, { name: 'drop role', ok: false, error: 'busy' }]) });
    const banner = screen.getByTestId('settings-failed');
    expect(banner).toHaveTextContent('Rollback log (2 actions)');
    expect(banner).toHaveTextContent('drop role: busy');
  });

  test('a project that cannot be loaded says why and can be retried', async () => {
    plane.failing.add(PROJECT);
    renderTab(<SettingsV2 />, '/project/p1');
    expect(await screen.findByTestId('settings-load-error')).toHaveTextContent('The server said no');
    plane.failing.delete(PROJECT);
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('settings-page')).toBeInTheDocument();
  });
});

// EXC-1278: a project whose restore stopped is unprotected, then deleted at once.
describe('a restore that stopped', () => {
  const stopped = { status: 'RESTORING', currentStep: 'RESTORE_INTERRUPTED', failureMessage: 'the restore was interrupted' };

  test('the protection switch is offered and delete stays off until it is used', async () => {
    await open({ ...stopped, deletionProtection: true });
    expect(screen.getByTestId('delete-project-btn')).toBeDisabled();
    expect(screen.getByTestId('deletion-protection-state')).toHaveTextContent('turn it off');
    await userEvent.click(screen.getByTestId('deletion-protection-btn'));
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/provision/p1/deletion-protection', { enabled: false }));
  });

  test('neither the page nor the window promises the 7-day wait', async () => {
    await open(stopped);
    expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent('there is no 7-day wait and it cannot be undone');
    expect(screen.getByTestId('deletion-grace-note')).not.toHaveTextContent('7 days later');
    await userEvent.click(screen.getByTestId('delete-project-btn'));
    const dialog = await screen.findByRole('dialog');
    await within(dialog).findByText(/deletes "p1" now/);
    expect(dialog).not.toHaveTextContent('after 7 days');
    expect(within(dialog).queryByTestId('delete-timing-wait')).not.toBeInTheDocument();
    expect(within(dialog).getByRole('checkbox')).not.toBeChecked();
  });

  test('a restore still running keeps the usual words', async () => {
    await open({ status: 'RESTORING', currentStep: 'REPLACING' });
    expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent('7 days later');
  });
});

describe('Lifecycle', () => {
  test('an active project can be paused', async () => {
    await open();
    await userEvent.click(screen.getByTestId('pause-project-btn'));
    await userEvent.click(await screen.findByRole('button', { name: 'Yes, pause' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/pause', expect.anything(), expect.anything()));
  });

  test('a deletion that is not finished says it goes on, and that a resume keeps the project', async () => {
    await open({ status: 'PAUSED', pauseReason: 'deletion', deletionScheduledAt: '2026-09-27T02:00:00Z' });
    expect(screen.getByTestId('lifecycle-section')).toHaveTextContent('deletion is not finished yet; it goes on by itself. Resume the project to keep it');
  });

  test('a deletion still going on says so, offers no second delete and calls nothing a failure', async () => {
    await open({ status: 'PAUSING', pauseReason: 'deletion', deletionScheduledAt: '2026-09-27T02:00:00Z', failureKind: 'platform' });
    expect(screen.getByTestId('deletion-continues')).toHaveTextContent('The deletion has started and goes on by itself. When the project is stopped, it is scheduled for deletion, and you can cancel for 7 days.');
    expect(screen.queryByTestId('delete-project-btn')).not.toBeInTheDocument();
    expect(screen.queryByTestId('delete-error')).not.toBeInTheDocument();
  });

  test('a paused project says why and can be resumed', async () => {
    await open({ status: 'PAUSED', pauseReason: 'idle' });
    expect(screen.getByTestId('lifecycle-section')).toHaveTextContent('paused (idle)');
    await userEvent.click(screen.getByTestId('resume-project-btn'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/resume', undefined, expect.anything()));
  });

  test('a project stopped part way says what the server says and offers Resume', async () => {
    const said = 'The pause did not complete and the database is stopped or stopping. Resume the project to use it again.';
    await open({ status: 'PAUSING', canResume: true, failureMessage: said });
    expect(screen.getByTestId('lifecycle-section')).toHaveTextContent(said);
    expect(screen.getByTestId('resume-project-btn')).toBeEnabled();
  });

  test('a refused pause shows the reason', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'Backup storage is full' } } });
    await open();
    await userEvent.click(screen.getByTestId('pause-project-btn'));
    await userEvent.click(await screen.findByRole('button', { name: 'Yes, pause' }));
    expect(await screen.findByTestId('lifecycle-error')).toHaveTextContent('Backup storage is full');
  });
});

describe('Danger zone', () => {
  test('a protected project cannot be deleted until protection is off', async () => {
    await open({ deletionProtection: true });
    expect(screen.getByTestId('delete-project-btn')).toBeDisabled();
    await userEvent.click(screen.getByTestId('deletion-protection-btn'));
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/provision/p1/deletion-protection', { enabled: false }));
  });

  test('without the permission both buttons are off and say why', async () => {
    plane.routes['/orgs/org-1/my-access'] = { actions: {} };
    await open();
    await settle();
    expect(screen.getByTestId('delete-project-btn')).toBeDisabled();
    expect(screen.getByTestId('deletion-protection-btn')).toBeDisabled();
    expect(screen.getByTestId('delete-project-btn')).toHaveAttribute('title', 'Your role in this organization does not allow this.');
  });

  test('a MySQL project is told its kept backup leaves out the app users, a Postgres one is not', async () => {
    const said = "The kept backup does not hold your app's users and sign-in data. They are deleted for good.";
    await open({ databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.9' });
    expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent(said);
    cleanup();
    await open({});
    expect(screen.getByTestId('deletion-grace-note')).not.toHaveTextContent('users and sign-in data');
  });

  test('deleting asks for the name, says the 7-day grace and then deletes', async () => {
    await open();
    expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent('7 days');
    expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent('Kept backups are purged 13 days after that.');
    await userEvent.click(screen.getByTestId('delete-project-btn'));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: /Delete/ })).toBeDisabled();
  });

  test('a project scheduled for deletion shows when, the hold, and can be cancelled', async () => {
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z', deletionHeldBy: 'api' });
    expect(screen.getByTestId('deletion-scheduled')).toBeInTheDocument();
    expect(screen.getByTestId('deletion-held-by')).toHaveTextContent('api');
    expect(screen.getByTestId('deletion-scheduled')).toHaveTextContent('resume the project, then start the apps that were running with one button');
    await userEvent.click(screen.getByTestId('cancel-deletion-btn'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/provision/p1/deletion/cancel'));
  });

  test('a project scheduled for deletion says it once: the cards the server refuses are gone, and back after a cancel', async () => {
    plane.config = { appHosting: true };
    plane.routes['/projects/p1/shared-variables/'] = { projectId: 'p1', valuesVisible: true, canChange: true, max: 50, variables: [] };
    const refused = ['/projects/p1/app-network', '/projects/p1/shared-variables/', '/projects/p1/cors'];
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    await settle();
    for (const card of ['shared-variables-card', 'cors-origins-card', 'connect-section', 'minor-upgrade-card', 'cluster-settings-card', 'read-address-card']) {
      expect(screen.queryByTestId(card), card).not.toBeInTheDocument();
    }
    expect(screen.getAllByText(/scheduled for deletion/)).toHaveLength(1);
    const urls = vi.mocked(api.get).mock.calls.map(([url]) => String(url));
    expect(urls.filter((url) => refused.some((path) => url.startsWith(path)))).toEqual([]);
    expect(screen.getByTestId('cancel-deletion-btn')).toBeInTheDocument();
    cleanup();
    await open({ status: 'PAUSED' });
    for (const card of ['shared-variables-card', 'cors-origins-card', 'connect-section', 'minor-upgrade-card', 'cluster-settings-card']) {
      expect(await screen.findByTestId(card), card).toBeInTheDocument();
    }
  });

  test('a project waiting out its 7 days can be deleted now after typing its id, backups included', async () => {
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    await userEvent.click(await screen.findByTestId('delete-now-btn'));
    const confirm = await screen.findByTestId('modal-confirm');
    expect(confirm).toBeDisabled();
    await userEvent.type(screen.getByTestId('confirm-input'), 'p1');
    expect(confirm).toBeEnabled();
    await userEvent.click(confirm);
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/provision/p1', {
      headers: { Prefer: 'respond-async' },
      data: { lastDatabase: true, confirmDeleteBackups: true, deleteNow: true, confirm: 'p1' },
    }));
  });

  // One database of two is scheduled for deletion; the other one, and the apps, stay.
  const second = (status = 'ACTIVE') => {
    plane.routes['/provision'] = [project({ databaseName: 'shop_db' }), project({ projectId: 'p2', databaseName: 'ledger_db' })];
    plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'storefront', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services: [
      { kind: 'database', id: 'p1', name: 'main', status: 'PENDING_DELETION' }, { kind: 'database', id: 'p2', name: 'ledger', status }, { kind: 'app', id: 'a1', name: 'web', status: 'ACTIVE' }] }];
    plane.routes['/projects/p2/apps/'] = [];
  };
  // EXC-1653: whoever deletes one database must not read that the whole project goes.
  test('a database of several that waits for its deletion names itself, and says what stays', async () => {
    second();
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    const notice = await screen.findByTestId('deletion-scheduled');
    await waitFor(() => expect(notice).toHaveTextContent('The database main is scheduled for deletion on'));
    expect(notice).toHaveTextContent('The project and its other databases stay.');
    expect(notice).not.toHaveTextContent('This project is scheduled');
  });

  test('the last database that waits still says the project goes', async () => {
    second('DELETING');
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    expect(await screen.findByTestId('deletion-scheduled')).toHaveTextContent('This project is scheduled for deletion on');
  });

  const WHOLE = 'To delete the whole project, delete each of its databases. The one its apps run beside goes last, and the last one takes the project, its apps and its members with it.';

  test('a database of several says how the whole project is deleted, a project with one database does not', async () => {
    second();
    await open();
    await waitFor(() => expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent(WHOLE));
    expect(screen.getByTestId('deletion-grace-note')).toHaveTextContent('The project storefront and its other databases stay.');
    cleanup();
    plane.routes['/projects'] = [];
    await open();
    await settle();
    expect(screen.getByTestId('deletion-grace-note')).not.toHaveTextContent('To delete the whole project');
  });

  const askNow = async () => {
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    await userEvent.click(await screen.findByTestId('delete-now-btn'));
  };

  test('delete now for one database of several says the apps, the other databases and the members stay, and all its backups go', async () => {
    second();
    await askNow();
    expect(await screen.findByText('Delete database main now')).toBeInTheDocument();
    const text = document.body.textContent ?? '';
    expect(text).toContain('What stays: the project storefront, its other databases (ledger), its apps and its members.');
    expect(text).toContain('All its backups are deleted too.');
    expect(text).not.toMatch(/apps and members go|kept for 13 days/);
    await userEvent.type(screen.getByTestId('confirm-input'), 'p1');
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/provision/p1', expect.objectContaining({
      data: { lastDatabase: false, confirmDeleteBackups: true, deleteNow: true, confirm: 'p1' },
    })));
  });

  test('delete now says the apps and members go when the other database is being deleted already', async () => {
    second('DELETING');
    await askNow();
    expect(await screen.findByText(/its data, files, apps and members go, and all its backups are deleted too/)).toBeInTheDocument();
    expect(document.body.textContent).not.toContain('What stays:');
  });

  test('delete now cannot be confirmed while the databases of the project cannot be read', async () => {
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    plane.failing.add('/projects');
    await userEvent.click(await screen.findByTestId('delete-now-btn'));
    expect(await screen.findByTestId('delete-database-unknown')).toHaveTextContent('could not be read');
    expect(screen.queryByTestId('modal-confirm')).not.toBeInTheDocument();
  });

  test('a project without a database says a cancel leaves only the button', async () => {
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z', noDatabase: true });
    expect(screen.getByTestId('deletion-scheduled')).toHaveTextContent('An org owner can cancel. Then start the apps that were running with one button.');
  });

  test('delete now is not offered to someone whose role cannot delete', async () => {
    plane.routes['/orgs/org-1/my-access'] = { actions: { 'project:Delete': false } };
    await open({ status: 'PENDING_DELETION', deletionDueAt: '2026-12-25T00:00:00Z' });
    await screen.findByTestId('cancel-deletion-btn');
    await settle();
    expect(screen.queryByTestId('delete-now-btn')).not.toBeInTheDocument();
  });

  test('a project not yet scheduled shows no separate delete now button in the danger zone', async () => {
    await open();
    await screen.findByTestId('delete-project-btn');
    expect(screen.queryByTestId('delete-now-btn')).not.toBeInTheDocument();
  });

  test('a refused protection change shows the reason', async () => {
    vi.mocked(api.patch).mockRejectedValue({ response: { data: { error: 'Only an owner can do this' } } });
    await open();
    await userEvent.click(screen.getByTestId('deletion-protection-btn'));
    expect(await screen.findByTestId('deletion-protection-error')).toHaveTextContent('Only an owner can do this');
  });
});

// EXC-1241: the project stays ACTIVE when a MySQL rollout is not seen complete, so no failure banner shows it.
describe('an unfinished MySQL upgrade', () => {
  const said = 'The upgrade to MySQL 8.4.10 has not finished. Press "Upgrade to newest patch" again to continue; if it fails again, write to support.';
  const mysql = { databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.9' };

  test('is said on the version card of the active project, beside the button it names', async () => {
    await open({ ...mysql, failureKind: 'platform', failureMessage: said });
    const card = await screen.findByTestId('minor-upgrade-card');
    expect(within(card).getByTestId('minor-upgrade-unfinished')).toHaveTextContent(said);
    expect(within(card).getByRole('button', { name: 'Upgrade to newest patch' })).toBeEnabled();
  });

  test('is not there for a project that says nothing, or says something else', async () => {
    await open({ ...mysql, failureMessage: 'The database is busy' });
    const card = await screen.findByTestId('minor-upgrade-card');
    expect(within(card).queryByTestId('minor-upgrade-unfinished')).not.toBeInTheDocument();
  });
});
