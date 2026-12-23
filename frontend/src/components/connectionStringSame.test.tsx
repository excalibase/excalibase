import { readdirSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import type { ReactElement } from 'react';
import { api } from '../api/client';
import { CredentialsViewer } from './CredentialsViewer';
import { ConnectionStrings } from './ConnectionStrings';
import { PsqlLine } from './services/v2/connect/PsqlLine';
import { NOT_REACHABLE, postgresUri } from './ConnectionParts';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));
vi.mock('../hooks/useProjectRole', async (original) => ({ ...(await original() as object), useProjectRole: () => ({ canAdmin: true, canDevelop: true, role: 'admin', isLoading: false, failed: false }) }));

const CREDENTIALS = { projectId: 'p-1', host: 'internal', port: 5432, databaseName: 'appdb', username: 'app', sslMode: 'require', connectionUrl: 'x' };
const ENDPOINT = {
  projectId: 'p-1', publicEnabled: true, available: true, host: 'p-1.db.example.test', port: 26257, requireTls: true,
  database: 'appdb', username: 'app', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: 'PEM',
};
const EXPECTED = 'postgresql://app:<password>@p-1.db.example.test:26257/appdb?sslmode=verify-full';

function show(node: ReactElement) {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>{node}</MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('the connection string where TLS is required', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === '/provision/p-1/credentials') return { data: CREDENTIALS } as never;
      if (url === '/projects/p-1/db-endpoint') return { data: ENDPOINT } as never;
      return { data: [] } as never;
    });
  });

  test.each([
    ['Credentials', <CredentialsViewer key="CredentialsViewer" projectId="p-1" />],
    ['Connect', <ConnectionStrings key="ConnectionStrings" projectId="p-1" documentDb={false} endpoint={ENDPOINT as never} />],
  ])('%s checks the certificate and offers it', async (_name, node) => {
    show(node);
    expect(await screen.findByText(EXPECTED)).toBeInTheDocument();
    expect(screen.getByTestId('conn-ca-download')).toHaveAttribute('download', 'p-1-ca.crt');
  });
});

// The kind of fault: a screen that picks its own sslmode. Only ConnectionParts decides it.
test('no screen writes its own sslmode into a connection string', () => {
  const src = resolve(process.cwd(), 'src');
  const own = readdirSync(src, { recursive: true, encoding: 'utf8' })
    .filter((file) => /\.tsx?$/.test(file) && !/\.test\./.test(file) && !file.endsWith('ConnectionParts.tsx'))
    .filter((file) => /sslmode=\$\{/.test(readFileSync(resolve(src, file), 'utf8')));
  expect(own).toEqual([]);
});

describe('what stands next to the string', () => {
  const serve = (endpoint: () => Promise<unknown>) => vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/provision/p-1/credentials') return { data: CREDENTIALS } as never;
    if (url === '/projects/p-1/db-endpoint') return await endpoint() as never;
    return { data: [] } as never;
  });

  // A hosted database always serves TLS: with Require TLS off the string still asks for it.
  test.each([
    ['Credentials', <CredentialsViewer key="CredentialsViewer" projectId="p-1" />],
    ['Connect', <ConnectionStrings key="ConnectionStrings" projectId="p-1" documentDb={false} endpoint={{ ...ENDPOINT, requireTls: false } as never} />],
  ])('%s asks for TLS where it is not required, and says nothing about a certificate', async (_name, node) => {
    serve(async () => ({ data: { ...ENDPOINT, requireTls: false } }));
    show(node);
    expect(await screen.findByText(EXPECTED.replace('verify-full', 'require'))).toBeInTheDocument();
    expect(screen.queryByTestId('conn-ca-howto')).not.toBeInTheDocument();
  });

  test.each([
    ['Credentials', <CredentialsViewer key="CredentialsViewer" projectId="p-1" />],
    ['Connect', <ConnectionStrings key="ConnectionStrings" projectId="p-1" documentDb={false} endpoint={ENDPOINT as never} />],
    ['psql', <PsqlLine key="PsqlLine" endpoint={ENDPOINT as never} />],
  ])('%s says what to do with the certificate', async (_name, node) => {
    serve(async () => ({ data: ENDPOINT }));
    show(node);
    expect(await screen.findByTestId('conn-ca-howto')).toHaveTextContent('sslrootcert=p-1-ca.crt');
  });

  test('shows no string and nothing about reachability while the address is being read', async () => {
    serve(() => new Promise(() => {}));
    show(<CredentialsViewer projectId="p-1" />);
    expect(await screen.findByText('Reading the connection address…')).toBeInTheDocument();
    expect(screen.queryByText(/postgresql:/)).not.toBeInTheDocument();
    expect(screen.queryByText(NOT_REACHABLE)).not.toBeInTheDocument();
  });

  test('says so when the address cannot be read', async () => {
    serve(() => Promise.reject(new Error('500')));
    show(<CredentialsViewer projectId="p-1" />);
    expect(await screen.findByText(/could not read the connection address/i)).toBeInTheDocument();
    expect(screen.queryByText(/postgresql:/)).not.toBeInTheDocument();
    expect(screen.queryByText(NOT_REACHABLE)).not.toBeInTheDocument();
  });
});

// The table the MCP server is tested against too: a coding tool and Studio give one string.
test.each(JSON.parse(readFileSync(resolve(process.cwd(), '../server-go/internal/mcpserver/testdata/sslmode_cases.json'), 'utf8')) as
  { singleHost: boolean; requireTls: boolean; sslmode: string }[])('writes sslmode=$sslmode for a coding tool and Studio alike', ({ singleHost, requireTls, sslmode }) => {
  const uri = postgresUri('app', { host: 'db.example.test', port: 5432 }, 'app', { ...ENDPOINT, singleHost, requireTls } as never);
  expect(uri).toBe(`postgresql://app:<password>@db.example.test:5432/app?sslmode=${sslmode}`);
});
