import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ResetTwoStepCard } from './ResetTwoStepCard';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

describe('ResetTwoStepCard', () => {
  beforeEach(() => vi.clearAllMocks());

  test('asks to confirm before anything is sent, and cancel sends nothing', async () => {
    const u = userEvent.setup();
    render(<ResetTwoStepCard userId="u 2" />);
    await u.click(screen.getByRole('button', { name: 'Reset two-step sign-in' }));
    await u.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(api.post).not.toHaveBeenCalled();
  });

  test('confirming resets that account and says so', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
    render(<ResetTwoStepCard userId="u 2" />);
    await u.click(screen.getByRole('button', { name: 'Reset two-step sign-in' }));
    await u.click(screen.getByRole('button', { name: 'Confirm reset' }));
    expect(await screen.findByText('Two-step sign-in was reset.')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/auth/users/u%202/mfa/reset');
  });

  test('a refusal is shown', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 404, data: { error: 'user not found' } } });
    render(<ResetTwoStepCard userId="u2" />);
    await u.click(screen.getByRole('button', { name: 'Reset two-step sign-in' }));
    await u.click(screen.getByRole('button', { name: 'Confirm reset' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('user not found');
    expect(screen.queryByText('Two-step sign-in was reset.')).not.toBeInTheDocument();
  });
});
