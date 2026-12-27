import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import { DbOverviewTab } from './DbOverviewTab';
import { database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const TITLE = 'New copies are still filling';

describe('database overview, copies that are still filling (EXC-1012)', () => {
  beforeEach(resetPlane);

  test('says so although the project reads Active', async () => {
    const project = database();
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { copiesFilling: true };
    renderTab(<DbOverviewTab project={project} />);
    const notice = await screen.findByRole('status', { name: TITLE });
    // Writes can be stopped while the copies fill, so the notice promises no running database.
    expect(notice).not.toHaveTextContent(/is running/i);
  });

  test('says nothing once they are full', async () => {
    const project = database();
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { copiesFilling: false };
    renderTab(<DbOverviewTab project={project} />);
    expect(await screen.findByText('Live state')).toBeInTheDocument();
    await settle();
    expect(screen.queryByText(TITLE)).not.toBeInTheDocument();
  });

  test('says so for a MySQL project', async () => {
    const project = database({ databaseType: 'MYSQL' });
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { copiesFilling: true };
    renderTab(<DbOverviewTab project={project} />);
    expect(await screen.findByRole('status', { name: TITLE })).toBeInTheDocument();
  });
});
