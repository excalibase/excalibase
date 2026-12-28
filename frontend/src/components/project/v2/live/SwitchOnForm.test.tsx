import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { plane, renderTab, resetPlane } from '../../../services/v2/dbTabTestKit';
import { SwitchOnForm } from './SwitchOnForm';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

beforeEach(() => {
  resetPlane();
  plane.routes['/projects/p1/documentdb/databases/app/collections/orders/sample'] = { documents: [{ _id: 'a', title: 't' }] };
});

describe('switch on form', () => {
  test('a field cannot be added twice, as id, or with characters that cannot be declared', async () => {
    renderTab(<SwitchOnForm projectId="p1" database="app" name="orders" first={false} isSetUp sqlBeside={false} onDone={() => {}} />);
    const input = await screen.findByLabelText('New field');
    const add = screen.getByRole('button', { name: 'Add field' });
    for (const name of ['title', 'id', 'first-name', '2x']) {
      await userEvent.clear(input);
      await userEvent.type(input, name);
      expect(add).toBeDisabled();
    }
    expect(screen.getByTestId('live-consequences')).not.toHaveTextContent('not SQL tables');
  });
});
