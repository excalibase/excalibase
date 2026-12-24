import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, useLocation } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import App from './App';

vi.mock('./components/auth/VaultGuard', async () => {
  const { Outlet } = await import('react-router-dom');
  return { VaultGuard: () => <Outlet /> };
});
vi.mock('./components/layout/v2/AuthLayoutV2', async () => {
  const { Outlet } = await import('react-router-dom');
  return { AuthLayoutV2: () => <Outlet /> };
});
vi.mock('./pages/RegisterPage', () => ({ RegisterPage: () => <Where /> }));
vi.mock('./pages/LoginPage', () => ({ LoginPage: () => <Where /> }));

function Where() {
  const { pathname, search } = useLocation();
  return <p data-testid="where">{pathname + search}</p>;
}

// The addresses a person types lead to the page they mean (EXC-1252).
describe('addresses typed by hand for signing up and in', () => {
  test.each([
    ['/signup', '/register'],
    ['/sign-up?invite=abc&plan=free', '/register?invite=abc&plan=free'],
    ['/signin', '/login'],
    ['/sign-in?next=%2Fusage', '/login?next=%2Fusage'],
  ])('%s opens %s', async (typed, opened) => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={[typed]}>
          <App />
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByTestId('where')).toHaveTextContent(opened);
  });
});
