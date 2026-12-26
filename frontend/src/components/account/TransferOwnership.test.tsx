import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { TransferOwnership } from './TransferOwnership';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import { SHARED_ORG } from './deletionFixtures';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const PASSWORD = ['Acct', '9', 'pass'].join('');
const MEMBERS_PATH = `/orgs/${SHARED_ORG.id}/members`;
const ME = { orgId: SHARED_ORG.id, userId: 'me', role: 'owner', email: 'dev@test.com', username: 'dev' };
const BO = { orgId: SHARED_ORG.id, userId: 'u-2', role: 'owner', email: 'bo@test.com', username: 'bo' };
const CY = { orgId: SHARED_ORG.id, userId: 'u-3', role: 'developer', email: 'cy@test.com', username: 'cy' };
const TRANSFER = 'Transfer ownership';

function renderTransfer(members: unknown[] | Error, twoStepOn = false) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url !== MEMBERS_PATH) throw new Error(`unexpected GET ${url}`);
    if (members instanceof Error) throw members;
    return { data: members } as never;
  });
  const onTransferred = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter><TransferOwnership org={SHARED_ORG} twoStepOn={twoStepOn} onTransferred={onTransferred} /></MemoryRouter>
    </QueryClientProvider>,
  );
  return onTransferred;
}

describe('TransferOwnership', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'me', username: 'dev', email: ME.email, role: 'user' }, isAuthenticated: true });
  });

  test('one other member is said in the singular', async () => {
    const onTransferred = vi.fn();
    vi.mocked(api.get).mockResolvedValue({ data: [ME, BO] } as never);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <MemoryRouter><TransferOwnership org={{ ...SHARED_ORG, otherMembers: 1 }} twoStepOn={false} onTransferred={onTransferred} /></MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByText('(1 other member)')).toBeInTheDocument();
  });

  test('someone listed as custom is not offered as the new owner', async () => {
    renderTransfer([ME, BO, { ...CY, userId: 'u-4', role: 'custom', email: 'cus@test.com' }]);
    const select = await screen.findByLabelText('New owner');
    const options = Array.from((select as HTMLSelectElement).options).map((option) => option.value).filter(Boolean);
    expect(options).toEqual(['u-2']);
  });

  test('every other member can be picked, whatever their role', async () => {
    renderTransfer([ME, BO, CY]);
    const select = await screen.findByLabelText('New owner');
    const options = Array.from((select as HTMLSelectElement).options).map((option) => option.value).filter(Boolean);
    expect(options).toEqual(['u-2', 'u-3']);
    expect(screen.getByRole('option', { name: 'Choose a member' })).toBeInTheDocument();
    expect(screen.queryByTestId('transfer-not-owners')).not.toBeInTheDocument();
  });

  test('a member who is not an Owner is offered and the transfer goes to them', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'transferred' } } as never);
    const onTransferred = renderTransfer([ME, CY]);
    expect(screen.queryByTestId('transfer-no-owner')).not.toBeInTheDocument();
    await u.selectOptions(await screen.findByLabelText('New owner'), 'u-3');
    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: TRANSFER }));
    expect(api.post).toHaveBeenCalledWith(`/orgs/${SHARED_ORG.id}/transfer-ownership`, { userId: 'u-3', password: PASSWORD });
    expect(onTransferred).toHaveBeenCalledTimes(1);
  });

  test('an owner with no password is told to set one through the reset link first', async () => {
    renderTransfer([ME, CY]);
    await screen.findByLabelText('New owner');
    expect(screen.getByText(/never set a password/i)).toHaveTextContent(/reset link/i);
  });

  test('a transfer sends the new owner, the password and the code, then reports back', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'transferred' } } as never);
    const onTransferred = renderTransfer([ME, BO, CY], true);
    const button = await screen.findByRole('button', { name: TRANSFER });
    expect(button).toBeDisabled();
    await u.selectOptions(screen.getByLabelText('New owner'), 'u-2');
    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    await u.type(screen.getByLabelText('Code from the app'), '654321');
    await u.click(button);
    expect(api.post).toHaveBeenCalledWith(`/orgs/${SHARED_ORG.id}/transfer-ownership`, { userId: 'u-2', password: PASSWORD, code: '654321' });
    expect(onTransferred).toHaveBeenCalledTimes(1);
  });

  test('a refused transfer shows the reason and does not report back', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 409, data: { error: 'that member is no longer active in the organization' } } });
    const onTransferred = renderTransfer([ME, BO]);
    await u.selectOptions(await screen.findByLabelText('New owner'), 'u-2');
    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: TRANSFER }));
    expect(await screen.findByRole('alert')).toHaveTextContent('no longer active');
    expect(onTransferred).not.toHaveBeenCalled();
  });

  test('members that cannot be read say so', async () => {
    renderTransfer(new Error('down'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not read the members/i);
  });
});
