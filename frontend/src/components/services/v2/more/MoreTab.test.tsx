import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { database, plane, renderTab, resetPlane, settle } from '../dbTabTestKit';
import { MoreTab } from './MoreTab';
import { useHeldSecret } from '../../../../stores/held-secret';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

beforeEach(() => {
  resetPlane();
  useHeldSecret.setState({ holders: [] });
  plane.routes['/provision/p1'] = database();
  plane.routes['/schema/p1/roles'] = [{ name: 'reporting', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1 }];
  plane.routes['/schema/p1/tables'] = [];
});

const nav = () => within(screen.getByRole('navigation', { name: 'More database pages' }));
const at = (query: string) => `/project/p1?service=database&tab=more${query}`;

describe('the More tab', () => {
  test('lists the pages by group and opens the one in the URL', async () => {
    renderTab(<MoreTab project={database()} />, at('&view=roles'));
    expect(await screen.findByTestId('roles-page')).toBeInTheDocument();
    expect(nav().getByRole('link', { name: 'Roles' })).toHaveAttribute('aria-current', 'page');
    for (const label of ['Indexes', 'Functions', 'Triggers', 'Types', 'Extensions', 'Row-level security', 'Migrations', 'Snapshots', 'Advisors']) expect(nav().getByRole('link', { name: label })).toBeInTheDocument();
    expect(nav().queryByRole('link', { name: 'Documents' })).not.toBeInTheDocument();
  });

  test('a link keeps the panel parameters and changes only the view', async () => {
    renderTab(<MoreTab project={database()} />, at('&view=roles'));
    await screen.findByTestId('roles-page');
    const href = nav().getByRole('link', { name: 'Triggers' }).getAttribute('href') ?? '';
    const params = new URLSearchParams(href.split('?')[1]);
    expect(params.get('view')).toBe('triggers');
    expect(params.get('tab')).toBe('more');
    expect(params.get('service')).toBe('database');
  });

  test('choosing a page shows it', async () => {
    plane.routes['/schema/p1/triggers'] = [];
    renderTab(<MoreTab project={database()} />, at('&view=roles'));
    await screen.findByTestId('roles-page');
    await userEvent.click(nav().getByRole('link', { name: 'Triggers' }));
    expect(await screen.findByTestId('triggers-page')).toBeInTheDocument();
  });

  test('with a secret on screen, leaving asks first and a refusal stays put', async () => {
    renderTab(<MoreTab project={database()} />, at('&view=roles'));
    await screen.findByTestId('roles-page');
    useHeldSecret.getState().hold('x');
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(nav().getByRole('link', { name: 'Types' }));
    expect(confirm).toHaveBeenCalled();
    expect(screen.getByTestId('roles-page')).toBeInTheDocument();
    confirm.mockRestore();
  });

  test('a MySQL project is offered only the pages that work there', async () => {
    plane.routes['/provision/p1'] = database({ databaseType: 'MYSQL' });
    renderTab(<MoreTab project={database({ databaseType: 'MYSQL' })} />, at(''));
    await settle();
    expect(nav().getAllByRole('link').map((l) => l.textContent)).toEqual(['Indexes', 'Functions', 'Advisors']);
  });

  test('an old Postgres-only URL on MySQL still says why, not a blank', async () => {
    plane.routes['/provision/p1'] = database({ databaseType: 'MYSQL' });
    renderTab(<MoreTab project={database({ databaseType: 'MYSQL' })} />, at('&view=roles'));
    expect(await screen.findByText(/PostgreSQL/)).toBeInTheDocument();
    expect(screen.queryByTestId('roles-page')).not.toBeInTheDocument();
  });

  test('a database that is not running explains it instead of loading', async () => {
    plane.routes['/provision/p1'] = database({ status: 'PAUSED' });
    renderTab(<MoreTab project={database({ status: 'PAUSED' })} />, at('&view=roles'));
    expect(await screen.findByText('This project is paused')).toBeInTheDocument();
    expect(screen.queryByTestId('roles-page')).not.toBeInTheDocument();
  });

  test('a DocumentDB project is offered Documents and Mongo users', async () => {
    plane.routes['/provision/p1'] = database({ documentDb: true });
    renderTab(<MoreTab project={database({ documentDb: true })} />, at('&view=mongo-users'));
    await settle();
    expect(nav().getByRole('link', { name: 'Documents' })).toBeInTheDocument();
    expect(nav().getByRole('link', { name: 'Mongo users' })).toBeInTheDocument();
  });
});
