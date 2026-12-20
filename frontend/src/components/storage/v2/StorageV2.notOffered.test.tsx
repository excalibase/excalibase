import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { StorageV2 } from './StorageV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

describe('the storage page typed by hand on an install with no file storage', () => {
  test('says so and asks for no buckets', async () => {
    vi.mocked(api.get).mockImplementation(((url: string) =>
      Promise.resolve({ data: url === '/config' ? { deploymentMode: 'cloud', storage: false } : [] })) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/project/p1/storage']}>
          <Routes><Route path="/project/:projectId/storage" element={<StorageV2 />} /></Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByText('File storage is not offered on this install.')).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.map(([url]) => url)).not.toContain('/projects/p1/storage/buckets');
    expect(screen.queryByRole('button', { name: 'New bucket' })).not.toBeInTheDocument();
  });
});
