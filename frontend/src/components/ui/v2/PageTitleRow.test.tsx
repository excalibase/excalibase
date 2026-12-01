import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../../../api/client';
import { PageTitleRow } from './PageTitleRow';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

function renderRow(studioV2: boolean) {
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', features: { studio_v2: studioV2 } } } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <PageTitleRow oldTitle="Database Roles" title="Roles" description="Logins of this database.">
        <button type="button">Create Role</button>
      </PageTitleRow>
    </QueryClientProvider>,
  );
}

describe('PageTitleRow', () => {
  beforeEach(() => vi.clearAllMocks());

  test('studio_v2: an h1 with the new title and its description, actions kept, row wraps', async () => {
    const view = renderRow(true);
    expect(await screen.findByRole('heading', { level: 1, name: 'Roles' })).toBeInTheDocument();
    expect(screen.getByText('Logins of this database.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create Role' })).toBeInTheDocument();
    expect(view.container.firstElementChild).toHaveClass('flex-wrap');
    expect(screen.queryByRole('heading', { name: 'Database Roles' })).toBeNull();
  });

  test('flag off: the old h3, no description, no wrapping, exactly the old row', async () => {
    const view = renderRow(false);
    expect(await screen.findByRole('heading', { level: 3, name: 'Database Roles' })).toBeInTheDocument();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(screen.queryByRole('heading', { level: 1 })).toBeNull();
    expect(screen.queryByText('Logins of this database.')).toBeNull();
    expect(view.container.firstElementChild?.className).toBe('flex items-center justify-between mb-4');
  });
});
