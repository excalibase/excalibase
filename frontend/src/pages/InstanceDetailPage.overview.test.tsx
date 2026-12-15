import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { InstanceDetailPage } from './InstanceDetailPage';
import { NOT_REACHABLE } from '../components/ConnectionParts';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const PROJECT = {
  projectId: 'p-1', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE', currentStage: 'COMPLETED',
  namespace: 'ns', host: 'h', port: '5432', databaseName: 'app', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z',
};

describe('InstanceDetailPage overview', () => {
  beforeEach(() => vi.clearAllMocks());

  test('the not-reachable sentence wraps between words, never inside one', async () => {
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/provision/p-1') return { data: PROJECT };
      return { data: [] };
    }) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/project/p-1/database/overview']}>
          <Routes><Route path="/project/:projectId/database/overview" element={<InstanceDetailPage />} /></Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    const sentence = await screen.findByText(NOT_REACHABLE);
    expect(sentence).not.toHaveClass('break-all');
    expect(sentence).toHaveClass('break-words');
  });
});
