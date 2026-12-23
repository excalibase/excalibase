import { describe, test, expect, vi, beforeEach } from 'vitest';
import type { ReactElement } from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from './api/client';
import { useAuthStore } from './stores/auth-store';
import { roleAnswers } from './test/projectRole';
import { SettingsV2 } from './components/project/v2/settings/SettingsV2';
import { DbConnectTab } from './components/services/v2/DbConnectTab';
import { DbOverviewTab } from './components/services/v2/DbOverviewTab';
import { MigrationsView } from './components/services/v2/more/MigrationsView';
import type { DatabaseInstance } from './types';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// Cards any member reads, with their own tests; here they would only need long answers of their own.
vi.mock('./components/MajorUpgradeCard', () => ({ MajorUpgradeCard: () => null }));
vi.mock('./components/ClusterSettingsCard', () => ({ ClusterSettingsCard: () => null }));

const project = { projectId: 'p1', orgId: 'o1', projectName: 'shop', status: 'ACTIVE', tier: 'FREE', databaseType: 'POSTGRESQL', postgresVersion: '17' } as unknown as DatabaseInstance;

// What the control plane refuses below each rung (server-go/cmd/server/wire_router.go and wire_routes_project.go).
const DEVELOPER_READS = [/\/db-endpoint/, /\/db-read-address/, /\/cors/, /\/migrations/];
const ADMIN_READS = [/\/credentials/, /\/backup\/list/];

function answer(url: string): unknown {
  if (/^\/provision\/p1$/.test(url)) return project;
  if (/sdk-keys/.test(url)) return { keys: [] };
  if (/\/config$/.test(url)) return { deploymentMode: 'cloud', features: {} };
  if (/\/cors/.test(url)) return { allowedOrigins: ['https://app.example.test'], allowWildcard: false };
  if (/\/db-endpoint\/allowed-sources/.test(url)) return { access: 'any', sources: [], max: 10, canChange: false, callerAddress: '' };
  if (/\/db-endpoint/.test(url)) return { publicOffered: true, publicEnabled: false, available: false, database: 'shopdb', username: 'owner' };
  if (/\/db-read-address/.test(url)) return { replicas: 0, reason: 'one-copy', enabled: false, publicOffered: true, canChange: false };
  if (/\/credentials/.test(url)) return { username: 'owner', databaseName: 'shopdb', readerUsername: '' };
  if (/\/backup\/list/.test(url)) return { backups: [] };
  return [];
}

const asked = () => vi.mocked(api.get).mock.calls.map(([url]) => String(url));
const askedAny = (patterns: readonly RegExp[]) => asked().filter((url) => patterns.some((pattern) => pattern.test(url)));

function show(role: string, node: ReactElement) {
  vi.mocked(api.get).mockImplementation(roleAnswers(role, answer) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1']}>
        <Routes><Route path="/project/:projectId" element={node} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  useAuthStore.getState().setAuth({ id: 'u1', username: 'dev', email: 'd@x.test', role: 'user' });
});

describe.each([
  ['project settings', <SettingsV2 key="settings" />],
  ['the database Connect tab', <DbConnectTab key="connect" project={project} />],
])('%s', (_name, node) => {
  test('a Viewer asks for nothing their role cannot read, and is told the roles once', async () => {
    show('viewer', node);
    const notice = await screen.findByTestId('role-hidden');
    expect(notice).toHaveTextContent('You are a Viewer on this project.');
    expect(notice).toHaveTextContent('Connection details need the Admin role or above.');
    expect(notice).toHaveTextContent('The public port');
    expect(screen.getAllByTestId('role-hidden')).toHaveLength(1);
    expect(askedAny([...DEVELOPER_READS, ...ADMIN_READS])).toEqual([]);
    expect(screen.queryByTestId('public-port-card')).not.toBeInTheDocument();
    expect(screen.queryByTestId('read-address-card')).not.toBeInTheDocument();
    expect(screen.queryByTestId('cors-origins-card')).not.toBeInTheDocument();
    expect(screen.queryByText(/could not be (read|loaded)/i)).not.toBeInTheDocument();
  });

  test('a Developer gets the port and origins, and is told connection details need Admin', async () => {
    show('developer', node);
    await screen.findByTestId('public-port-state');
    if (screen.queryByTestId('cors-origins-card')) expect(await screen.findByRole('textbox', { name: 'Origin' })).toBeEnabled();
    expect(screen.getByTestId('role-hidden')).toHaveTextContent('You are a Developer on this project. Connection details need the Admin role or above.');
    expect(screen.getByTestId('role-hidden')).not.toHaveTextContent('public port');
    expect(askedAny(ADMIN_READS)).toEqual([]);
  });

  test('an Admin reads everything and sees no role notice', async () => {
    show('admin', node);
    await screen.findByTestId('public-port-state');
    await screen.findByTestId('connection-strings');
    expect(screen.queryByTestId('role-hidden')).not.toBeInTheDocument();
  });
});

describe('the database overview', () => {
  test('a Developer is not told there is no backup when the list is not theirs to read', async () => {
    show('developer', <DbOverviewTab project={project} />);
    expect(await screen.findByText('Admins only')).toBeInTheDocument();
    expect(screen.queryByText('None yet')).not.toBeInTheDocument();
    expect(askedAny([/\/backup\/list/])).toEqual([]);
  });

  test('an Admin reads the list', async () => {
    show('admin', <DbOverviewTab project={project} />);
    expect(await screen.findByText('None yet')).toBeInTheDocument();
  });
});

describe('migrations', () => {
  test('a Viewer is told the role needed and the history is not asked for', async () => {
    show('viewer', <MigrationsView project={project} />);
    expect(await screen.findByText('You are a Viewer on this project. Seeing migrations needs the Developer role or above.')).toBeInTheDocument();
    expect(askedAny([/\/migrations/])).toEqual([]);
    expect(screen.queryByRole('button', { name: /new migration/i })).not.toBeInTheDocument();
  });

  test('a Developer reads the history', async () => {
    show('developer', <MigrationsView project={project} />);
    await waitFor(() => expect(askedAny([/\/migrations/])).not.toEqual([]));
    expect(await screen.findByText('No migrations applied yet')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /new migration/i })).toBeEnabled();
  });
});
