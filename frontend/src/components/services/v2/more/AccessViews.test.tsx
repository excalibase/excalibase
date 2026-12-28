import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../../../../api/client';
import { useHeldSecret } from '../../../../stores/held-secret';
import { database, plane, renderTab, resetPlane, settle } from '../dbTabTestKit';
import { RolesView } from './RolesView';
import { PoliciesView } from './PoliciesView';
import { MongoUsersView } from './MongoUsersView';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

beforeEach(() => {
  resetPlane();
  useHeldSecret.setState({ holders: [] });
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
  plane.routes['/provision/p1'] = database();
});

const dialog = () => within(screen.getByRole('dialog'));
const refusal = (error: string) => Object.assign(new Error('x'), { response: { status: 400, data: { error } } });

describe('roles', () => {
  const ROLES = [
    { name: 'postgres', login: true, superuser: true, createDb: true, createRole: true, connLimit: -1 },
    { name: 'reporting', login: false, superuser: false, createDb: false, createRole: true, connLimit: 5 },
  ];

  test('shows every column the old page had and offers no drop for a superuser', async () => {
    plane.routes['/schema/p1/roles'] = ROLES;
    renderTab(<RolesView project={database()} />);
    const row = await screen.findByTestId('role-row-reporting');
    expect(within(row).getByText('5')).toBeInTheDocument();
    expect(within(screen.getByTestId('role-row-postgres')).getByText('unlimited')).toBeInTheDocument();
    for (const name of ['Name', 'Login', 'Superuser', 'Create DB', 'Create role', 'Connections']) expect(screen.getByRole('columnheader', { name })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Drop role postgres' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Drop role reporting' })).toBeInTheDocument();
  });

  test('offers no Drop for a role the server always refuses to drop', async () => {
    plane.routes['/schema/p1/roles'] = [...ROLES, { name: 'excalibase_app', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1, protected: true }];
    renderTab(<RolesView project={database()} />);
    await screen.findByTestId('role-row-excalibase_app');
    expect(screen.queryByRole('button', { name: 'Drop role excalibase_app' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Drop role reporting' })).toBeInTheDocument();
  });

  test('creates a role with a name, a password and the login switch', async () => {
    plane.routes['/schema/p1/roles'] = ROLES;
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New role' }));
    expect(screen.getByRole('button', { name: 'Create role' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Role name'), 'analyst');
    await userEvent.type(screen.getByLabelText('Password'), 'p4ss');
    await userEvent.click(screen.getByRole('checkbox', { name: 'Can log in' }));
    await userEvent.click(screen.getByRole('button', { name: 'Create role' }));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/roles', { name: 'analyst', password: 'p4ss', login: false });
  });

  test('a refused create keeps the form and says why', async () => {
    plane.routes['/schema/p1/roles'] = ROLES;
    vi.mocked(api.post).mockRejectedValue(refusal('role "analyst" already exists'));
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New role' }));
    await userEvent.type(screen.getByLabelText('Role name'), 'analyst');
    await userEvent.click(screen.getByRole('button', { name: 'Create role' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('role "analyst" already exists');
    expect(screen.getByLabelText('Role name')).toHaveValue('analyst');
  });

  test('dropping asks first, names the role and sends nothing until confirmed', async () => {
    plane.routes['/schema/p1/roles'] = ROLES;
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Drop role reporting' }));
    expect(dialog().getByText(/"reporting"/)).toBeInTheDocument();
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(dialog().getByRole('button', { name: 'Cancel' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole('button', { name: 'Drop role reporting' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Drop role' }));
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/roles/reporting');
  });

  test('a refused drop is shown inside the dialog and the dialog stays', async () => {
    plane.routes['/schema/p1/roles'] = ROLES;
    vi.mocked(api.delete).mockRejectedValue(refusal('role "reporting" cannot be dropped because some objects depend on it'));
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Drop role reporting' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Drop role' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('some objects depend on it');
  });
});

describe('changing the password of a role', () => {
  const role = (name: string, more: object = {}) => ({ name, login: true, superuser: false, createDb: false, createRole: false, connLimit: -1, ...more });
  const ROLES = [role('postgres', { superuser: true }), role('excalibase_app', { protected: true }), role('a_group', { login: false }), role('team reads')];
  const change = () => screen.findByRole('button', { name: 'Change password of role team reads' });

  beforeEach(() => {
    plane.routes['/schema/p1/roles'] = ROLES;
    vi.mocked(api.put).mockReset().mockResolvedValue({ data: {} } as never);
  });

  test('is offered for a role the customer made that can log in, and no other', async () => {
    renderTab(<RolesView project={database()} />);
    expect(await change()).toBeEnabled();
    for (const name of ['postgres', 'excalibase_app', 'a_group']) {
      expect(screen.queryByRole('button', { name: `Change password of role ${name}` })).not.toBeInTheDocument();
    }
  });

  test('says what happens to the old password and sends the new one', async () => {
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await change());
    expect(dialog().getByText(/old password can no longer sign in/)).toHaveTextContent('Connections already open stay open');
    expect(dialog().getByLabelText('New password')).toHaveAttribute('type', 'password');
    expect(dialog().getByRole('button', { name: 'Change password' })).toBeDisabled();
    await userEvent.type(dialog().getByLabelText('New password'), 'n3w-words');
    await userEvent.click(dialog().getByRole('button', { name: 'Change password' }));
    expect(api.put).toHaveBeenCalledWith('/schema/p1/roles/team%20reads/password', { password: 'n3w-words' });
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  test('a cancelled change sends nothing and the next dialog starts empty', async () => {
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await change());
    await userEvent.type(dialog().getByLabelText('New password'), 'n3w-words');
    await userEvent.click(dialog().getByRole('button', { name: 'Cancel' }));
    expect(api.put).not.toHaveBeenCalled();
    await userEvent.click(await change());
    expect(dialog().getByLabelText('New password')).toHaveValue('');
  });

  test('a refusal stays in the dialog with its reason and never shows the password', async () => {
    vi.mocked(api.put).mockRejectedValue(refusal('role "team reads" is not one this project created'));
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await change());
    await userEvent.type(dialog().getByLabelText('New password'), 'n3w-words');
    await userEvent.click(dialog().getByRole('button', { name: 'Change password' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('is not one this project created');
    expect(document.body.textContent).not.toContain('n3w-words');
  });

  test.each([
    ['developer', /needs the Admin role/i],
    ['viewer', /You are a Viewer/],
  ])('a %s cannot use it, and the button says why', async (rung, reason) => {
    plane.role = rung;
    renderTab(<RolesView project={database()} />);
    const button = await change();
    await waitFor(() => expect(button).toHaveAttribute('title', expect.stringMatching(reason)));
    expect(button).toBeDisabled();
  });

  test('an admin can use it', async () => {
    plane.role = 'admin';
    renderTab(<RolesView project={database()} />);
    const button = await change();
    await settle();
    expect(button).toBeEnabled();
    expect(button).not.toHaveAttribute('title');
  });
});

describe('row-level security', () => {
  const TABLES = [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }, { name: 'v_orders', schema: 'public', type: 'VIEW' }];
  const POLICIES = [{ name: 'own_rows', table: 'orders', command: 'SELECT', roles: 'public', using: 'owner_id = 42', withCheck: null, permissive: true }];

  test('lists policies by table with their expressions, and enables RLS only on base tables', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/policies'] = POLICIES;
    renderTab(<PoliciesView project={database()} />);
    expect(await screen.findByText('owner_id = 42')).toBeInTheDocument();
    for (const name of ['Policy', 'Command', 'Roles', 'USING', 'WITH CHECK']) expect(screen.getByRole('columnheader', { name })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Enable RLS on orders' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Enable RLS on v_orders' })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Enable RLS on orders' }));
    expect(api.patch).not.toHaveBeenCalled();
    expect(dialog().getByText(/"orders"/)).toBeInTheDocument();
    expect(dialog().getByText(/no policy/i)).toHaveTextContent(/no rows/);
    await userEvent.click(dialog().getByRole('button', { name: 'Cancel' }));
    expect(api.patch).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole('button', { name: 'Enable RLS on orders' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Enable RLS' }));
    expect(api.patch).toHaveBeenCalledWith('/schema/p1/tables/orders', { rlsEnabled: true });
  });

  test('a refused enable is shown in the dialog', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/policies'] = POLICIES;
    vi.mocked(api.patch).mockRejectedValue(refusal('must be owner of table orders'));
    renderTab(<PoliciesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Enable RLS on orders' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Enable RLS' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('must be owner of table orders');
  });

  test('creates a policy', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/policies'] = [];
    renderTab(<PoliciesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'New policy' }));
    await userEvent.type(screen.getByLabelText('Policy name'), 'owners_read');
    await userEvent.selectOptions(screen.getByLabelText('Table'), 'orders');
    await userEvent.selectOptions(screen.getByLabelText('Command'), 'SELECT');
    await userEvent.type(screen.getByLabelText('USING expression'), 'owner_id = 42');
    await userEvent.click(screen.getByRole('button', { name: 'Create policy' }));
    expect(api.post).toHaveBeenCalledWith('/schema/p1/policies', { schema: 'public', permissive: true, name: 'owners_read', table: 'orders', command: 'SELECT', roles: 'public', using: 'owner_id = 42' });
  });

  test('drops the policy of the table it was listed under', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.routes['/schema/p1/policies'] = [...POLICIES, { ...POLICIES[0], table: 'users' }];
    renderTab(<PoliciesView project={database()} />);
    const users = await screen.findByRole('region', { name: 'Policies on users' });
    await userEvent.click(within(users).getByRole('button', { name: 'Drop policy own_rows' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Drop policy' }));
    expect(api.delete).toHaveBeenCalledWith('/schema/p1/policies/own_rows', { params: { table: 'users' } });
  });

  test('a failed policy load is an error, not "no policies"', async () => {
    plane.routes['/schema/p1/tables'] = TABLES;
    plane.failing.add('/schema/p1/policies');
    renderTab(<PoliciesView project={database()} />);
    expect(await screen.findByText('The policies could not be loaded')).toBeInTheDocument();
    expect(screen.queryByText('No policies yet')).not.toBeInTheDocument();
  });
});

describe('a failed drop does not leave its error under the next dialog', () => {
  test('roles', async () => {
    plane.routes['/schema/p1/roles'] = [
      { name: 'a_role', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1 },
      { name: 'b_role', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1 },
    ];
    vi.mocked(api.delete).mockRejectedValueOnce(refusal('a_role owns objects'));
    renderTab(<RolesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Drop role a_role' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Drop role' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('a_role owns objects');
    await userEvent.click(dialog().getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Drop role b_role' }));
    expect(dialog().queryByRole('alert')).not.toBeInTheDocument();
  });

  test('policies', async () => {
    plane.routes['/schema/p1/tables'] = [];
    plane.routes['/schema/p1/policies'] = [
      { name: 'p_a', table: 'orders', command: 'ALL', roles: 'public', using: null, withCheck: null, permissive: true },
      { name: 'p_b', table: 'orders', command: 'ALL', roles: 'public', using: null, withCheck: null, permissive: true },
    ];
    vi.mocked(api.delete).mockRejectedValueOnce(refusal('p_a is in use'));
    renderTab(<PoliciesView project={database()} />);
    await userEvent.click(await screen.findByRole('button', { name: 'Drop policy p_a' }));
    await userEvent.click(dialog().getByRole('button', { name: 'Drop policy' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('p_a is in use');
    await userEvent.click(dialog().getByRole('button', { name: 'Cancel' }));
    await userEvent.click(screen.getByRole('button', { name: 'Drop policy p_b' }));
    expect(dialog().queryByRole('alert')).not.toBeInTheDocument();
  });
});

describe('mongo users', () => {
  const docDb = database({ documentDb: true });
  const USERS = { users: [{ username: 'reporting', role: 'read', createdAt: '2026-12-01T10:00:00Z' }], limit: 10 };

  function open() {
    plane.routes['/provision/p1/documentdb/users'] = USERS;
    plane.routes['/projects/p1/db-endpoint'] = { projectId: 'p1', publicEnabled: false };
    return renderTab(<MongoUsersView project={docDb} />);
  }

  test.each([
    ['a certificate offered', 'PEM', true],
    ['none offered', '', false],
  ])('%s: the new user\'s string carries the encoded password and names the file only when there is one (EXC-1387)', async (_name, caCertificate, named) => {
    vi.mocked(api.post).mockResolvedValue({ data: { username: 'etl', role: 'read', password: 'a/#?@:% b' } } as never);
    open();
    plane.routes['/projects/p1/db-endpoint'] = { projectId: 'p1', publicEnabled: true, available: true, host: 'h.example.test', mongo: { available: true, port: 30101 }, caCertificate };
    await userEvent.type(await screen.findByLabelText('User name'), 'etl');
    await userEvent.click(screen.getByRole('button', { name: 'Create user' }));
    const secret = await screen.findByTestId('new-mongo-user');
    await waitFor(() => expect(secret).toHaveTextContent('mongodb://etl:a%2F%23%3F%40%3A%25%20b@h.example.test:30101/'));
    expect(secret.textContent?.includes('&tlsCAFile=p1-ca.crt')).toBe(named);
    expect(secret).not.toHaveTextContent('.mjs');
    expect(within(secret).queryByTestId('conn-ca-download') !== null).toBe(named);
  });

  test('says when the project is not DocumentDB', async () => {
    renderTab(<MongoUsersView project={database()} />);
    expect(await screen.findByText('Mongo users are available for projects created with DocumentDB.')).toBeInTheDocument();
  });

  test('lists users with their role and the limit', async () => {
    open();
    expect(await screen.findByTestId('mongo-user-reporting')).toHaveTextContent('Read-only');
    expect(screen.getByText('1 of 10 users')).toBeInTheDocument();
  });

  test('rejects a bad name before sending anything', async () => {
    open();
    await userEvent.type(await screen.findByLabelText('User name'), 'Bad Name');
    await userEvent.click(screen.getByRole('button', { name: 'Create user' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('3-63 lowercase letters');
    expect(api.post).not.toHaveBeenCalled();
  });

  test('the new password is held until saved: nothing but the button clears it', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { username: 'etl', role: 'readWrite', password: 'S3cret/pw' } } as never);
    open();
    await userEvent.type(await screen.findByLabelText('User name'), 'etl');
    await userEvent.selectOptions(screen.getByLabelText('Role'), 'readWrite');
    await userEvent.click(screen.getByRole('button', { name: 'Create user' }));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/documentdb/users', { username: 'etl', role: 'readWrite' });
    expect(await screen.findByText('S3cret/pw')).toBeInTheDocument();
    expect(useHeldSecret.getState().holders.length).toBeGreaterThan(0);
    await userEvent.keyboard('{Escape}');
    expect(screen.getByText('S3cret/pw')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'I have saved it' }));
    expect(screen.queryByText('S3cret/pw')).not.toBeInTheDocument();
    await waitFor(() => expect(useHeldSecret.getState().holders).toHaveLength(0));
  });

  test('the secret is held from the click, while the create request is still out', async () => {
    let finish: (v: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { finish = resolve; }) as never);
    open();
    await userEvent.type(await screen.findByLabelText('User name'), 'etl');
    await userEvent.click(screen.getByRole('button', { name: 'Create user' }));
    await waitFor(() => expect(useHeldSecret.getState().holders.length).toBeGreaterThan(0));
    finish({ data: { username: 'etl', role: 'read', password: 'pw1' } });
    expect(await screen.findByText('pw1')).toBeInTheDocument();
  });

  test('rotate and delete wait while a password is on screen, and come back after "I have saved it"', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { username: 'etl', role: 'read', password: 'pw-shown' } } as never);
    open();
    await userEvent.type(await screen.findByLabelText('User name'), 'etl');
    await userEvent.click(screen.getByRole('button', { name: 'Create user' }));
    await screen.findByText('pw-shown');
    expect(screen.getByRole('button', { name: 'Rotate password for reporting' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Delete reporting' })).toBeDisabled();
    await userEvent.click(screen.getByRole('button', { name: 'I have saved it' }));
    expect(screen.getByRole('button', { name: 'Rotate password for reporting' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Delete reporting' })).toBeEnabled();
  });

  test('rotating asks first, then shows the new password once', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { username: 'reporting', role: 'read', password: 'rotated-pw' } } as never);
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Rotate password for reporting' }));
    expect(api.post).not.toHaveBeenCalled();
    await userEvent.click(dialog().getByRole('button', { name: 'Rotate password' }));
    expect(api.post).toHaveBeenCalledWith('/provision/p1/documentdb/users/reporting/rotate');
    expect(await screen.findByText('rotated-pw')).toBeInTheDocument();
  });

  test('deleting asks first and a refusal is shown', async () => {
    vi.mocked(api.delete).mockRejectedValue(refusal('the user is in use'));
    open();
    await userEvent.click(await screen.findByRole('button', { name: 'Delete reporting' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(dialog().getByRole('button', { name: 'Delete user' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('the user is in use');
    await settle();
    expect(screen.getByTestId('mongo-user-reporting')).toBeInTheDocument();
  });
});
