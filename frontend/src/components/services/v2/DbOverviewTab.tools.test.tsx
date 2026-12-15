import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import { DbOverviewTab } from './DbOverviewTab';
import { database, plane, renderTab, resetPlane } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

describe('database overview: the pages that have no card of their own', () => {
  beforeEach(resetPlane);

  test('links to the SQL editor and the schema of this project', async () => {
    plane.routes['/provision/p1'] = database();
    renderTab(<DbOverviewTab project={database()} />);
    expect(await screen.findByRole('link', { name: 'Open SQL editor' })).toHaveAttribute('href', '/project/p1/sql');
    expect(screen.getByRole('link', { name: 'Schema' })).toHaveAttribute('href', '/project/p1/schema');
  });
});
