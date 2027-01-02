import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, cleanup, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from './api/client';
import { database, plane, renderTab, resetPlane } from './components/services/v2/dbTabTestKit';
import { DangerCard } from './components/project/v2/settings/DangerCard';
import { DeleteDatabaseModal } from './components/containers/DeleteDatabaseModal';
import { DangerZone } from './pages/SettingsPage';
import { ProjectServicesPage } from './pages/ProjectServicesPage';
vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const GOES_ALL = /files, apps and members go/;
const main = (status = 'PENDING_DELETION') => database({ databaseName: 'shop_db', status } as never);
const ledger = (status = 'PENDING_DELETION') => database({ projectId: 'p2', databaseName: 'ledger_db', status } as never);
function project(first: string, second?: string, third?: string) {
  plane.config = { appHosting: true };
  plane.routes['/provision'] = [main(first), ...(second ? [ledger(second)] : []), ...(third ? [database({ projectId: 'p3', databaseName: 'books_db', status: third } as never)] : [])];
  plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'storefront', status: 'ACTIVE', createdAt: '2026-09-27T01:00:00Z', services: [
    { kind: 'database', id: 'p1', name: 'main', status: first }, ...(second ? [{ kind: 'database', id: 'p2', name: 'ledger', status: second }] : []),
    ...(third ? [{ kind: 'database', id: 'p3', name: 'books', status: third }] : []), { kind: 'app', id: 'a1', name: 'web', status: 'ACTIVE' }] }];
  for (const id of ['p1', 'p2', 'p3']) plane.routes[`/projects/${id}/apps/`] = [];
}
beforeEach(() => { resetPlane(); plane.routes['/orgs/org-1/my-access'] = { actions: { 'project:Delete': true } }; vi.mocked(api.delete).mockResolvedValue({ data: {} } as never); });
const settle = () => act(async () => { await new Promise((done) => setTimeout(done, 60)); });
async function askNow(of = main()) {
  renderTab(<DangerCard project={of} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={null} />);
  await userEvent.click(await screen.findByTestId('delete-now-btn'));
  await screen.findByTestId('modal-confirm');
  return screen.getByRole('dialog').textContent ?? '';
}

