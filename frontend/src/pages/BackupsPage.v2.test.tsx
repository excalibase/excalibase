import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { BackupsPage } from './BackupsPage';

let studioV2 = true;

vi.mock('../hooks/useDeploymentMode', () => ({ useFeatureEnabled: () => ({ enabled: false, isLoading: false }), useStudioV2: () => ({ enabled: studioV2, isLoading: false }) }));
vi.mock('../hooks/useRouteProjectId', () => ({ useRouteProjectId: () => 'p1' }));
vi.mock('../hooks/useProvisioning', () => ({
  useInstance: () => ({ data: { projectId: 'p1', databaseType: 'POSTGRESQL' } }),
  useListBackups: () => ({ data: { backups: [{ id: 'b1', timestamp: '2026-10-01T00:00:00Z', status: 'COMPLETED', type: 'MANUAL', sizeBytes: 1024 }], backupEnabled: true, schedule: '', retentionDays: 0 }, isLoading: false }),
  useTriggerBackup: () => ({ mutate: vi.fn(), isPending: false }),
  useRestoreFromBackup: () => ({ mutate: vi.fn(), isPending: false, data: undefined }),
  useRestoreJob: () => ({ data: undefined }),
  RESTORE_RUNNING: 'RUNNING',
}));

describe('BackupsPage title and phone layout', () => {
  beforeEach(() => { studioV2 = true; });

  test('studio_v2: a Backups h1, and the three status cards stack on a phone', () => {
    const view = render(<BackupsPage />);
    expect(screen.getByRole('heading', { level: 1, name: 'Backups' })).toBeInTheDocument();
    expect(view.container.querySelector('.grid-cols-3')).toBeNull();
    expect(view.container.querySelector('.grid-cols-1.sm\\:grid-cols-3')).not.toBeNull();
  });

  test('flag off: no h1 and the cards keep three columns', () => {
    studioV2 = false;
    const view = render(<BackupsPage />);
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
    expect(view.container.querySelector('.grid-cols-3')).not.toBeNull();
  });

  test('studio_v2: the history table scrolls inside the card; flag off: it does not', () => {
    render(<BackupsPage />);
    expect(screen.getByTestId('backup-history')).toHaveClass('overflow-x-auto');
  });

  test('flag off: the history table has no scroll wrapper class', () => {
    studioV2 = false;
    render(<BackupsPage />);
    expect(screen.getByTestId('backup-history')).not.toHaveClass('overflow-x-auto');
  });
});
