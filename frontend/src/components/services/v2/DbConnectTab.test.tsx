import { beforeEach, describe, expect, test, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { DbConnectTab } from './DbConnectTab';
vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

import { database, plane, renderTab, resetPlane, settle } from './dbTabTestKit';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));

const endpoint = (extra: Record<string, unknown> = {}) => ({
  projectId: 'p1', publicOffered: true, publicEnabled: false, available: true, host: 'db.example.test', port: 5432, requireTls: true,
  database: 'shop', username: 'app_user', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', canChange: true, ...extra,
});

function setup(opts: { keys?: unknown[]; endpoint?: Record<string, unknown>; apiUrl?: string } = {}) {
  resetPlane();
  plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1', databaseType: 'POSTGRESQL', status: 'ACTIVE' };
  plane.routes['/projects/p1/sdk-keys/'] = { keys: opts.keys ?? [] };
  plane.routes['/projects/p1/db-endpoint'] = endpoint(opts.endpoint);
  plane.routes['/provision/p1/credentials'] = { username: 'app_user', databaseName: 'shop', sslMode: 'require' };
  plane.config = { apiUrl: opts.apiUrl ?? 'https://api.example.test' };
}

beforeEach(() => setup());

async function open() {
  renderTab(<DbConnectTab project={database()} />);
  await settle();
}

describe('Connect tab sections follow the canvas', () => {
  test('API card, connection details, apps, internet and password, in that order', async () => {
    await open();
    const headings = screen.getAllByRole('heading', { level: 3 }).map((h) => h.textContent);
    expect(headings).toEqual(['API: GraphQL and REST', 'Connection details', 'From your apps in this project', 'From the internet', 'Password']);
  });

  test('says where the connection details are that a migration tool cannot alter a Studio table (EXC-1334)', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'Connection details' });
    expect(card).toHaveTextContent('"must be owner"');
    expect(card).toHaveTextContent('change that table in Studio');
  });

  test('API card lists the GraphQL and REST addresses of this project, each with Copy', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'API: GraphQL and REST' });
    expect(within(card).getByText('https://api.example.test/p1/graphql')).toBeInTheDocument();
    expect(within(card).getByText('https://api.example.test/p1/api/v1')).toBeInTheDocument();
    expect(within(card).getAllByRole('button', { name: /^Copy/ }).length).toBeGreaterThanOrEqual(3);
  });

  test('no publishable key: a warning badge and a primary link to create one', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'API: GraphQL and REST' });
    expect(within(card).getByText('Setup needed: no publishable key')).toBeInTheDocument();
    expect(within(card).getByText('None yet')).toBeInTheDocument();
    expect(within(card).getByRole('link', { name: 'Create a publishable key' })).toHaveAttribute('href', '/project/p1/api-keys');
    expect(within(card).getByRole('link', { name: 'Follow the first-call checklist' })).toHaveAttribute('href', '/project/p1/onboarding');
  });

  test('a publishable key exists: no warning, no create button, the count is shown', async () => {
    setup({ keys: [{ id: 1, keyPrefix: 'abcd', keyType: 'publishable', name: 'web', createdAt: '2026-12-01T00:00:00Z' }] });
    await open();
    const card = screen.getByRole('region', { name: 'API: GraphQL and REST' });
    expect(within(card).queryByText('Setup needed: no publishable key')).not.toBeInTheDocument();
    expect(within(card).queryByRole('link', { name: 'Create a publishable key' })).not.toBeInTheDocument();
    expect(within(card).queryByRole('link', { name: 'Follow the first-call checklist' })).not.toBeInTheDocument();
    expect(within(card).getByText('1 key')).toBeInTheDocument();
  });

  test('a secret key alone is not a publishable key', async () => {
    setup({ keys: [{ id: 2, keyPrefix: 'zzzz', keyType: 'secret', name: 'srv', createdAt: '2026-12-01T00:00:00Z' }] });
    await open();
    expect(screen.getByText('Setup needed: no publishable key')).toBeInTheDocument();
  });

  test('the curl snippet sends JSON as JSON', async () => {
    await open();
    expect(screen.getByTestId('connect-code')).toHaveTextContent("-H 'Content-Type: application/json'");
  });

  test('without a reported API address there are no addresses and the card says why', async () => {
    plane.config = {};
    renderTab(<DbConnectTab project={database()} />);
    await settle();
    expect(screen.getByTestId('connect-unavailable')).toBeInTheDocument();
  });

  test('connection details show the real database name and username, with Copy', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'Connection details' });
    expect(within(card).getByText('shop')).toBeInTheDocument();
    expect(within(card).getByText('app_user')).toBeInTheDocument();
    expect(within(card).getAllByRole('button', { name: /^Copy/ }).length).toBeGreaterThanOrEqual(2);
  });

  test('port is not invented while the public port is off', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'Connection details' });
    expect(within(card).queryByText('5432')).not.toBeInTheDocument();
    expect(within(card).getByText(/appears once you open the public port/i)).toBeInTheDocument();
  });

  test('apps are told to add a variable that refers to the database', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'From your apps in this project' });
    expect(card).toHaveTextContent('DATABASE_URL');
    expect(within(card).queryByRole('button', { name: /^Copy/ })).not.toBeInTheDocument();
  });
});

