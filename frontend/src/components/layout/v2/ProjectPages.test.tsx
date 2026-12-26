import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectPages } from './ProjectPages';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const PROJECT = { projectId: 'p1', orgId: 'org-1', tier: 'FREE', status: 'ACTIVE', databaseType: 'POSTGRESQL' };

// Renders the project's page list for a caller with the given account role and org role, and waits until
// the org role has loaded, so an absent link is absent because of the role and not because nothing loaded yet.
async function renderPages(accountRole: string, orgRole: string) {
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'd@e.test', role: accountRole }, isAuthenticated: true });
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'org-1', name: 'Acme', slug: 'a', tier: 'FREE', ownerId: 'u9', role: orgRole }] }) as never;
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } }) as never;
    return Promise.resolve({ data: PROJECT }) as never;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1']}>
        <Routes><Route path="/project/:projectId" element={<ProjectPages />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  await screen.findByRole('link', { name: 'Settings' });
  await waitFor(() => {
    if (accountRole !== 'platform_admin') expect(client.getQueryState(['my-orgs'])?.status).toBe('success');
    expect(client.getQueryState(['instance', 'p1'])?.status).toBe('success');
  });
}

describe('the Beta mark in the project page list', () => {
  beforeEach(() => vi.clearAllMocks());

  test('is on Edge Functions and not on Settings', async () => {
    await renderPages('user', 'owner');
    expect(screen.getByRole('link', { name: 'Edge Functions Beta' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Settings' })).not.toHaveTextContent('Beta');
  });
});

describe('the Secrets (vault) entry of the project menu', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(['owner', 'admin', 'developer', 'viewer'])('an org %s does not see it: the page is the platform staff\'s', async (orgRole) => {
    await renderPages('user', orgRole);
    expect(screen.queryByRole('link', { name: 'Secrets' })).not.toBeInTheDocument();
  });

  test('a platform operator does not see it either', async () => {
    await renderPages('platform_operator', 'owner');
    expect(screen.queryByRole('link', { name: 'Secrets' })).not.toBeInTheDocument();
  });

  test('a platform admin sees it without an org role', async () => {
    await renderPages('platform_admin', 'viewer');
    expect(await screen.findByRole('link', { name: 'Secrets' })).toHaveAttribute('href', '/project/p1/vault');
  });
});
