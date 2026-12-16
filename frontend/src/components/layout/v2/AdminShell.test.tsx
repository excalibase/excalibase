import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AdminShell } from './AdminShell';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderShell() {
  useAuthStore.setState({ user: { id: 'u1', username: 'boss', email: 'b@x.test', role: 'platform_admin' }, isAuthenticated: true });
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', features: { hostmetrics: true } } } as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/admin']}>
        <Routes><Route element={<AdminShell />}><Route path="/admin" element={<p>page</p>} /></Route></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('AdminShell header', () => {
  test('keeps the home link, the docs link, the console and host links and the account menu', async () => {
    renderShell();
    expect(await screen.findByRole('link', { name: 'Host' })).toHaveAttribute('href', '/admin/host');
    expect(screen.getByRole('link', { name: 'Excalibase home' })).toHaveAttribute('href', '/');
    const docs = screen.getByRole('link', { name: 'Help and docs' });
    expect(docs).toHaveAttribute('href', 'https://excalibase.io/docs');
    expect(docs).toHaveAttribute('target', '_blank');
    expect(screen.getByRole('link', { name: 'Console' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Account menu' })).toHaveTextContent('boss');
    expect(screen.getByText('Operator view · every action is logged with a reason')).toBeInTheDocument();
  });
});
