import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectContainerPage } from './ProjectContainerPage';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

// EXC-943: the add-database form offers MySQL exactly where the server creates it (the mysql feature).
const container = { id: 'prj-1', orgId: 'o1', name: 'shop', status: 'ACTIVE', namespace: 'o1-prj-1', createdAt: '2026-12-01T00:00:00Z', services: [] };

function stub(mysql: boolean) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    const answers: Record<string, unknown> = {
      '/config': { deploymentMode: 'cloud', features: { projectcontainers: true, mysql } },
      '/projects': [container],
      '/orgs': [{ id: 'o1', name: 'Org', slug: 'o', ownerId: 'u9', tier: 'FREE', role: 'owner' }],
      '/postgres/catalog': { majors: [{ major: '17', available: true, documentDb: false }] },
      '/mysql/catalog': { defaultVersion: '8.4.10', versions: [{ version: '8.4.10' }, { version: '8.4.9' }] },
    };
    return url in answers ? Promise.resolve({ data: answers[url] } as never) : Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

async function open() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/projects/prj-1']}>
        <Routes><Route path="/projects/:projectId" element={<ProjectContainerPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  fireEvent.click(await screen.findByRole('button', { name: /add database/i }));
}

describe('add database form engines', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'u1', role: 'user' } } as never);
  });

  test('offers MySQL when the mysql feature is on and adds it on the chosen version', async () => {
    stub(true);
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'db-2', status: 'PROVISIONING' } } as never);
    await open();
    fireEvent.click(await screen.findByTestId('add-engine-MYSQL'));
    expect(await screen.findByTestId('mysql-version-8.4.10')).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(screen.getByTestId('add-database-submit'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/prj-1/databases', { databaseType: 'MYSQL', mysqlVersion: '8.4.10' }, { headers: { Prefer: 'respond-async' } }));
  });

  test('goes back to PostgreSQL with its own version', async () => {
    stub(true);
    vi.mocked(api.post).mockResolvedValue({ data: { projectId: 'db-2', status: 'PROVISIONING' } } as never);
    await open();
    fireEvent.click(await screen.findByTestId('add-engine-MYSQL'));
    fireEvent.click(await screen.findByTestId('add-engine-POSTGRESQL'));
    fireEvent.click(await screen.findByTestId('pg-version-17'));
    fireEvent.click(screen.getByTestId('add-database-submit'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/prj-1/databases', expect.objectContaining({ databaseType: 'POSTGRESQL', postgresVersion: '17' }), expect.anything()));
  });

  test('offers only PostgreSQL while the mysql feature is off, and never asks for the MySQL catalogue', async () => {
    stub(false);
    await open();
    await screen.findByTestId('pg-version-17');
    expect(screen.queryByTestId('add-engine-MYSQL')).not.toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/mysql/catalog')).toBe(false);
  });

  test('only the chosen engine is pressed and styled as selected', async () => {
    stub(true);
    await open();
    const postgres = await screen.findByTestId('add-engine-POSTGRESQL');
    const mysql = screen.getByTestId('add-engine-MYSQL');
    expect(postgres).toHaveAttribute('aria-pressed', 'true');
    expect(mysql).toHaveAttribute('aria-pressed', 'false');
    expect(postgres.className).toContain('border-purple-500');
    expect(mysql.className).not.toContain('border-purple-500');
    fireEvent.click(mysql);
    expect(mysql).toHaveAttribute('aria-pressed', 'true');
    expect(postgres).toHaveAttribute('aria-pressed', 'false');
    expect(mysql.className).toContain('border-purple-500');
    expect(postgres.className).not.toContain('border-purple-500');
  });
});
