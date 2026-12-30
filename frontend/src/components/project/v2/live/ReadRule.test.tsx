import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen } from '@testing-library/react';
import { api } from '../../../../api/client';
import { plane, renderTab, resetPlane } from '../../../services/v2/dbTabTestKit';
import { ReadRule } from './ReadRule';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

beforeEach(() => resetPlane());

describe('read rule', () => {
  test('rules that cannot be read are said, and no choice is offered', async () => {
    plane.failing.add('/provision/p1/permissions/');
    renderTab(<ReadRule projectId="p1" table="app.orders" name="orders" />);
    expect(await screen.findByRole('alert')).toHaveTextContent('The server said no');
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
  });
});
