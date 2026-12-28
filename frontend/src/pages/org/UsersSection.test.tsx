import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import { useHeldSecret } from '../../stores/held-secret';
import type { OrgAction } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const MEMBERS = [
  { orgId: 'o1', userId: 'u-me', role: 'owner', email: 'me@x.test', username: 'me' },
  { orgId: 'o1', userId: 'u-dev', role: 'developer', email: 'dev@x.test', username: 'dev' },
];
const INVITES = [
  { id: 1, orgId: 'o1', email: 'soon@x.test', role: 'viewer', invitedBy: 'u-me', expiresAt: '2099-01-01T00:00:00Z' },
  { id: 2, orgId: 'o1', email: 'late@x.test', role: 'developer', invitedBy: 'u-me', expiresAt: '2020-01-01T00:00:00Z' },
];
const POLICIES = [{ id: 'ReadOnly', name: 'ReadOnly', managed: true, version: 1, denyBearing: false, document: { version: 1, statements: [] } }];
const HELD = [{ policy: 'ReadOnly', managed: true, scope: '*', denyBearing: false }];
const ALL: OrgAction[] = ['iam:InviteMember', 'iam:UpdateMember', 'iam:RemoveMember'];

interface Setup { can?: OrgAction[]; showAccess?: boolean; membersFail?: boolean; accountableId?: string; members?: typeof MEMBERS; accessRead?: boolean }

function setup({ can = ALL, showAccess = true, membersFail = false, accountableId, members = MEMBERS, accessRead = true }: Setup = {}) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs/o1/members') {
      if (membersFail) throw { response: { status: 500, data: { error: 'members unavailable' } } };
      return { data: members } as never;
    }
    if (url === '/orgs/o1/invites') return { data: INVITES } as never;
    if (url === '/orgs/o1/iam/policies/') return { data: { policies: POLICIES } } as never;
    if (url.startsWith('/orgs/o1/iam/members/')) return { data: { attachments: HELD } } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
    <MemoryRouter>
      <UsersSection orgId="o1" currentUserId="u-me" can={(a) => can.includes(a)} showAccess={showAccess} accountableId={accountableId} accessRead={accessRead} />
    </MemoryRouter>
    </QueryClientProvider>,
  );
}

const rowOf = async (name: string) => (await screen.findByText(name)).closest('tr') as HTMLElement;

beforeEach(() => {
  vi.mocked(api.post).mockReset();
  vi.mocked(api.patch).mockReset();
  vi.mocked(api.delete).mockReset();
  useHeldSecret.setState({ holders: [] });
});
afterEach(() => vi.restoreAllMocks());

