import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import { DbOverviewTab } from './DbOverviewTab';
import { database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const TITLE = 'The disk could not be made bigger';

describe('database overview, a disk that could not grow (EXC-1191)', () => {
  beforeEach(resetPlane);

  test('says so although the project reads Active', async () => {
    const project = database();
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { diskGrowFailed: true };
    renderTab(<DbOverviewTab project={project} />);
    expect(await screen.findByRole('alert')).toHaveTextContent(TITLE);
  });

  test('says nothing for a healthy disk', async () => {
    const project = database();
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { diskGrowFailed: false };
    renderTab(<DbOverviewTab project={project} />);
    expect(await screen.findByText('Live state')).toBeInTheDocument();
    await settle();
    expect(screen.queryByText(TITLE)).not.toBeInTheDocument();
  });
});
