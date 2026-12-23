import { describe, test, expect } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';
import { HealthWidget } from '../../pages/home/HomeWidgets';
import { MemoryRouter } from 'react-router-dom';
import { databaseServiceStatus } from './serviceStatus';
import { DatabaseOverviewHeader } from '../shared/DatabaseOverviewHeader';
import { attentionItems, healthCounts, projectStatus } from '../../pages/home/model';
import type { DatabaseInstance } from '../../types';

// EXC-1202: a database with no copy up reads as down, not as running.
const project = (databaseState?: 'DOWN' | 'UNKNOWN') =>
  ({ projectId: 'p1', projectName: 'shop', orgId: 'o1', status: 'ACTIVE', currentStage: 'COMPLETED', tier: 'FREE', databaseType: 'POSTGRESQL', databaseState }) as DatabaseInstance;
const down = project('DOWN');
const unread = project('UNKNOWN');

describe('a database that is down (EXC-1202)', () => {
  test('the service card says Down, and Running again once a copy is up', () => {
    expect(databaseServiceStatus(down)).toEqual({ label: 'Down', tone: 'error' });
    expect(databaseServiceStatus(project()).label).toBe('Running');
  });

  test('the project list, the counts and the attention list say it too', () => {
    const services = { apps: 0, sites: 0 };
    expect(projectStatus(down, services)).toMatchObject({ label: 'Down', tone: 'red' });
    expect(healthCounts([down, project()])).toMatchObject({ running: 1, failing: 1 });
    const items = attentionItems({ projects: [down], tokens: [], apps: [], now: new Date() });
    expect(items.map((item) => item.after)).toEqual([' has a database that is down.']);
  });

  test('the project page badge says Down instead of Active', () => {
    render(<MemoryRouter><DatabaseOverviewHeader instance={down} /></MemoryRouter>);
    expect(screen.getByText('Down')).toBeInTheDocument();
    expect(screen.queryByText('Active')).not.toBeInTheDocument();
  });

  test('a database that cannot be read is neither Running nor Down anywhere', () => {
    expect(databaseServiceStatus(unread)).toEqual({ label: 'Unknown', tone: 'neutral' });
    const services = { apps: 0, sites: 0 };
    expect(projectStatus(unread, services)).toMatchObject({ label: 'Unknown', tone: 'neutral' });
    expect(healthCounts([unread])).toEqual({ running: 0, paused: 0, failing: 0, inProgress: 0, unknown: 1 });
    render(<HealthWidget counts={healthCounts([unread])} failingApps={0} />);
    expect(screen.getByText('1 with unknown state')).toBeInTheDocument();
    cleanup();
    expect(attentionItems({ projects: [unread], tokens: [], apps: [], now: new Date() })).toEqual([]);
    render(<MemoryRouter><DatabaseOverviewHeader instance={unread} /></MemoryRouter>);
    expect(screen.getByText('Unknown')).toBeInTheDocument();
  });
});
