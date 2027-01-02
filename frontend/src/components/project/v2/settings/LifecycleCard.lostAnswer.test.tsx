import { beforeEach, expect, test, vi } from 'vitest';
import { act, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { database, plane, renderTab, resetPlane } from '../../../services/v2/dbTabTestKit';
import { LifecycleCard } from './LifecycleCard';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

beforeEach(() => resetPlane());

// EXC-1656: the person sees the operation go on, whatever one answer did.
test.each([
  ['pause', 'ACTIVE', 'PAUSING', 'Pausing: taking a backup'],
  ['resume', 'PAUSED', 'RESUMING', 'Resuming: starting the database'],
])('one lost answer during a %s leaves the screen as it is', async (operation, before, goingOn, words) => {
  const main = database({ databaseName: 'app', status: before });
  plane.routes['/projects'] = [];
  plane.routes['/provision'] = [main];
  plane.routes['/provision/p1'] = { ...main, status: goingOn };
  renderTab(<LifecycleCard project={main} />);
  vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { projectId: 'p1', status: goingOn } } as never);
  const button = await screen.findByRole('button', { name: operation === 'pause' ? 'Pause database' : 'Resume database' });
  await waitFor(() => expect(button).toBeEnabled());
  const real = vi.mocked(api.get).getMockImplementation()!;
  let lost = 0;
  vi.mocked(api.get).mockImplementation(((url: string) => (url === '/provision/p1' && lost++ === 0 ? Promise.reject(new Error('Network Error')) : real(url))) as never);
  await userEvent.click(button);
  if (operation === 'pause') await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Yes, pause' }));
  await waitFor(() => expect(lost).toBeGreaterThan(0));
  await act(async () => new Promise((resolve) => setTimeout(resolve, 3200)));
  expect(lost).toBeGreaterThan(1);
  expect(screen.getByTestId('lifecycle-pending')).toHaveTextContent(words);
  expect(screen.queryByTestId('lifecycle-error')).not.toBeInTheDocument();
}, 15_000);
