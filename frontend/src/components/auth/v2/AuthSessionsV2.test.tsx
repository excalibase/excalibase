import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { AuthSessionsV2 } from './AuthSessionsV2';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn() } }));

const session = (id: number, email: string, expiry: string, revoked = false) => ({ id, user_id: id, email, expiry_date: expiry, created_at: '2026-01-01T00:00:00Z', revoked });

function renderPage(result: unknown) {
  vi.mocked(api.get).mockImplementation((() =>
    (result === 'fail' ? Promise.reject({ response: { status: 502, data: { error: 'auth service is down' } } }) : Promise.resolve({ data: result }))) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p1/auth/sessions']}>
        <Routes><Route path="/project/:projectId/auth/sessions" element={<AuthSessionsV2 />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('AuthSessionsV2', () => {
  beforeEach(() => vi.clearAllMocks());

  test('splits active from expired and revoked sessions', async () => {
    renderPage([
      session(1, 'live@test.com', '2999-01-01T00:00:00Z'),
      session(2, 'old@test.com', '2020-01-01T00:00:00Z'),
      session(3, 'gone@test.com', '2999-01-01T00:00:00Z', true),
    ]);
    expect(screen.getByRole('heading', { level: 1, name: 'Sessions' })).toBeInTheDocument();
    expect(await screen.findByRole('heading', { level: 2, name: 'Active (1)' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 2, name: 'Expired or revoked (2)' })).toBeInTheDocument();
    expect(screen.getByText('Revoked')).toBeInTheDocument();
    expect(screen.getByText('Expired')).toBeInTheDocument();
  });

  test('no sessions says so', async () => {
    renderPage([]);
    expect(await screen.findByText('No active sessions.')).toBeInTheDocument();
  });

  test('a list that fails shows the server reason', async () => {
    renderPage('fail');
    expect(await screen.findByRole('alert')).toHaveTextContent('auth service is down');
    expect(screen.queryByText('No active sessions.')).not.toBeInTheDocument();
  });
});
