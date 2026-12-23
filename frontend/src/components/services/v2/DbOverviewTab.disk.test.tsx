import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import { DbOverviewTab } from './DbOverviewTab';
import { DISK_GROW_POLL_MS } from '../../../api/clusterSettings';
import { api } from '../../../api/client';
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

  test('asks for no cluster on a single host', async () => {
    const project = database({ deploymentMode: 'docker' });
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { diskGrowFailed: true };
    renderTab(<DbOverviewTab project={project} />);
    expect(await screen.findByText('Live state')).toBeInTheDocument();
    await settle();
    expect(screen.queryByText(TITLE)).not.toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.map(([url]) => url)).not.toContain('/provision/p1/cluster');
  });

  test('promises nothing it has not checked: no cause and no safety claim', async () => {
    const project = database();
    plane.routes['/provision/p1'] = project;
    plane.routes['/provision/p1/cluster'] = { diskGrowFailed: true };
    renderTab(<DbOverviewTab project={project} />);
    const notice = await screen.findByRole('alert');
    expect(notice).not.toHaveTextContent(/no room|data is safe/i);
  });

  test('keeps asking while the notice is shown and drops it once the disk has grown', async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const project = database();
      plane.routes['/provision/p1'] = project;
      plane.routes['/provision/p1/cluster'] = { diskGrowFailed: true };
      renderTab(<DbOverviewTab project={project} />);
      expect(await screen.findByText(TITLE)).toBeInTheDocument();
      plane.routes['/provision/p1/cluster'] = { diskGrowFailed: false };
      await vi.advanceTimersByTimeAsync(DISK_GROW_POLL_MS + 100);
      await waitFor(() => expect(screen.queryByText(TITLE)).not.toBeInTheDocument());
    } finally {
      vi.useRealTimers();
    }
  });
});
