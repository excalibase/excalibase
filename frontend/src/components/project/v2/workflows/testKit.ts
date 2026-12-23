import { vi } from 'vitest';
import { api } from '../../../../api/client';
import { plane, resetPlane } from '../../../services/v2/dbTabTestKit';
import { run, SOURCE, workflow } from './fixtures';

export const BASE = '/projects/p1';

// One project with one workflow and one finished run, on an installation with workflows on.
export function resetWorkflows(role = 'developer') {
  resetPlane();
  plane.role = role;
  plane.features = { workflows: true };
  plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1', projectName: 'Shop' };
  plane.routes[`${BASE}/workflows/`] = { workflows: [workflow()] };
  plane.routes[`${BASE}/workflows/wf_1`] = { ...workflow(), source: SOURCE, definition: { id: 'daily', tasks: [{ key: 'hello', type: 'log' }] } };
  plane.routes[`${BASE}/workflows/wf_1/revisions`] = { revisions: [
    { revision: 2, createdBy: 'ann', createdAt: '2026-12-21T10:00:00Z', source: SOURCE },
    { revision: 1, createdBy: 'bob', createdAt: '2026-12-20T10:00:00Z', source: SOURCE.replace('message: hi', 'message: hello') },
  ] };
  plane.routes[`${BASE}/workflow-executions/*`] = { executions: [run()] };
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
}
