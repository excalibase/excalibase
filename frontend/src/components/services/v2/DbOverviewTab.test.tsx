import { test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import { DbOverviewTab } from './DbOverviewTab';
import { database, plane, renderTab, resetPlane } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

beforeEach(resetPlane);

test('a backup list that cannot be read is not "no backup has run"', async () => {
  plane.routes['/provision/p1'] = database();
  plane.failing.add('/provision/p1/backup/list');
  renderTab(<DbOverviewTab project={database()} />);
  expect(await screen.findByText(/The backups cannot be read just now/, {}, { timeout: 8000 })).toBeInTheDocument();
  expect(screen.queryByText(/No backup has run yet/)).not.toBeInTheDocument();
}, 10000);
