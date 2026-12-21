import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ResetPasswordPage } from './ResetPasswordPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/reset-password" element={<ResetPasswordPage />} />
        <Route path="/forgot-password" element={<div data-testid="forgot">FORGOT</div>} />
      </Routes>
    </MemoryRouter>,
  );
}

describe('opening a reset link', () => {
  beforeEach(() => vi.clearAllMocks());

  test('asks the server about the link when the page opens, and shows the form for a good one', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { valid: true } } as never);
    renderAt('/reset-password?token=good');
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/email/reset/check', { token: 'good' }));
    expect(await screen.findByRole('heading', { name: 'Choose a new password' })).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalledWith('/email/reset/confirm', expect.anything());
  });

  test('a made-up or used link says so, with a button to ask for a new one, and no form', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { valid: false } } as never);
    renderAt('/reset-password?token=used');
    expect(await screen.findByRole('heading', { name: 'This link has expired or was already used' })).toBeInTheDocument();
    expect(screen.queryByLabelText('New password')).not.toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: /ask for a new link/i }));
    expect(await screen.findByTestId('forgot')).toBeInTheDocument();
  });

  // A check that could not run says nothing about the link: the form stays and the confirm decides.
  test('a check that fails keeps the form', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 500 } });
    renderAt('/reset-password?token=maybe');
    expect(await screen.findByLabelText('New password')).toBeInTheDocument();
    expect(screen.queryByText(/expired or was already used/i)).not.toBeInTheDocument();
  });

  test('a link without a token makes no request', () => {
    renderAt('/reset-password');
    expect(screen.getByText(/link is incomplete/i)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('the form refused at submit still says why', async () => {
    const u = userEvent.setup();
    const pw = ['Studio', '9', 'pass'].join('');
    vi.mocked(api.post).mockImplementation(async (url: string) => {
      if (url === '/email/reset/check') return { data: { valid: true } } as never;
      throw { response: { data: { error: 'token already used' } } };
    });
    renderAt('/reset-password?token=raced');
    await u.type(await screen.findByLabelText('New password'), pw);
    await u.type(screen.getByLabelText('Confirm new password'), pw);
    await u.click(screen.getByRole('button', { name: /set password/i }));
    expect(await screen.findByText('token already used')).toBeInTheDocument();
  });
});
