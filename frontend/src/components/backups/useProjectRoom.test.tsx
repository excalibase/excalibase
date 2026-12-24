import { describe, test, expect, vi, beforeEach } from 'vitest';
import { renderHook } from '@testing-library/react';
import { useProjectRoom } from './useProjectRoom';
import { useMemberOrgs, useMyProjects } from '../../hooks/useMemberOrgs';
import { useTiers } from '../../api/tiers';
import { useUsageOptions } from '../../pages/usage/useOrgUsage';

vi.mock('../../hooks/useMemberOrgs', () => ({ useMemberOrgs: vi.fn(), useMyProjects: vi.fn() }));
vi.mock('../../api/tiers', () => ({ useTiers: vi.fn() }));
vi.mock('../../pages/usage/useOrgUsage', () => ({ useUsageOptions: vi.fn() }));

const project = (projectId: string, orgId: string, status = 'ACTIVE') => ({ projectId, orgId, status });

function world(projects: unknown[], maxProjects: number, options: object = { ready: true }) {
  vi.mocked(useMyProjects).mockReturnValue({ data: projects } as never);
  vi.mocked(useMemberOrgs).mockReturnValue({ orgs: [{ id: 'o1', tier: 'free' }, { id: 'o2', tier: 'free' }] } as never);
  vi.mocked(useTiers).mockReturnValue({ data: [{ tier: 'free', maxProjects }] } as never);
  vi.mocked(useUsageOptions).mockReturnValue(options as never);
}

describe('useProjectRoom', () => {
  beforeEach(() => vi.clearAllMocks());

  test("counts the projects of this project's own organisation against its plan", () => {
    world([project('p1', 'o1'), project('p2', 'o2'), project('p3', 'o2')], 1);
    expect(renderHook(() => useProjectRoom('p1')).result.current).toEqual({ full: true, used: 1, limit: 1 });
  });

  test('reads the limit the server has in force, not only the one saved on the plan', () => {
    world([project('p1', 'o1')], 5);
    vi.mocked(useTiers).mockReturnValue({ data: [{ tier: 'free', maxProjects: 5, maxProjectsInForce: 1 }] } as never);
    expect(renderHook(() => useProjectRoom('p1')).result.current).toEqual({ full: true, used: 1, limit: 1 });
  });

  test('has room below the limit', () => {
    world([project('p1', 'o1')], 2);
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
  });

  test('claims nothing while the lists are unread or the install has no limit', () => {
    world([], 1);
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
    world([project('p1', 'o1')], 1, { ready: true, selfHosted: true });
    expect(renderHook(() => useProjectRoom('p1')).result.current.full).toBe(false);
  });
});