describe('two databases of a project wait for their deletion (EXC-1644)', () => {
  test.each([['the first', () => main(), 'main', 'ledger', 'p1'], ['the second', () => ledger(), 'ledger', 'main', 'p2']])('delete now on %s names it, says what goes and what stays', async (_, of, name, other, id) => {
    project('PENDING_DELETION', 'PENDING_DELETION');
    const text = await askNow(of());
    expect(text).toContain(`Delete database ${name} now`);
    expect(text).toContain(`deletes the database ${name} (`);
    expect(text).toContain(`What stays: ${other}, which waits for its own deletion and can still be taken back.`);
    expect(text).toContain('The project storefront, its apps and its members go only with its last database.');
    expect(text).not.toMatch(GOES_ALL);
    await userEvent.type(screen.getByTestId('confirm-input'), id); await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`/provision/${id}`, expect.objectContaining({ data: { lastDatabase: true, confirmDeleteBackups: true, deleteNow: true, confirm: id } })));
  });
  test('the page calls it the database, not the project, on both pages', async () => {
    project('PENDING_DELETION', 'PENDING_DELETION');
    for (const Card of [DangerCard, DangerZone]) {
      renderTab(<Card project={main()} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={null} />);
      await waitFor(() => expect(screen.getByTestId('deletion-scheduled')).toHaveTextContent('The database main is scheduled for deletion on'));
      cleanup();
    }
  });
  test('what a page says stays: the other databases only when one of them is not leaving, on all three places', async () => {
    plane.routes['/provision/p1'] = main();
    const places = [
      ['deletion-scheduled', () => <DangerCard project={main()} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={null} />],
      ['deletion-scheduled', () => <DangerZone project={main()} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={null} />],
      ['services-deletion-scheduled', () => <ProjectServicesPage />],
    ] as const;
    for (const [second, subject, stays] of [[undefined, 'This project', false], ['DELETING', 'This project', false], ['PENDING_DELETION', 'The database main', false], ['ACTIVE', 'The database main', true]] as const) {
      project('PENDING_DELETION', second);
      for (const [id, place] of places) {
        renderTab(place(), '/project/p1');
        const notice = await screen.findByTestId(id);
        await waitFor(() => expect(notice).toHaveTextContent(`${subject} is scheduled for deletion on`)); await settle();
        expect(notice).toHaveTextContent(`${subject} is scheduled for deletion on`);
        if (id === 'deletion-scheduled') expect((notice.textContent ?? '').includes('The project and its other databases stay.')).toBe(stays);
        cleanup();
      }
    }
  });
  test('the other one was taken back: the question is the one for a project that stays', async () => {
    project('PENDING_DELETION', 'ACTIVE');
    expect(await askNow()).toContain('What stays: the project storefront, its other databases (ledger), its apps and its members.');
  });
  test('three: the one that stays and the one that only waits are both named', async () => {
    project('PENDING_DELETION', 'ACTIVE', 'PENDING_DELETION');
    expect(await askNow()).toContain('its other databases (ledger; books, which waits for its own deletion and can still be taken back)');
  });
  test('three that wait: the two beside it are both named', async () => {
    project('PENDING_DELETION', 'PENDING_DELETION', 'PENDING_DELETION');
    expect(await askNow()).toContain('What stays: ledger, books, which wait for their own deletion and can still be taken back.');
  });
  test('the other one is being deleted already, or there is none: everything goes, as before', async () => {
    for (const second of ['DELETING', undefined]) {
      project('PENDING_DELETION', second);
      const text = await askNow();
      expect(text).toMatch(GOES_ALL); expect(text).not.toContain('What stays'); cleanup();
    }
  });
  test('an active one beside a waiting one: neither choice says that the project goes now, nor does the line under the backups box', async () => {
    project('PENDING_DELETION', 'ACTIVE'); // the page is the one of ledger, main waits
    renderTab(<DeleteDatabaseModal open project={ledger('ACTIVE')} legacyMessage="This stops it." onClose={vi.fn()} onConfirm={vi.fn()} loading={false} />);
    await screen.findByTestId('delete-timing-now');
    expect(screen.getByRole('dialog')).toHaveTextContent('main waits for deletion too and can still be taken back');
    await userEvent.click(screen.getByTestId('delete-timing-now'));
    const text = screen.getByRole('dialog').textContent ?? '';
    expect(text).toContain('deletes the database ledger ('); expect(text).not.toMatch(GOES_ALL);
    expect(screen.getByTestId('delete-backups-effect')).toHaveTextContent("Its backups are deleted with it. The project's apps and their disks stay.");
  });
  test('the refusal is announced also for a project that has no app', async () => {
    project('PENDING_DELETION', 'PENDING_DELETION');
    const [container] = plane.routes['/projects'] as { services: { kind: string }[] }[];
    container.services = container.services.filter(({ kind }) => kind === 'database');
    expect(await askNow()).toContain('One database of a project is always deleted last: the one its apps and sites run beside, also when there are none. If that is main, this is refused, and nothing is deleted, until the deletion of ledger has begun.');
  });
  test('the server refuses because the apps belong to it: the page shows the reason', async () => {
    project('PENDING_DELETION', 'PENDING_DELETION');
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 409, data: { error: "this database runs alongside the project's apps, so it is deleted last" } } } as never);
    expect(await askNow()).toContain('this is refused, and nothing is deleted, until the deletion of ledger has begun');
    await userEvent.type(screen.getByTestId('confirm-input'), 'p1'); await userEvent.click(screen.getByTestId('modal-confirm')); await settle();
    expect(await screen.findByTestId('delete-now-error')).toHaveTextContent('so it is deleted last');
  });
  test('a refused delete names the database on both pages, also when the other one only waits', async () => {
    const refusal = { response: { status: 409, data: { error: 'remove them first' } } };
    project('PENDING_DELETION', 'ACTIVE');
    for (const Card of [DangerCard, DangerZone]) {
      renderTab(<Card project={ledger('ACTIVE')} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={refusal} />);
      await waitFor(() => expect(screen.getByTestId('delete-error')).toHaveTextContent('The database ledger was not scheduled for deletion: remove them first'));
      cleanup();
    }
    project('PENDING_DELETION', 'PENDING_DELETION'); vi.mocked(api.delete).mockRejectedValue(refusal as never);
    await askNow(); await userEvent.type(screen.getByTestId('confirm-input'), 'p1'); await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByTestId('delete-now-error')).toHaveTextContent('The database main was not deleted: remove them first');
  });
});
