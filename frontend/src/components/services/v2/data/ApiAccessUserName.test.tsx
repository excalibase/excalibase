import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen } from '@testing-library/react';
import { isSessionVariable, ownerOnlyExpression } from '../../../../utils/permissionRules';
import { ApiAccessView } from './ApiAccessView';
import { plane, renderTab, resetPlane } from '../dbTabTestKit';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

beforeEach(resetPlane);

describe('the help under the access rules (EXC-1637)', () => {
  test('it names the signed-in end user with the name a rule can use', async () => {
    plane.routes['/provision/p1/permissions/'] = { projectId: 'p1', version: 1, functions: [], functionPermissions: [], tables: [] };
    plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1' };
    renderTab(<ApiAccessView projectId="p1" tables={[{ name: 'orders', schema: 'public' }]} />);
    const help = (await screen.findByText(/signed-in end users of your app/)).closest('span')!;
    const name = help.querySelector('code')!.textContent!;
    expect(isSessionVariable(name)).toBe(true);
    expect(ownerOnlyExpression('owner_id')).toEqual({ owner_id: { _eq: name } });
    expect(help).toHaveTextContent(`${name} is their id.`);
  });
});
