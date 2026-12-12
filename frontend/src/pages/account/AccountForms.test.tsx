import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactElement } from 'react';
import { ChangeEmailForm } from './ChangeEmailForm';
import { ChangePasswordForm } from './ChangePasswordForm';
import { CodeField } from './fields';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

function renderForm(form: ReactElement) {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{form}</QueryClientProvider>);
}

beforeEach(() => { vi.clearAllMocks(); });

describe('ChangeEmailForm', () => {
  test('with two-step on, the code goes with the request', async () => {
    vi.mocked(api.get).mockResolvedValue({ data: { pending: null } });
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'pending' } });
    renderForm(<ChangeEmailForm twoStepOn />);
    await userEvent.type(await screen.findByLabelText('New email address'), ' new@example.test ');
    await userEvent.type(screen.getByLabelText('Password'), 'Pass-word-1');
    await userEvent.type(screen.getByLabelText(/authenticator/i), '123456');
    await userEvent.click(screen.getByRole('button', { name: /change email/i }));
    expect(api.post).toHaveBeenCalledWith('/auth/email-change', { newEmail: 'new@example.test', password: 'Pass-word-1', code: '123456' });
  });

  test('cancelling a pending change brings the form back', async () => {
    let pending: { newEmail: string; expiresAt: string } | null = { newEmail: 'new@example.test', expiresAt: '2026-12-11T12:00:00Z' };
    vi.mocked(api.get).mockImplementation(async () => ({ data: { pending } }));
    vi.mocked(api.delete).mockImplementation(async () => { pending = null; return { data: {} }; });
    renderForm(<ChangeEmailForm twoStepOn={false} />);
    await userEvent.click(await screen.findByRole('button', { name: /cancel the change/i }));
    expect(api.delete).toHaveBeenCalledWith('/auth/email-change');
    expect(await screen.findByRole('form', { name: /change email/i })).toBeInTheDocument();
    expect(screen.queryByLabelText(/authenticator/i)).not.toBeInTheDocument();
  });
});

describe('ChangePasswordForm', () => {
  test('asks for no code while two-step is off', () => {
    renderForm(<ChangePasswordForm twoStepOn={false} />);
    expect(screen.getByRole('form', { name: /change password/i })).toBeInTheDocument();
    expect(screen.queryByLabelText(/authenticator/i)).not.toBeInTheDocument();
  });
});

describe('CodeField', () => {
  test('is labelled for the authenticator and filled in as a one-time code', () => {
    render(<CodeField value="" onChange={() => undefined} />);
    expect(screen.getByLabelText(/authenticator/i)).toHaveAttribute('autocomplete', 'one-time-code');
  });
});
