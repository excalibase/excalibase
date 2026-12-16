import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { InviteForm } from './InviteForm';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

function renderForm() {
  const client = new QueryClient();
  const refresh = vi.spyOn(client, 'invalidateQueries');
  render(<QueryClientProvider client={client}><InviteForm orgId="o1" /></QueryClientProvider>);
  return refresh;
}

beforeEach(() => vi.clearAllMocks());

describe('InviteForm', () => {
  test('Send invite waits for an address, and a whitespace-only one is not one', async () => {
    renderForm();
    expect(screen.getByRole('button', { name: 'Send invite' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Email'), '   ');
    expect(screen.getByRole('button', { name: 'Send invite' })).toBeDisabled();
  });

  test('the address is trimmed, the role defaults to developer, and both lists are refreshed', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'invited' } } as never);
    const refresh = renderForm();
    await userEvent.type(screen.getByLabelText('Email'), '  new@x.test ');
    await userEvent.click(screen.getByRole('button', { name: 'Send invite' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/orgs/o1/members', { email: 'new@x.test', role: 'developer' }));
    await waitFor(() => expect(refresh).toHaveBeenCalledWith({ queryKey: ['org-members', 'o1'] }));
    expect(refresh).toHaveBeenCalledWith({ queryKey: ['org-invites', 'o1'] });
    expect(screen.queryByTestId('invite-link')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Email')).toHaveValue('');
  });

  test('says how a person joins, so nobody thinks the invite adds them', () => {
    renderForm();
    expect(screen.getByText(/joins when they accept the invite with their own verified address/)).toBeInTheDocument();
  });
});