describe('Users of the Access (IAM) page', () => {
  test('lists people with their policies as chips; the owner and the signed-in person cannot be changed', async () => {
    setup();
    const dev = await rowOf('dev');
    expect(within(dev).getByText('dev@x.test')).toBeInTheDocument();
    expect(await within(dev).findByText('ReadOnly')).toBeInTheDocument();
    expect(within(dev).getByLabelText('Role for dev')).toHaveValue('developer');
    const me = await rowOf('me');
    expect(within(me).queryByLabelText('Role for me')).not.toBeInTheDocument();
    expect(within(me).queryByRole('button', { name: /Remove me/ })).not.toBeInTheDocument();
    expect(within(me).getByText('owner')).toBeInTheDocument();
  });

  test('the accountable owner has no remove button, whatever role their row has', async () => {
    setup({ accountableId: 'u-dev' });
    const dev = await rowOf('dev');
    expect(within(dev).queryByRole('button', { name: 'Remove dev' })).not.toBeInTheDocument();
    expect(within(dev).getByLabelText('Role for dev')).toBeInTheDocument();
  });

  // EXC-1301: a missing Remove says why.
  const SECOND_OWNER = { orgId: 'o1', userId: 'u-two', role: 'owner', email: 'two@x.test', username: 'two' };
  const ACCOUNTABLE = 'Accountable owner: hand the organization over first.';
  // On one's own row part of the sentence is a link.
  const ownSentence = (_: string, el: Element | null) => el?.tagName === 'SPAN' && el.textContent === ACCOUNTABLE;

  test('a row without Remove says which reason holds for it', async () => {
    setup({ members: [...MEMBERS, SECOND_OWNER], accountableId: 'u-dev' });
    expect(within(await rowOf('dev')).getByText(ACCOUNTABLE)).toBeInTheDocument();
    expect(within(await rowOf('me')).getByRole('button', { name: 'Leave organization' })).toBeInTheDocument();
    expect(within(await rowOf('two')).getByRole('button', { name: 'Remove two' })).toBeInTheDocument();
    expect(screen.queryByText('You do not have permission to remove members.')).not.toBeInTheDocument();
  });

  test('the accountable owner looking at their own row is told to transfer ownership', async () => {
    setup({ accountableId: 'u-me' });
    const me = await rowOf('me');
    expect(within(me).getByText(ownSentence)).toBeInTheDocument();
    expect(within(me).queryByRole('button', { name: 'Leave organization' })).not.toBeInTheDocument();
  });

  test('a row with Remove gives no reason', async () => {
    setup();
    const dev = await rowOf('dev');
    expect(within(dev).getByRole('button', { name: 'Remove dev' })).toBeInTheDocument();
    expect(within(dev).queryByText(/cannot/)).not.toBeInTheDocument();
  });

  test('without the right to remove, one sentence says so and only one’s own row adds another', async () => {
    setup({ can: [], accountableId: 'u-me' });
    await rowOf('dev');
    expect(screen.getByText('You do not have permission to remove members.')).toBeInTheDocument();
    expect(screen.queryByText(/cannot/)).not.toBeInTheDocument();
    expect(within(await rowOf('me')).getByText(ownSentence)).toBeInTheDocument();
  });

  test('nothing is said about the right to remove before the server has answered', async () => {
    setup({ can: [], accessRead: false });
    await rowOf('dev');
    expect(screen.queryByText(/permission to remove/)).not.toBeInTheDocument();
  });

  test('removing someone says what stops at once and what keeps working', async () => {
    setup();
    await userEvent.click(within(await rowOf('dev')).getByRole('button', { name: 'Remove dev' }));
    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('Their sign-in and own access keys stop working here at once.');
    expect(dialog).toHaveTextContent('Secret keys and database passwords they may have copied keep working until you revoke the keys and reset the passwords.');
    expect(dialog).not.toHaveTextContent('lose access to its projects');
  });

  test('a role change goes to the server for that user id, not for a row position', async () => {
    setup();
    vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
    const dev = await rowOf('dev');
    await userEvent.selectOptions(within(dev).getByLabelText('Role for dev'), 'viewer');
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/u-dev', { role: 'viewer', seenRole: 'developer' }));
  });

  test('remove asks first; a refusal is shown and the list stays', async () => {
    setup();
    const dev = await rowOf('dev');
    await userEvent.click(within(dev).getByRole('button', { name: 'Remove dev' }));
    expect(api.delete).not.toHaveBeenCalled();
    vi.mocked(api.delete).mockRejectedValueOnce({ response: { status: 409, data: { error: 'last owner stays' } } });
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText('last owner stays')).toBeInTheDocument();
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/members/u-dev', { params: { seenRole: 'developer' } });
    expect(screen.getByText('dev')).toBeInTheDocument();
  });

  test('Edit policies opens the attach and detach panel under the person', async () => {
    setup();
    const dev = await rowOf('dev');
    await userEvent.click(within(dev).getByRole('button', { name: 'Edit policies for dev' }));
    expect(await screen.findByTestId('attachments')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Detach ReadOnly' })).toBeInTheDocument();
  });

  test('without the right to see policies there is no policies column and no Edit policies', async () => {
    setup({ showAccess: false });
    await rowOf('dev');
    expect(screen.queryByRole('columnheader', { name: 'Attached policies' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Edit policies/ })).not.toBeInTheDocument();
  });

  test('a viewer sees the people and the invites but no way to change them', async () => {
    setup({ can: [], showAccess: false });
    await rowOf('dev');
    expect(screen.queryByLabelText('Role for dev')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Remove dev' })).not.toBeInTheDocument();
    expect(screen.queryByRole('form', { name: 'Invite' })).not.toBeInTheDocument();
    expect(screen.getByText('soon@x.test')).toBeInTheDocument();
  });

  test('a failed member list says what happened', async () => {
    setup({ membersFail: true });
    expect(await screen.findByText('Could not load the members')).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('members unavailable');
  });

  test('cancelling an invite asks first, then removes it and reloads the list', async () => {
    setup();
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
    await userEvent.click(within(await rowOf('soon@x.test')).getByRole('button', { name: 'Cancel invite for soon@x.test' }));
    expect(api.delete).not.toHaveBeenCalled();
    const reads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/orgs/o1/invites').length;
    const before = reads();
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/orgs/o1/invites/1'));
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
  });

  test('a cancel that fails says why', async () => {
    setup();
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 404, data: { error: 'invite not found' } } });
    await userEvent.click(within(await rowOf('soon@x.test')).getByRole('button', { name: 'Cancel invite for soon@x.test' }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText('invite not found')).toBeInTheDocument();
  });

  test('someone who cannot invite is offered no cancel', async () => {
    setup({ can: [] });
    await rowOf('soon@x.test');
    expect(screen.queryByRole('button', { name: /Cancel invite/ })).not.toBeInTheDocument();
  });

  test('pending invites show their role and expiry, and mark an expired one', async () => {
    setup();
    const late = await rowOf('late@x.test');
    expect(within(late).getByText('developer')).toBeInTheDocument();
    expect(within(late).getByText(/Expired/)).toBeInTheDocument();
    const soon = await rowOf('soon@x.test');
    expect(within(soon).queryByText(/Expired/)).not.toBeInTheDocument();
  });
});

