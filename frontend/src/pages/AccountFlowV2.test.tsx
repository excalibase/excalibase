import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { ReactElement } from 'react';
import { CancelDeletionPage, ConfirmDeletionPage, DeletionScheduledPage } from './AccountDeletionPages';
import { EmailChangeConfirmPage } from './EmailChangeConfirmPage';
import { EmailChangeRevertPage } from './EmailChangeRevertPage';
import { AuthLookProvider } from '../components/auth/v2/AuthLook';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

// EXC-762 PR 10: the mailed-link pages sit in the console layout's auth card: one h1, the board's alert, link and button.
function inCard(path: string, page: ReactElement) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <AuthLookProvider value>
        <MemoryRouter initialEntries={[path]}>
          <Routes><Route path="/x" element={page} /></Routes>
        </MemoryRouter>
      </AuthLookProvider>
    </QueryClientProvider>,
  );
}

describe('mailed-link pages in the new card', () => {
  test.each([
    ['cancel deletion', <CancelDeletionPage key="a" />, 'Keep your account'],
    ['confirm deletion, signed in', <ConfirmDeletionPage key="b" />, 'Confirm account deletion'],
    ['deletion scheduled', <DeletionScheduledPage key="c" />, 'Account deletion scheduled'],
    ['email change confirm', <EmailChangeConfirmPage key="d" />, 'Confirm your new address'],
    ['email change revert', <EmailChangeRevertPage key="e" />, 'Undo the change of address'],
  ])('%s has one h1 and no h2 title', (_name, page, title) => {
    useAuthStore.setState({ isAuthenticated: true });
    inCard('/x#token=t', page);
    expect(screen.getAllByRole('heading', { level: 1 })).toHaveLength(1);
    expect(screen.getByRole('heading', { level: 1, name: title })).toBeInTheDocument();
    expect(screen.queryAllByRole('heading', { level: 2 })).toHaveLength(0);
  });

  test('a link without a token shows the board\'s alert, not bare red text', () => {
    inCard('/x', <CancelDeletionPage />);
    expect(screen.getByRole('alert')).toHaveClass('bg-bad-surface', 'text-[13px]');
  });

  test('deleting the account is the danger button, keeping it is the primary one', () => {
    useAuthStore.setState({ isAuthenticated: true });
    inCard('/x#token=t', <ConfirmDeletionPage />);
    expect(screen.getByRole('button', { name: 'Delete my account' })).toHaveClass('dng');
  });

  test('the primary action is the card\'s full-width button', () => {
    inCard('/x#token=t', <EmailChangeRevertPage />);
    expect(screen.getByRole('button', { name: 'Undo the change' })).toHaveClass('w-full', 'min-h-[42px]');
  });
});
