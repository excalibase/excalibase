import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ConnectionStrings } from './ConnectionStrings';
import { PASSWORD_IN_ADDRESS } from './ConnectionParts';
import { api } from '../api/client';
import type { ProjectEndpoint } from '../api/projectEndpoint';

vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));
vi.mock('../hooks/useProjectRole', () => ({ useProjectRole: () => ({ canAdmin: false, canDevelop: false, role: null, isLoading: false }) }));
// Whether the project hosts apps is its own tested hook; here it is a switch.
vi.mock('../hooks/useHostsApps', () => ({ useHostsApps: () => hostedApps.length > 0 }));

const CREDENTIALS = {
  projectId: 'p-1',
  port: 5432,
  databaseName: 'appdb',
  username: 'app',
  sslMode: 'require',
  connectionUrl:
    'postgresql://app:<password>@<host>:<port>/appdb?sslmode=require',
};

// A project whose public port is open and answering, as GET
// /api/projects/{projectId}/db-endpoint reports it.
const PUBLIC_ENDPOINT: ProjectEndpoint = {
  projectId: 'p-1',
  publicEnabled: true,
  available: true,
  host: 'p-1.db.excalibase.io',
  port: 26257,
  requireTls: true,
  database: 'appdb',
  username: 'app',
  connectionStrings: {
    requireTls: 'postgresql://app@p-1.db.excalibase.io:26257/appdb?sslmode=verify-full',
    allowPlaintext: 'postgresql://app@p-1.db.excalibase.io:26257/appdb?sslmode=prefer',
  },
  caCertificate: '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n',
};

// The same project once its Mongo gateway is up and has created its user.
const WITH_MONGO: ProjectEndpoint = {
  ...PUBLIC_ENDPOINT,
  mongo: { available: true, port: 27018 },
};

// A project that hosts an app is told its apps get DATABASE_URL.
const APPS = [{ id: 'a1', name: 'web' }];
let hostedApps: unknown[] = APPS;

function mockCredentials(data: object) {
  vi.mocked(api.get).mockImplementation(async () => ({ data }) as never);
}

function renderStrings(props: { documentDb?: boolean; endpoint?: ProjectEndpoint } = {}) {
  mockCredentials(CREDENTIALS);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <ConnectionStrings projectId="p-1" documentDb={props.documentDb ?? false} endpoint={props.endpoint} />
    </QueryClientProvider>
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  hostedApps = APPS;
});

// userEvent.setup() installs its own clipboard stub, so the recorder has to go
// in after it or the writes land somewhere nothing reads.
function recordClipboard(): string[] {
  const written: string[] = [];
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText: (text: string) => { written.push(text); return Promise.resolve(); } },
  });
  return written;
}

describe('ConnectionStrings — one credential', () => {
  test('shows a single username and no password, whatever protocols the project answers', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    await screen.findByTestId('conn-username');
    expect(screen.getAllByTestId('conn-username')).toHaveLength(1);
    expect(screen.queryByTestId('conn-password')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-username')).toHaveTextContent('app');
  });

  test('every string carries the <password> placeholder, never a password', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    await screen.findByTestId('conn-postgres-public');
    expect(screen.getByTestId('conn-postgres-public')).toHaveTextContent('postgresql://app:<password>@');
    expect(screen.getByTestId('conn-mongo-public')).toHaveTextContent('mongodb://app:<password>@');
    expect(screen.queryByTestId('conn-reveal-password')).not.toBeInTheDocument();
  });

  test('copies the string with the <password> placeholder', async () => {
    const user = userEvent.setup();
    renderStrings({ endpoint: PUBLIC_ENDPOINT });
    await screen.findByTestId('conn-postgres-public');
    const written = recordClipboard();

    await user.click(screen.getByTestId('conn-copy-postgres-public'));
    expect(written).toEqual([
      'postgresql://app:<password>@p-1.db.excalibase.io:26257/appdb?sslmode=verify-full',
    ]);
  });
});