// Someone who holds policies and no org-wide role: the server lists them as "custom".
describe('a person listed as custom', () => {
  const CUSTOM = { orgId: 'o1', userId: 'u-cus', role: 'custom', email: 'cus@x.test', username: 'cus' };
  const listed = () => setup({ members: [...MEMBERS, CUSTOM] });

  test('is labelled Custom, with no role to pick, and keeps Edit policies and Remove', async () => {
    listed();
    const row = await rowOf('cus');
    expect(within(row).getByText('Custom')).toBeInTheDocument();
    expect(within(row).queryByRole('combobox')).not.toBeInTheDocument();
    expect(within(row).getByRole('button', { name: 'Edit policies for cus' })).toBeInTheDocument();
    expect(within(row).getByRole('button', { name: 'Remove cus' })).toBeInTheDocument();
  });

  test('is removed by their user id', async () => {
    listed();
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
    await userEvent.click(within(await rowOf('cus')).getByRole('button', { name: 'Remove cus' }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/orgs/o1/members/u-cus', { params: { seenRole: 'custom' } }));
  });

  test('a removal only an owner may make says what to do', async () => {
    const refusal = 'only an owner can remove this person, because their access is limited by a deny policy; ask an owner';
    listed();
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 403, data: { error: refusal } } });
    await userEvent.click(within(await rowOf('cus')).getByRole('button', { name: 'Remove cus' }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText(refusal)).toBeInTheDocument();
  });

  test('a detach reads the member list again, so the row does not keep its old role', async () => {
    setup();
    vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
    await userEvent.click(within(await rowOf('dev')).getByRole('button', { name: 'Edit policies for dev' }));
    const reads = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/orgs/o1/members').length;
    const before = reads();
    await userEvent.click(await screen.findByRole('button', { name: 'Detach ReadOnly' }));
    await waitFor(() => expect(reads()).toBeGreaterThan(before));
  });
});

describe('inviting', () => {
  test('sends email and role; the one-time link is held until Done', async () => {
    setup();
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'pending', inviteLink: '/invite/abc', emailed: false } } as never);
    await rowOf('dev');
    const form = screen.getByRole('form', { name: 'Invite' });
    await userEvent.type(within(form).getByLabelText('Email'), 'new@x.test');
    await userEvent.selectOptions(within(form).getByLabelText('Role'), 'viewer');
    await userEvent.click(within(form).getByRole('button', { name: 'Send invite' }));
    expect(api.post).toHaveBeenCalledWith('/orgs/o1/members', { email: 'new@x.test', role: 'viewer' });
    expect(await screen.findByTestId('invite-link')).toHaveValue(`${window.location.origin}/invite/abc`);
    expect(useHeldSecret.getState().holders).toHaveLength(1);
    await userEvent.click(screen.getByRole('button', { name: 'Done' }));
    expect(screen.queryByTestId('invite-link')).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('an emailed invite does not hold the shell: the link in the mail is the second copy', async () => {
    setup();
    vi.mocked(api.post).mockResolvedValue({ data: { status: 'pending', inviteLink: '/invite/abc', emailed: true } } as never);
    await rowOf('dev');
    await userEvent.type(screen.getByLabelText('Email'), 'new@x.test');
    await userEvent.click(screen.getByRole('button', { name: 'Send invite' }));
    await screen.findByTestId('invite-link');
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('a refusal stays in the form, and a double click sends once', async () => {
    setup();
    vi.mocked(api.post).mockImplementationOnce(() => new Promise((_, reject) => setTimeout(() => reject({ response: { status: 403, data: { error: 'no seats left' } } }), 30)));
    await rowOf('dev');
    await userEvent.type(screen.getByLabelText('Email'), 'new@x.test');
    await userEvent.dblClick(screen.getByRole('button', { name: 'Send invite' }));
    expect(await screen.findByText('no seats left')).toBeInTheDocument();
    expect(api.post).toHaveBeenCalledTimes(1);
  });
});
