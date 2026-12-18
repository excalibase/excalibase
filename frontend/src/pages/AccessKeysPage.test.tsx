import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccessKeysPage } from './AccessKeysPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

const TOKENS_PATH = '/auth/tokens';
const FUTURE = '2099-01-01T00:00:00Z';

const listed = [
  {
    id: 'EXCKAAAA1111BBBB',
    accessKeyId: 'EXCKAAAA1111BBBB',
    tokenPrefix: 'EXCKAAAA1111BBBB',
    name: 'ci deploy',
    scopes: 'read',
    projectId: 'proj-1',
    createdAt: '2026-09-27T01:00:00Z',
    expiresAt: FUTURE,
    lastUsed: '2026-10-01T08:00:00Z',
  },
  {
    id: 'EXCKCCCC2222DDDD',
    accessKeyId: 'EXCKCCCC2222DDDD',
    tokenPrefix: 'EXCKCCCC2222DDDD',
    name: 'old laptop',
    scopes: 'read,write',
    createdAt: '2026-09-01T01:00:00Z',
    expiresAt: '2020-01-01T00:00:00Z',
  },
  { id: 'hash-legacy', tokenPrefix: 'excb_9f8e7d6', name: 'legacy script', scopes: '', createdAt: '2026-08-01T01:00:00Z' },
];

function mockGets(features: Record<string, boolean> = { accesskeys: true }, tokens: unknown = listed) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } } as never;
    if (url === TOKENS_PATH) return { data: tokens } as never;
    if (url === '/provision') return { data: [{ projectId: 'proj-1', projectName: 'storefront', orgId: 'org-mine' }] } as never;
    if (url === '/orgs') return { data: [{ id: 'org-mine', name: 'Mine', slug: 'mine', tier: 'FREE', ownerId: 'u' }] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
}

let client: QueryClient;
function renderPage() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <AccessKeysPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('Access keys page', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  test('serves the board layout, with a dialog instead of the inline form', async () => {
    mockGets({ accesskeys: true });
    renderPage();
    expect(await screen.findByTestId('access-keys-page')).toBeInTheDocument();
    expect(await screen.findByText('EXCKAAAA1111BBBB')).toBeInTheDocument();
    expect(screen.queryByLabelText('Key name')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create access key' })).toBeInTheDocument();
  });
});