describe('From the internet', () => {
  test('Open public port is a secondary button, never the primary one', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'From the internet' });
    const button = within(card).getByRole('button', { name: 'Open public port' });
    expect(button).not.toHaveClass('bg-accent-primary');
    expect(button).toHaveClass('btn');
  });

  test('while the port is off the psql line has a Copy that is disabled and says why', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'From the internet' });
    const copy = within(card).getByRole('button', { name: 'Copy psql command' });
    expect(copy).toBeDisabled();
    expect(copy).toHaveAttribute('title', 'Open the public port first');
  });

  test('once the port is open the psql command is the real one and Copy works', async () => {
    setup({ endpoint: { publicEnabled: true } });
    await open();
    const card = screen.getByRole('region', { name: 'From the internet' });
    expect(within(card).getByText(/psql "postgresql:\/\/app_user@db\.example\.test:5432\/shop\?sslmode=/)).toBeInTheDocument();
    expect(within(card).getByRole('button', { name: 'Copy psql command' })).toBeEnabled();
    expect(within(card).getByText('On')).toBeInTheDocument();
    await userEvent.click(within(card).getByRole('button', { name: 'Close public port' }));
  });
});

describe('From the internet on a MySQL project (EXC-1104)', () => {
  const mysqlProject = () => database({ databaseType: 'MYSQL' });
  const openMySQL = async (extra: Record<string, unknown>) => {
    setup({ endpoint: { port: 3306, ...extra } });
    renderTab(<DbConnectTab project={mysqlProject()} />);
    await settle();
    return screen.getByRole('region', { name: 'From the internet' });
  };

  test('MySQL project shows no psql line', async () => {
    const card = await openMySQL({ publicEnabled: true });
    expect(card).not.toHaveTextContent('psql');
    expect(within(card).queryByRole('button', { name: 'Copy psql command' })).not.toBeInTheDocument();
  });

  test('once the port is open it shows the mysql command that verifies the server', async () => {
    const card = await openMySQL({ publicEnabled: true });
    expect(within(card).getByText(
      'mysql --host=db.example.test --port=3306 --user=app_user --password --ssl-mode=VERIFY_IDENTITY --ssl-ca=p1-ca.crt shop',
    )).toBeInTheDocument();
    expect(within(card).getByRole('button', { name: 'Copy mysql command' })).toBeEnabled();
  });

  test('it says where the certificate file in the command comes from', async () => {
    const card = await openMySQL({ publicEnabled: true, caCertificate: 'PEM' });
    expect(card).toHaveTextContent('Download p1-ca.crt under Connection strings below.');
  });

  test('while the port is off the mysql line is a pattern with a Copy that says why it is off', async () => {
    const card = await openMySQL({});
    expect(within(card).getByText(/mysql --host=\[host\] --port=\[port\] --user=\[username\]/)).toBeInTheDocument();
    const copy = within(card).getByRole('button', { name: 'Copy mysql command' });
    expect(copy).toBeDisabled();
    expect(copy).toHaveAttribute('title', 'Open the public port first');
  });
});

