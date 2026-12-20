import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { CommandPalette } from './CommandPalette';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function asked(route: string, path: string) {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={[path]}>
        <Routes><Route path={route} element={<CommandPalette open={false} onOpenChange={() => {}} />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return () => vi.mocked(api.get).mock.calls.map(([url]) => url);
}

describe('what the search asks the server for', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockResolvedValue({ data: [] } as never);
  });

  test('a project container page is not a database page: its id is never read as one', async () => {
    const urls = asked('/projects/:projectId', '/projects/prj-1');
    await waitFor(() => expect(urls()).toContain('/projects'));
    expect(urls().filter((url) => url.includes('prj-1'))).toEqual([]);
  });

  test('a database page reads its database', async () => {
    const urls = asked('/project/:projectId/*', '/project/proj-1');
    await waitFor(() => expect(urls()).toContain('/provision/proj-1'));
  });
});
