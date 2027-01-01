import { beforeEach, describe, expect, test, vi } from 'vitest';
import { act, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { LazyPart } from '../../../ui/v2/LazyPart';
import { database, plane, renderTab, resetPlane } from '../dbTabTestKit';
import { MoreTab } from './MoreTab';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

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
  plane.routes['/schema/p1/roles'] = [];
  plane.routes['/schema/p1/triggers'] = [];
});

// As the database panel holds it: one boundary around the whole tab.
const open = (query: string) => renderTab(<LazyPart fallback={<p>Loading the tab</p>}><MoreTab project={database()} /></LazyPart>, `/project/p1?service=database&tab=more${query}`);
const go = (name: string) => userEvent.click(within(screen.getByRole('navigation', { name: 'More database pages' })).getByRole('link', { name }));
const failNow = () => act(async () => net.fail());

describe('a view of the More tab whose file fails', () => {
  test('after the person went to another view: the next click asks for it again', async () => {
    open('&view=roles');
    await screen.findByTestId('roles-page');
    net.hold = true;
    await go('Triggers');
    const asked = net.asked;
    await go('Roles');
    await failNow();
    net.hold = false;

    await go('Triggers');

    expect(await screen.findByTestId('triggers-page')).toBeInTheDocument();
    expect(net.asked).toBe(asked + 1);
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('while it is looked at: the message takes the place of the view only, and another view opens', async () => {
    open('&view=roles');
    await screen.findByTestId('roles-page');
    net.hold = true;
    await go('Types');
    await failNow();

    expect(await screen.findByRole('alert')).toHaveTextContent('could not be shown');
    net.hold = false;
    await go('Roles');
    expect(await screen.findByTestId('roles-page')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });
});
