import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import type { ReactElement } from 'react';
import { EmailChangeConfirmPage } from './EmailChangeConfirmPage';
import { EmailChangeRevertPage } from './EmailChangeRevertPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { post: vi.fn() } }));

function renderAt(path: string, page: ReactElement) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={[path]}>{page}</MemoryRouter>
    </QueryClientProvider>,
  );
}

beforeEach(() => { vi.clearAllMocks(); });

describe('EmailChangeConfirmPage', () => {
  test('posts the token from the fragment and names the new address', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { email: 'new@example.test' } });
    renderAt('/account/email-change/confirm#token=abc123', <EmailChangeConfirmPage />);
    expect(await screen.findByText(/now uses new@example.test/)).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/confirm', { token: 'abc123' });
  });

  test('a refused link says it works only for the account that asked', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt('/account/email-change/confirm#token=abc123', <EmailChangeConfirmPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent(/signed in as the account that asked/);
  });

  test('a link without a token posts nothing', async () => {
    renderAt('/account/email-change/confirm', <EmailChangeConfirmPage />);
    expect(await screen.findByRole('alert')).toHaveTextContent(/incomplete/);
    expect(api.post).not.toHaveBeenCalled();
  });
});

describe('EmailChangeRevertPage', () => {
  test('undoes only on a click, then sends the person to choose a password', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'reverted' } });
    renderAt('/email-change/revert#token=def456', <EmailChangeRevertPage />);
    const button = await screen.findByRole('button', { name: /undo the change/i });
    expect(api.post).not.toHaveBeenCalled();
    await userEvent.click(button);
    expect(api.post).toHaveBeenCalledWith('/auth/email-change/revert', { token: 'def456' });
    expect(await screen.findByRole('link', { name: /choose a new password/i })).toHaveAttribute('href', '/forgot-password');
  });

  test('a spent or late link says so', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'the link is invalid or has expired' } } });
    renderAt('/email-change/revert#token=def456', <EmailChangeRevertPage />);
    await userEvent.click(await screen.findByRole('button', { name: /undo the change/i }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/invalid or has expired/);
  });
});
