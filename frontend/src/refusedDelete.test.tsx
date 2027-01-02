import { beforeEach, expect, test, vi } from 'vitest';
import { cleanup, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from './api/client';
import { database, plane, renderTab, resetPlane } from './components/services/v2/dbTabTestKit';
import { DangerCard } from './components/project/v2/settings/DangerCard';
import { DangerZone } from './pages/SettingsPage';
import { useAuthStore } from './stores/auth-store';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const refusal = { response: { status: 409, data: { error: 'remove them first' } } };
const main = database({ databaseName: 'app' });
const second = database({ projectId: 'p2', databaseName: 'stats' });
const svc = (id: string, name: string) => ({ kind: 'database', id, name, status: 'ACTIVE' });
const install = (services: unknown[]) => {
  plane.routes['/projects'] = [{ id: 'prj-1', orgId: 'org-1', name: 'shop', status: 'ACTIVE', namespace: 'ns', createdAt: '2026-09-27T01:00:00Z', services }];
  plane.routes['/provision'] = [main, second];
  plane.routes['/projects/p1/apps/'] = [];
  plane.routes['/projects/p2/apps/'] = [];
};

beforeEach(() => {
  cleanup();
  resetPlane();
  plane.config = { appHosting: true };
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'platform_admin' } });
});

test.each([['the settings tab', DangerCard], ['the settings page', DangerZone]])('%s names the database whose delete was refused', async (_, Card) => {
  install([svc('p1', 'main'), svc('p2', 'umamidb')]);
  renderTab(<Card project={second} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={refusal} />);
  await waitFor(() => expect(screen.getByTestId('delete-error')).toHaveTextContent('The database umamidb was not scheduled for deletion: remove them first'));
});

test.each([['the settings tab', DangerCard], ['the settings page', DangerZone]])('%s names the project when it has one database', async (_, Card) => {
  install([svc('p2', 'umamidb')]);
  renderTab(<Card project={second} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={refusal} />);
  await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/p2/apps/'));
  expect(screen.getByTestId('delete-error')).toHaveTextContent('The project was not scheduled for deletion: remove them first');
});

test('a refused "delete now" names the database', async () => {
  install([svc('p1', 'main'), { ...svc('p2', 'umamidb'), status: 'PENDING_DELETION' }]);
  vi.mocked(api.delete).mockRejectedValue(refusal);
  renderTab(<DangerCard project={{ ...second, status: 'PENDING_DELETION' }} protectedFromDeletion={false} onDelete={vi.fn()} deleting={false} deleteError={null} />);
  await userEvent.click(await screen.findByTestId('delete-now-btn'));
  const dialog = await screen.findByRole('dialog');
  await waitFor(() => expect(dialog.querySelector('input')).not.toBeNull());
  await userEvent.type(dialog.querySelector('input') as HTMLInputElement, 'p2');
  const buttons = [...dialog.querySelectorAll('button')];
  await userEvent.click(buttons[buttons.length - 1]);
  await waitFor(() => expect(screen.getByTestId('delete-now-error')).toHaveTextContent('The database umamidb was not deleted: remove them first'));
});
