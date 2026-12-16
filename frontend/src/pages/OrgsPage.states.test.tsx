import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { OrgsPage } from './OrgsPage';
import { listMyOrgs } from '../api/orgs';
import { api } from '../api/client';

vi.mock('../api/orgs', () => ({ listMyOrgs: vi.fn(), createOrg: vi.fn() }));
vi.mock('../api/client', () => ({ api: { get: vi.fn() } }));

const org = (id: string, name: string, role: string, tier = 'FREE') => ({ id, name, slug: name.toLowerCase(), tier, ownerId: '1', role });

function mount() {
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud' } } as never);
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/orgs']}>
        <Routes>
          <Route path="/orgs" element={<OrgsPage />} />
          <Route path="/orgs/:orgId" element={<p>org page</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('OrgsPage on the canvas', () => {
  beforeEach(() => { vi.clearAllMocks(); });

  test('the page has one h1 and each organization is a link to its page', async () => {
    vi.mocked(listMyOrgs).mockResolvedValue([org('o1', 'Acme', 'owner', 'STANDARD'), org('o2', 'Beta', 'viewer')] as never);
    mount();
    expect(await screen.findByRole('heading', { level: 1, name: 'Organizations' })).toBeInTheDocument();
    const link = await screen.findByRole('link', { name: /Acme/ });
    expect(link).toHaveAttribute('href', '/orgs/o1');
    expect(link).toHaveTextContent('acme');
    expect(link).toHaveTextContent(/standard/i);
    expect(link).toHaveTextContent(/owner/i);
    expect(screen.getByRole('link', { name: /Beta/ })).toHaveAttribute('href', '/orgs/o2');
  });

  test('a failed read is an error with the reason and Try again, never "No organizations yet"', async () => {
    vi.mocked(listMyOrgs).mockRejectedValueOnce(Object.assign(new Error('x'), { isAxiosError: true, response: { status: 500, data: { error: 'platform database unavailable' } } }));
    vi.mocked(listMyOrgs).mockResolvedValueOnce([org('o1', 'Acme', 'owner')] as never);
    mount();
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('platform database unavailable');
    expect(screen.queryByText('No organizations yet.')).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByRole('link', { name: /Acme/ })).toBeInTheDocument();
  });

  test('loading is an announced status, not an empty list', async () => {
    vi.mocked(listMyOrgs).mockReturnValue(new Promise(() => undefined));
    mount();
    expect(await screen.findByRole('status', { name: 'Loading' })).toBeInTheDocument();
    expect(screen.queryByText('No organizations yet.')).not.toBeInTheDocument();
  });
});
