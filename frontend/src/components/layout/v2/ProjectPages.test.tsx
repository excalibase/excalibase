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
    expect(client.getQueryState(['my-orgs'])?.status).toBe('success');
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

  test.each(['owner', 'admin'])('an org %s of the project sees it', async (orgRole) => {
    await renderPages('user', orgRole);
    expect(await screen.findByRole('link', { name: 'Secrets' })).toHaveAttribute('href', '/project/p1/vault');
  });

  test.each(['developer', 'viewer'])('an org %s does not see it, since the server refuses them', async (orgRole) => {
    await renderPages('user', orgRole);
    expect(screen.queryByRole('link', { name: 'Secrets' })).not.toBeInTheDocument();
  });

  test('platform staff see it without an org role', async () => {
    await renderPages('platform_operator', 'viewer');
    expect(await screen.findByRole('link', { name: 'Secrets' })).toBeInTheDocument();
  });
});
