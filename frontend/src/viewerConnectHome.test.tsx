import { describe, test, expect, vi, beforeEach } from 'vitest';
import type { ReactElement } from 'react';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from './api/client';
import { useAuthStore } from './stores/auth-store';
import { roleAnswers } from './test/projectRole';
import { mountWith, project as homeProject } from './test/homeFixtures';
import { DbConnectTab } from './components/services/v2/DbConnectTab';
import { HomePage } from './pages/home/HomePage';
import type { DatabaseInstance } from './types';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const project = { projectId: 'p1', orgId: 'o1', projectName: 'shop', status: 'ACTIVE', tier: 'FREE', databaseType: 'POSTGRESQL', postgresVersion: '17' } as unknown as DatabaseInstance;

function answer(url: string): unknown {
  if (/^\/provision\/p1$/.test(url)) return project;
  if (/\/config$/.test(url)) return { deploymentMode: 'cloud', apiUrl: 'https://api.example.test', features: { sshbastion: true } };
  if (/sdk-keys/.test(url)) return { keys: [] };
  if (/\/ssh-tunnel/.test(url)) return { enabled: false, ignoreAllowList: false };
  if (/\/allowed-sources$/.test(url)) return { access: 'listed', sources: [], canChange: true, singleHost: false, publicEnabled: false };
  return [];
}

const settle = () => new Promise((resolve) => setTimeout(resolve, 200));
const asked = () => vi.mocked(api.get).mock.calls.map(([url]) => String(url));

function show(role: string, node: ReactElement) {
  vi.mocked(api.get).mockImplementation(roleAnswers(role, answer) as never);
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1']}>
        <Routes><Route path="/project/:projectId" element={node} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
  useAuthStore.getState().setAuth({ id: 'u1', username: 'dev', email: 'd@x.test', role: 'user' });
});

describe('the database Connect tab', () => {
  test('offers a Viewer no way to create a key or a database user, and asks nothing it would be refused', async () => {
    show('viewer', <DbConnectTab project={project} />);
    expect(await screen.findByText('None yet')).toBeInTheDocument();
    await settle();
    expect(screen.queryByRole('link', { name: 'Create a publishable key' })).toBeNull();
    expect(screen.queryByRole('link', { name: 'Add a database user' })).toBeNull();
    expect(screen.getByText(/Creating a publishable key needs the Developer role/)).toBeInTheDocument();
    expect(asked().filter((url) => url.includes('ssh-tunnel'))).toEqual([]);
  });

  test('a Developer has both, and the SSH tunnel is read', async () => {
    show('developer', <DbConnectTab project={project} />);
    expect(await screen.findByRole('link', { name: 'Create a publishable key' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Add a database user' })).toBeInTheDocument();
    await settle();
    expect(asked().some((url) => url.includes('ssh-tunnel'))).toBe(true);
  });
});

describe('Home', () => {
  const open = (role: string) => mountWith({ projects: [homeProject('p1')], orgRole: role }, <HomePage />);

  test('does not ask a Viewer who may reach each database, and claims no number', async () => {
    open('viewer');
    expect(await screen.findByText('Keys expiring in 60 days')).toBeInTheDocument();
    await settle();
    expect(asked().filter((url) => url.includes('allowed-sources'))).toEqual([]);
    expect(screen.queryByText('Databases open to the internet')).toBeNull();
  });

  test('asks for a Developer', async () => {
    open('developer');
    expect(await screen.findByText('Databases open to the internet')).toBeInTheDocument();
    await settle();
    expect(asked().some((url) => url.includes('allowed-sources'))).toBe(true);
  });
});
