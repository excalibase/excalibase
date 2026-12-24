import { describe, test, expect, vi, beforeEach } from 'vitest';
import { renderHook } from '@testing-library/react';
import { useProjectRoom } from './useProjectRoom';
import { useMemberOrgs, useMyProjects } from '../../hooks/useMemberOrgs';
import { useTiers } from '../../api/tiers';
import { useUsageOptions } from '../../pages/usage/useOrgUsage';
import { useProjectContainers } from '../../api/projectContainers';

vi.mock('../../hooks/useMemberOrgs', () => ({ useMemberOrgs: vi.fn(), useMyProjects: vi.fn() }));
vi.mock('../../api/projectContainers', () => ({ useProjectContainers: vi.fn() }));
vi.mock('../../api/tiers', () => ({ useTiers: vi.fn() }));
vi.mock('../../pages/usage/useOrgUsage', () => ({ useUsageOptions: vi.fn() }));

const project = (projectId: string, orgId: string, status = 'ACTIVE') => ({ projectId, orgId, status });

function world(projects: unknown[], maxProjects: number, options: object = { ready: true }) {
  vi.mocked(useMyProjects).mockReturnValue({ data: projects } as never);
  vi.mocked(useMemberOrgs).mockReturnValue({ orgs: [{ id: 'o1', tier: 'free' }, { id: 'o2', tier: 'free' }] } as never);
  vi.mocked(useTiers).mockReturnValue({ data: [{ tier: 'free', maxProjects }] } as never);
  vi.mocked(useUsageOptions).mockReturnValue(options as never);
  holding(projects as { projectId: string; orgId: string; status: string }[]);
}

// One project holding each database, unless a test says which hold what.
function holding(databases: { projectId: string; orgId: string; status: string }[], containers?: unknown[]) {
  const each = databases.map((d) => ({ id: d.projectId, orgId: d.orgId, status: d.status, services: [{ kind: 'database', id: d.projectId, status: d.status }] }));
  vi.mocked(useProjectContainers).mockReturnValue({ containers: containers ?? each, loaded: true } as never);
}

describe('useProjectRoom', () => {
  beforeEach(() => vi.clearAllMocks());

  test("counts the projects of this project's own organisation against its plan", () => {
    world([project('p1', 'o1'), project('p2', 'o2'), project('p3', 'o2')], 1);
    expect(renderHook(() => useProjectRoom('p1')).result.current).toEqual({ full: true, limit: 1 });
  });

  test('reads the limit the server has in force, not only the one saved on the plan', () => {
    world([project('p1', 'o1')], 5);
    vi.mocked(useTiers).mockReturnValue({ data: [{ tier: 'free', maxProjects: 5, maxProjectsInForce: 1 }] } as never);
    expect(renderHook(() => useProjectRoom('p1')).result.current).toEqual({ full: true, limit: 1 });
  });

  test('has room below the limit', () => {
    world([project('p1', 'o1')], 2);
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
  });

  test('two databases in one project are one project', () => {
    const databases = [project('p1', 'o1'), project('p2', 'o1')];
    world(databases, 2);
    holding(databases, [{ id: 'c1', orgId: 'o1', status: 'ACTIVE', services: databases.map((d) => ({ kind: 'database', id: d.projectId, status: 'ACTIVE' })) }]);
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
  });

  test('claims nothing while the lists are unread or the install has no limit', () => {
    world([], 1);
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
    world([project('p1', 'o1')], 1, { ready: true, selfHosted: true });
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
  });
});