describe('ConnectionStrings — apps versus public', () => {
  test('a project with no apps and no public port is not reachable and shows no internal host', async () => {
    hostedApps = [];
    renderStrings({
      endpoint: { ...PUBLIC_ENDPOINT, publicEnabled: false, available: false, port: 0, caCertificate: '' },
    });
    expect(await screen.findByTestId('conn-postgres-public-absent')).toHaveTextContent(/not reachable from the internet/i);
    expect(screen.queryByTestId('apps-database-url-note')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conn-postgres-public')).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain('svc.cluster.local');
  });

  test('a project that hosts apps gets a note instead of an address', async () => {
    renderStrings({
      endpoint: { ...PUBLIC_ENDPOINT, publicEnabled: false, available: false, port: 0, caCertificate: '' },
    });
    expect(await screen.findByTestId('apps-database-url-note')).toHaveTextContent(
      'Apps you host on Excalibase get DATABASE_URL injected automatically. There is nothing to copy.',
    );
    expect(screen.queryByTestId('conn-postgres-internal')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conn-postgres-public')).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain('svc.cluster.local');
  });

  test('shows the note beside the public string', async () => {
    renderStrings({ endpoint: PUBLIC_ENDPOINT });
    await screen.findByTestId('conn-postgres-public');
    expect(screen.getByTestId('apps-database-url-note')).toBeInTheDocument();
    expect(screen.getByTestId('conn-postgres-public')).toHaveTextContent('@p-1.db.excalibase.io:26257/appdb');
    expect(screen.queryByTestId('conn-postgres-internal')).not.toBeInTheDocument();
  });

  test('never prints a cluster address when no endpoint has been read', async () => {
    renderStrings();
    await screen.findByTestId('apps-database-url-note');
    expect(screen.queryByTestId('conn-postgres-internal')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conn-postgres-public')).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain('<host>');
  });
});

describe('ConnectionStrings — DocumentDB', () => {
  test('offers nothing Mongo-shaped for a project without DocumentDB', async () => {
    renderStrings({ documentDb: false, endpoint: WITH_MONGO });
    await screen.findByTestId('conn-postgres-public');
    expect(screen.queryByTestId('conn-mongo-section')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conn-mongo-unavailable')).not.toBeInTheDocument();
  });

  test('renders one username with a Postgres and a Mongo string beside it', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    await screen.findByTestId('conn-mongo-public');
    expect(screen.getByTestId('conn-postgres-public')).toHaveTextContent('postgresql://app:');
    expect(screen.getByTestId('conn-mongo-public')).toHaveTextContent('mongodb://app:');
  });

  test('spells TLS the way a Mongo driver reads it', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    const uri = await screen.findByTestId('conn-mongo-public');
    expect(uri).toHaveTextContent('tls=true');
    expect(uri).not.toHaveTextContent('sslmode');
  });

  // EXC-530: Require TLS off opens plaintext for Postgres only; the gateway
  // takes TLS alone, so the Mongo string never offers plaintext.
  test('asks for TLS on Mongo even when Postgres allows plaintext', async () => {
    renderStrings({ documentDb: true, endpoint: { ...WITH_MONGO, requireTls: false } });
    const uri = await screen.findByTestId('conn-mongo-public');
    expect(uri).toHaveTextContent('tls=true');
    expect(uri).not.toHaveTextContent('tls=false');
    expect(screen.getByTestId('conn-postgres-public')).toHaveTextContent('sslmode=require');
  });

  test('authenticates the way the gateway was proven to accept', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    const uri = await screen.findByTestId('conn-mongo-public');
    expect(uri).toHaveTextContent('@p-1.db.excalibase.io:27018/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false');
    expect(uri).not.toHaveTextContent('authSource');
  });

  // The gateway is one server, not a replica set: without directConnection a
  // driver follows the member address the gateway reports and cannot reach it.
  test('connects directly to the one gateway', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    expect(await screen.findByTestId('conn-mongo-public')).toHaveTextContent('directConnection=true');
    expect(screen.queryByTestId('conn-mongo-internal')).not.toBeInTheDocument();
  });

  test('a Mongo project with no public port and hosted apps gets the note, no address', async () => {
    renderStrings({
      documentDb: true,
      endpoint: { ...PUBLIC_ENDPOINT, publicEnabled: false, available: false, port: 0 },
    });
    const section = await screen.findByTestId('conn-mongo-section');
    expect(section.querySelector('[data-testid="apps-database-url-note"]')).not.toBeNull();
    expect(screen.queryByTestId('conn-mongo-internal')).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain('svc.cluster.local');
  });

  test('says the Mongo endpoint is not answering yet while Postgres already is', async () => {
    renderStrings({
      documentDb: true,
      endpoint: {
        ...PUBLIC_ENDPOINT,
        mongo: { available: false, port: 27018 },
      },
    });
    await screen.findByTestId('conn-mongo-section');
    expect(screen.getByTestId('conn-postgres-public')).toBeInTheDocument();
    expect(screen.queryByTestId('conn-mongo-public')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-mongo-unavailable')).toHaveTextContent(/not answering yet/i);
  });

  test('says so rather than inventing a Mongo endpoint the API has not reported', async () => {
    renderStrings({ documentDb: true, endpoint: PUBLIC_ENDPOINT });
    await screen.findByTestId('conn-mongo-section');
    expect(screen.queryByTestId('conn-mongo-public')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-mongo-unavailable')).toBeInTheDocument();
  });
});

describe('ConnectionStrings — certificate authority', () => {
  test('offers the CA beside both the Postgres and the Mongo string', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    const links = await screen.findAllByTestId('conn-ca-download');
    expect(links).toHaveLength(2);
    expect(links[0]).toHaveAttribute('download', 'p-1-ca.crt');
  });

  test('offers no CA for a project with no public port', async () => {
    renderStrings({
      documentDb: true,
      endpoint: { ...WITH_MONGO, publicEnabled: false, available: false, port: 0, mongo: { available: false } },
    });
    await screen.findByTestId('conn-mongo-section');
    expect(screen.queryByTestId('conn-postgres-public')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conn-ca-download')).not.toBeInTheDocument();
  });

  test('offers no download while the endpoint publishes no CA', async () => {
    renderStrings();
    await screen.findByTestId('apps-database-url-note');
    expect(screen.queryByTestId('conn-ca-download')).not.toBeInTheDocument();
  });
});

// EXC-576: a single host publishes its ports on its own 127.0.0.1. Postgres
// there serves no TLS; the Mongo gateway does, with a CA of its own.
const SINGLE_HOST: ProjectEndpoint = {
  projectId: 'p-1',
  singleHost: true,
  publicOffered: true,
  publicEnabled: true,
  available: true,
  host: '127.0.0.1',
  port: 32801,
  requireTls: false,
  database: 'appdb',
  username: 'postgres',
  connectionStrings: { requireTls: '', allowPlaintext: 'postgresql://postgres@127.0.0.1:32801/appdb?sslmode=disable' },
  caCertificate: '-----BEGIN CERTIFICATE-----\nGW\n-----END CERTIFICATE-----\n',
  mongo: { available: true, port: 32802 },
};

describe('ConnectionStrings — single host', () => {
  test('gives the host loopback strings and says how to reach them from elsewhere', async () => {
    renderStrings({ documentDb: true, endpoint: SINGLE_HOST });
    expect(await screen.findByTestId('conn-postgres-public')).toHaveTextContent('@127.0.0.1:32801/appdb?sslmode=disable');
    expect(screen.getByTestId('conn-postgres-public-label')).toHaveTextContent('On the host');
    expect(screen.queryByTestId('conn-postgres-internal')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-mongo-public')).toHaveTextContent('@127.0.0.1:32802/?tls=true');
    expect(screen.getAllByTestId('conn-ssh-tunnel')[0]).toHaveTextContent('ssh -N -L 32801:127.0.0.1:32801');
  });

  test('offers the gateway CA beside the Mongo string only, since Postgres there has no TLS', async () => {
    renderStrings({ documentDb: true, endpoint: SINGLE_HOST });
    const postgres = await screen.findByTestId('conn-postgres-section');
    expect(postgres.querySelector('[data-testid="conn-ca-download"]')).toBeNull();
    const mongo = screen.getByTestId('conn-mongo-section');
    expect(mongo.querySelector('[data-testid="conn-ca-download"]')).not.toBeNull();
  });
});

// EXC-592: MySQL on a single host is published on 127.0.0.1 too, TLS required.
const MYSQL_CA = '-----BEGIN CERTIFICATE-----\nMYSQLCA\n-----END CERTIFICATE-----\n';

describe('ConnectionStrings — single-host MySQL', () => {
  test('gives the loopback string with TLS and says how to tunnel to it', async () => {
    mockCredentials({ ...CREDENTIALS, engine: 'mysql', host: 'excalibase-p-1-mysql', port: 3306, username: 'admin', databaseName: 'shop' });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ConnectionStrings
          projectId="p-1"
          documentDb={false}
          endpoint={{
            ...SINGLE_HOST, port: 33061, requireTls: true, username: 'admin', database: 'shop',
            caCertificate: MYSQL_CA, mongo: undefined,
          }}
        />
      </QueryClientProvider>
    );
    expect(await screen.findByTestId('conn-mysql-public')).toHaveTextContent(
      '@127.0.0.1:33061/shop?ssl-mode=VERIFY_IDENTITY&ssl-ca=p-1-ca.crt',
    );
    expect(screen.queryByTestId('conn-mysql-internal')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-ssh-tunnel')).toHaveTextContent('ssh -N -L 33061:127.0.0.1:33061');
    // EXC-589: unlike a single host's Postgres, its MySQL serves TLS, so the CA is offered.
    const download = screen.getByTestId('conn-mysql-section').querySelector('[data-testid="conn-ca-download"]');
    expect(download).toHaveAttribute('download', 'p-1-ca.crt');
    expect(download).toHaveAttribute('href', `data:application/x-pem-file;base64,${btoa(MYSQL_CA)}`);
  });
});

// ADR 0041 decision 9: a MySQL project shows how its drivers connect, TLS on.
describe('ConnectionStrings — MySQL driver examples', () => {
  test('gives a Node (mysql2) and a Connector/J example on the public address', async () => {
    mockCredentials({ ...CREDENTIALS, engine: 'mysql', port: 3306, username: 'admin', databaseName: 'shop' });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ConnectionStrings projectId="p-1" documentDb={false} endpoint={{ ...SINGLE_HOST, host: 'p-1.db.excalibase.io', port: 33061, requireTls: true, username: 'admin', database: 'shop', mongo: undefined }} />
      </QueryClientProvider>
    );
    expect(await screen.findByTestId('conn-mysql-public')).toHaveTextContent(
      'mysql://admin:<password>@p-1.db.excalibase.io:33061/shop?ssl-mode=VERIFY_IDENTITY&ssl-ca=p-1-ca.crt',
    );
    const node = screen.getByTestId('conn-mysql-node');
    expect(node).toHaveTextContent("import mysql from 'mysql2/promise'");
    expect(node).toHaveTextContent("host: 'p-1.db.excalibase.io'");
    expect(node).toHaveTextContent("user: 'admin'");
    expect(node).toHaveTextContent("database: 'shop'");
    expect(node).toHaveTextContent('password: process.env.MYSQL_PASSWORD');
    expect(node).toHaveTextContent("import { readFileSync } from 'node:fs'");
    expect(node).toHaveTextContent("ssl: { ca: readFileSync('p-1-ca.crt') }");
    expect(node).not.toHaveTextContent('rejectUnauthorized');
    expect(node).not.toHaveTextContent('s3cret');
    const java = screen.getByTestId('conn-mysql-connectorj');
    expect(java).toHaveTextContent('"jdbc:mysql://p-1.db.excalibase.io:33061/shop?sslMode=VERIFY_IDENTITY"');
    expect(java).toHaveTextContent('DriverManager.getConnection(url, "admin", System.getenv("MYSQL_PASSWORD"))');
    expect(screen.getByTestId('conn-mysql-connectorj-truststore')).toHaveTextContent(
      'keytool -importcert -alias excalibase-ca -file p-1-ca.crt -keystore p-1-ca.p12 -storetype PKCS12',
    );
    expect(screen.getByTestId('conn-mysql-connectorj-truststore')).toHaveTextContent(
      'trustCertificateKeyStoreUrl=file:p-1-ca.p12&trustCertificateKeyStoreType=PKCS12&trustCertificateKeyStorePassword',
    );
    const note = screen.getByTestId('conn-mysql-tls-note');
    expect(note).toHaveTextContent(/verified against the project's certificate authority/);
    expect(note).not.toHaveTextContent(/not verified/);
  });

  test('a MySQL project with no public port shows the note and placeholders, never a cluster address', async () => {
    mockCredentials({ ...CREDENTIALS, engine: 'mysql', port: 3306, username: 'admin', databaseName: 'shop' });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ConnectionStrings projectId="p-1" documentDb={false} endpoint={{ ...SINGLE_HOST, port: 0, publicEnabled: false, available: false, requireTls: true, username: 'admin', database: 'shop', caCertificate: '', mongo: undefined }} />
      </QueryClientProvider>
    );
    expect(await screen.findByTestId('apps-database-url-note')).toBeInTheDocument();
    expect(screen.queryByTestId('conn-mysql-internal')).not.toBeInTheDocument();
    expect(screen.queryByTestId('conn-mysql-public')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-mysql-connectorj')).toHaveTextContent('"jdbc:mysql://<host>:<port>/shop?sslMode=VERIFY_IDENTITY"');
    expect(screen.queryByTestId('conn-ca-download')).not.toBeInTheDocument();
  });
});

// EXC-759: the strings carry a placeholder, so a username with reserved
// characters is still escaped and the string still parses.
describe('ConnectionStrings — reserved characters in the username', () => {
  const USERNAME = 'p@ss:w/rd';

  async function copied(testId: string, data: object, endpoint: ProjectEndpoint): Promise<URL> {
    mockCredentials({ ...CREDENTIALS, username: USERNAME, ...data });
    const user = userEvent.setup();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <ConnectionStrings projectId="p-1" documentDb={false} endpoint={endpoint} />
      </QueryClientProvider>
    );
    await screen.findByTestId(testId);
    const written = recordClipboard();
    await user.click(screen.getByTestId(`conn-copy-${testId.replace('conn-', '')}`));
    return new URL(written[0].replace('<password>', 'x'));
  }

  test('the Postgres string parses', async () => {
    const parsed = await copied('conn-postgres-public', {}, PUBLIC_ENDPOINT);
    expect(decodeURIComponent(parsed.username)).toBe(USERNAME);
    expect(parsed.host).toBe('p-1.db.excalibase.io:26257');
    expect(parsed.pathname).toBe('/appdb');
  });

  test('the MySQL string parses', async () => {
    const parsed = await copied(
      'conn-mysql-public',
      { engine: 'mysql', databaseName: 'shop' },
      { ...PUBLIC_ENDPOINT, mongo: undefined },
    );
    expect(decodeURIComponent(parsed.username)).toBe(USERNAME);
    expect(parsed.pathname).toBe('/shop');
  });
});

// EXC-675: an Admin also sees the SELECT-only login the read address names;
// no password of it is stored or shown (EXC-759).
describe('ConnectionStrings read-only login', () => {
  function renderWithReader(reader: Record<string, string>) {
    mockCredentials({ ...CREDENTIALS, ...reader });
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return render(
      <QueryClientProvider client={client}>
        <ConnectionStrings projectId="p-1" documentDb={false} />
      </QueryClientProvider>
    );
  }

  test('shows the reader username beside the owner and no reader password', async () => {
    renderWithReader({ readerUsername: 'excalibase_reader' });
    expect(await screen.findByTestId('conn-reader-username')).toHaveTextContent('excalibase_reader');
    expect(screen.queryByTestId('conn-reader-password')).not.toBeInTheDocument();
  });

  test('shows nothing for a project without one', async () => {
    renderWithReader({});
    await screen.findByTestId('conn-username');
    expect(screen.queryByTestId('conn-reader-username')).toBeNull();
  });
});

// EXC-1387: the MongoDB address was refused with a certificate error: the file was offered and not named.
describe('ConnectionStrings — the MongoDB lines name the certificate', () => {
  const lines = () => ['mongosh', 'Node.js', 'Python'].map((name) => screen.queryByTestId(`conn-mongo-line-${name}`));

  test.each([
    ['a published project', WITH_MONGO, 'p-1.db.excalibase.io:27018'],
    ['a single host', SINGLE_HOST, '127.0.0.1:32802'],
  ])('%s: the address and three lines name the file, and it is offered', async (_name, endpoint, where) => {
    const written = recordClipboard();
    renderStrings({ documentDb: true, endpoint });
    const address = await screen.findByTestId('conn-mongo-public');
    expect(address).toHaveTextContent(`@${where}/?tls=true`);
    expect(address).toHaveTextContent('&tlsCAFile=p-1-ca.crt');
    for (const line of lines()) expect(line).toHaveTextContent('tlsCAFile=p-1-ca.crt');
    const section = screen.getByTestId('conn-mongo-section');
    expect(section.querySelector('[data-testid="conn-ca-download"]')).toHaveAttribute('download', 'p-1-ca.crt');
    expect(section).toHaveTextContent('Save the certificate authority as p-1-ca.crt in the folder you connect from.');
    // a path with a backslash, an ampersand or a plus breaks the copied lines, so the page does not suggest one
    expect(section).not.toHaveTextContent('full path');
    expect(section).toHaveTextContent('.mjs');
    for (const name of ['mongosh', 'Node.js', 'Python']) await userEvent.click(screen.getByRole('button', { name: `Copy ${name} line` }));
    expect(written).toHaveLength(3);
    written.forEach((copied) => expect(copied).toContain(`@${where}/?tls=true`));
    expect(written[0]).toBe(`mongosh "${address.textContent}"`);
  });

  test('says once how a password with special characters is written, the sentence Postgres has', async () => {
    renderStrings({ documentDb: true, endpoint: WITH_MONGO });
    const section = await screen.findByTestId('conn-mongo-section');
    expect(section.textContent?.split(PASSWORD_IN_ADDRESS)).toHaveLength(2);
  });

  test('no certificate offered: no file is named and none to download, the lines stay', async () => {
    renderStrings({ documentDb: true, endpoint: { ...WITH_MONGO, caCertificate: '' } });
    const section = await screen.findByTestId('conn-mongo-section');
    expect(section).not.toHaveTextContent('tlsCAFile');
    expect(section).not.toHaveTextContent('certificate');
    expect(section).toHaveTextContent('Save this in a file ending in .mjs.');
    for (const line of lines()) expect(line).toBeInTheDocument();
  });

  test.each([
    ['a paused project', { ...WITH_MONGO, available: false, mongo: { available: false, port: 27018 } }],
    ['a closed public port', { ...WITH_MONGO, publicEnabled: false }],
  ])('%s: nothing to copy', async (_name, endpoint) => {
    hostedApps = [];
    renderStrings({ documentDb: true, endpoint });
    const section = await screen.findByTestId('conn-mongo-section');
    for (const line of lines()) expect(line).not.toBeInTheDocument();
    expect(section.querySelector('button')).toBeNull();
  });

  test.each([
    ['fails', () => Promise.reject(new Error('down')), 'Connection details could not be loaded.'],
    ['never answers', () => new Promise(() => {}), ''],
  ])('a credentials read that %s: no line to copy', async (_name, answer, said) => {
    vi.mocked(api.get).mockImplementation(answer as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { container } = render(
      <QueryClientProvider client={client}>
        <ConnectionStrings projectId="p-1" documentDb endpoint={WITH_MONGO} />
      </QueryClientProvider>,
    );
    if (said) expect(await screen.findByText(said)).toBeInTheDocument();
    else expect(container.querySelector('.animate-spin')).not.toBeNull();
    for (const line of lines()) expect(line).not.toBeInTheDocument();
  });

  test('a project without DocumentDB has none of them', async () => {
    renderStrings({ documentDb: false, endpoint: PUBLIC_ENDPOINT });
    await screen.findByTestId('conn-postgres-public');
    for (const line of lines()) expect(line).not.toBeInTheDocument();
    expect(screen.getByTestId('connection-strings')).not.toHaveTextContent('tlsCAFile');
  });
});
