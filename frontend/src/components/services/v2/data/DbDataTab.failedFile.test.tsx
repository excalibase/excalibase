import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { LazyPart } from '../../../ui/v2/LazyPart';
import { database, plane, renderTab, resetPlane } from '../dbTabTestKit';
import { DbDataTab } from './DbDataTab';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));
vi.mock('../../../schema/SchemaCanvas', () => ({ SchemaCanvas: () => <div /> }));

// The next file a view asks for is held here, so a test says when and how its fetch fails.
const net = vi.hoisted(() => ({ hold: false, asked: 0, fail: (): void => undefined }));
vi.mock('../../../../utils/lazyPart', async (original) => {
  const real = await original<typeof import('../../../../utils/lazyPart')>();
  const lazyPart: typeof real.lazyPart = (load) => real.lazyPart(async () => {
    net.asked += 1;
    if (net.hold) await new Promise((_, reject) => { net.fail = () => reject(new TypeError('Failed to fetch dynamically imported module')); });
    return load();
  });
  return { ...real, lazyPart };
});

beforeEach(() => {
  resetPlane();
  net.hold = false;
  vi.spyOn(console, 'error').mockImplementation(() => undefined);
  plane.routes['/provision/p1'] = database();
  plane.routes['/schema/p1/tables'] = [{ name: 'orders', schema: 'public', type: 'BASE TABLE', comment: null }];
  plane.routes['/schema/p1/tables/orders/columns'] = [{ name: 'id', dataType: 'int4', nullable: false, primaryKey: true, unique: true, defaultValue: null, ordinalPosition: 1 }];
  plane.routes['/schema/p1/tables/orders/rows'] = { columns: [{ name: 'id', dataType: 'int4' }], rows: [[1]], totalCount: 1 };
  plane.routes['/schema/p1/relationships'] = [];
});

// As the database panel holds it: one boundary around the whole tab.
const open = (query: string) => renderTab(<LazyPart fallback={<p>Loading the tab</p>}><DbDataTab project={database()} /></LazyPart>, `/project/p1?service=database&tab=data${query}`);
const go = (name: string) => userEvent.click(within(screen.getByTestId('tables-page')).getByRole('link', { name }));
const failNow = () => act(async () => net.fail());

describe('a view of the Data tab whose file fails', () => {
  test('after the person went to another view: the next click asks for it again', async () => {
    open('&table=orders');
    await screen.findByTestId('row-count');
    net.hold = true;
    await go('Schema');
    const asked = net.asked;
    await go('orders');
    await failNow();
    net.hold = false;

    await go('Schema');

    expect(await screen.findByTestId('schema-page')).toBeInTheDocument();
    expect(net.asked).toBe(asked + 1);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('while it is looked at: the message takes the place of the view only, and another view opens', async () => {
    open('&table=orders');
    await screen.findByTestId('row-count');
    net.hold = true;
    await go('API access');
    await failNow();

    expect(await screen.findByRole('alert')).toHaveTextContent('could not be shown');
    net.hold = false;
    await go('orders');
    expect(await screen.findByTestId('row-count')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });
});