describe('Password', () => {
  test('reset is offered, a database user is a link to the roles page, and the one-time rule is stated', async () => {
    await open();
    const card = screen.getByRole('region', { name: 'Password' });
    expect(within(card).getByText(/never show it again/i)).toBeInTheDocument();
    expect(within(card).getByRole('link', { name: 'Add a database user' })).toHaveAttribute('href', '/project/p1/database/roles');
    expect(within(card).getByRole('button', { name: /Reset password/ })).toBeInTheDocument();
  });
});

describe('Connect tab of a MySQL project (EXC-1215)', () => {
  test('has the API card, and names the table in GraphQL by its database', async () => {
    plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1', databaseType: 'MYSQL', status: 'ACTIVE' };
    plane.routes['/schema/p1/tables'] = [{ name: 'order_items', schema: 'app', type: 'BASE TABLE' }];
    plane.routes['/schema/p1/tables/order_items/columns'] = [{ name: 'id' }];
    renderTab(<DbConnectTab project={database({ databaseType: 'MYSQL', databaseName: 'app' })} />);
    await settle();
    const card = screen.getByRole('region', { name: 'API: GraphQL and REST' });
    expect(within(card).getByRole('link', { name: 'Create a publishable key' })).toHaveAttribute('href', '/project/p1/api-keys');
    // The columns are read after the table list, so the query is waited for.
    await waitFor(() => expect(within(card).getByTestId('connect-code')).toHaveTextContent('{ appOrderItems { id } }'), { timeout: 5000 });
    expect(within(card).getByTestId('graphql-name-hint')).toHaveTextContent('appOrderItems');
  });
});

describe('Connect tab of a DocumentDB project (EXC-1264)', () => {
  const openDocumentDb = async (extra: Record<string, unknown> = { publicEnabled: true, mongoPort: 30101, mongoAvailable: true }) => {
    setup({ endpoint: extra });
    renderTab(<DbConnectTab project={database({ documentDb: true })} />);
    await settle();
    return screen.getByRole('region', { name: 'Connect with MongoDB' });
  };

  test('the mongodb:// string is the first card and needs no opening', async () => {
    const card = await openDocumentDb();
    expect(screen.getAllByRole('heading', { level: 3 })[0]).toHaveTextContent('Connect with MongoDB');
    expect(card.closest('details')).toBeNull();
    expect(within(card).getByTestId('conn-mongo-public')).toHaveTextContent(
      'mongodb://app_user:<password>@db.example.test:30101/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false');
    expect(within(card).getByRole('button', { name: /^Copy Public/ })).toBeEnabled();
    expect(screen.getAllByTestId('conn-mongo-public')).toHaveLength(1);
  });

  test('with the public port off the string is shown as a pattern with no copy', async () => {
    const card = await openDocumentDb({});
    expect(card).toHaveTextContent('mongodb://app_user:<password>@[host]:[port]/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false');
    expect(card).toHaveTextContent('Turn on public access');
    expect(within(card).queryByRole('button', { name: /^Copy Public/ })).not.toBeInTheDocument();
  });

  test('the Postgres way stays below and is named as such', async () => {
    await openDocumentDb();
    const internet = screen.getByRole('region', { name: 'From the internet' });
    expect(internet).toHaveTextContent('PostgreSQL way');
    const details = screen.getByRole('region', { name: 'Connection details' });
    expect(within(details).getByText('PostgreSQL port')).toBeInTheDocument();
    expect(within(details).getByText('MongoDB port')).toBeInTheDocument();
    expect(screen.getByTestId('conn-postgres-section')).toHaveTextContent('PostgreSQL way');
  });

  test('a project without DocumentDB has no MongoDB card and no such names', async () => {
    setup({ endpoint: { publicEnabled: true } });
    await open();
    expect(screen.queryByRole('region', { name: 'Connect with MongoDB' })).not.toBeInTheDocument();
    expect(screen.queryByText(/PostgreSQL way|PostgreSQL port/)).not.toBeInTheDocument();
  });
});
