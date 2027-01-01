import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { act, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { StudioShell } from './StudioShell';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';
import { useHeldSecret } from '../../../stores/held-secret';

globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
Element.prototype.scrollIntoView ??= () => {};

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const ORG = { id: 'org-1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u1', role: 'owner' };
const logout = vi.fn();

function Where() {
  return <p data-testid="where">{useLocation().pathname}</p>;
}

async function renderShell() {
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'dev@example.test', role: 'user' }, isAuthenticated: true, logout } as never);
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs') return { data: [ORG] } as never;
    if (url === '/provision' || url === '/projects') return { data: [] } as never;
    return { data: { deploymentMode: 'cloud', features: {} } } as never;
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/']}>
        <Routes><Route element={<StudioShell />}><Route path="*" element={<Where />} /></Route></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  // The shell has loaded once the organization shows in its switcher.
  await screen.findByText(/Acme/);
}

const where = () => screen.getByTestId('where').textContent;

beforeEach(() => {
  logout.mockClear();
  useHeldSecret.setState({ holders: [] });
});
afterEach(() => vi.restoreAllMocks());

describe('a one-time secret on screen and the shell', () => {
  test('without one the rail goes straight through and nothing is asked', async () => {
    const confirm = vi.spyOn(window, 'confirm');
    await renderShell();
    await userEvent.click(screen.getByRole('link', { name: /Usage & credits/ }));
    expect(where()).toBe('/usage');
    expect(confirm).not.toHaveBeenCalled();
  });

  test('a rail click asks first and stays put when the answer is no, goes when yes', async () => {
    await renderShell();
    act(() => useHeldSecret.getState().hold('key'));
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(screen.getByRole('link', { name: /Usage & credits/ }));
    expect(confirm).toHaveBeenCalledOnce();
    expect(where()).toBe('/');
    confirm.mockReturnValue(true);
    await userEvent.click(screen.getByRole('link', { name: /Usage & credits/ }));
    expect(where()).toBe('/usage');
  });

  test('the home link, the account menu and sign-out ask as well', async () => {
    await renderShell();
    act(() => useHeldSecret.getState().hold('key'));
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(screen.getByRole('link', { name: 'Excalibase home' }));
    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }));
    await userEvent.click(screen.getByRole('menuitem', { name: 'Account' }));
    await userEvent.click(screen.getByRole('menuitem', { name: 'Sign out' }));
    expect(confirm).toHaveBeenCalledTimes(3);
    expect(where()).toBe('/');
    expect(logout).not.toHaveBeenCalled();
    confirm.mockReturnValue(true);
    await userEvent.click(screen.getByRole('menuitem', { name: 'Sign out' }));
    expect(logout).toHaveBeenCalledOnce();
  });

  test('the search palette asks before it opens a page', async () => {
    await renderShell();
    act(() => useHeldSecret.getState().hold('key'));
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(screen.getByRole('button', { name: 'Search' }));
    await userEvent.click(await screen.findByRole('option', { name: /Usage & credits/ }));
    expect(confirm).toHaveBeenCalledOnce();
    expect(where()).toBe('/');
  });
});
