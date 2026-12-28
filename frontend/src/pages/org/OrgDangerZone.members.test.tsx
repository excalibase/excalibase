import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider, onlineManager } from '@tanstack/react-query';
import { AxiosError } from 'axios';
import { MemoryRouter } from 'react-router-dom';
import { OrgDangerZone } from './OrgDangerZone';
import { membersKey } from './useOrgMembers';
import { api } from '../../api/client';
import { listOrgMembers, type OrgMember } from '../../api/orgs';
import { useAuthStore } from '../../stores/auth-store';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), delete: vi.fn() } }));

const ORG = { id: 'o1', name: 'Acme', slug: 'acme', tier: 'FREE', ownerId: 'u-me' };
const member = (userId: string, email = `${userId}@x.test`): OrgMember => ({ orgId: 'o1', userId, role: 'admin', email, username: userId });
const ME = member('u-me');
const ONLY_ME = 'You are the only member, so nobody else loses access.';
const NOT_READ = /The members could not be read/;

let read: () => Promise<unknown>;
const listed = (...members: OrgMember[]) => async () => members;

beforeEach(() => {
  vi.clearAllMocks();
  read = listed(ME);
  useAuthStore.setState({ user: { id: 'u-me', username: 'me', email: 'me@x.test', role: 'user' } });
  vi.mocked(api.get).mockImplementation(async (url: string) => ({ data: url === '/orgs/o1/members' ? await read() : [] }) as never);
});

afterEach(() => { onlineManager.setOnline(true); });

// The same cache times as the app, so an old answer is there to be used by mistake.
const appClient = () => new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 60_000 } } });
const zone = (client: QueryClient) => render(<QueryClientProvider client={client}><MemoryRouter><OrgDangerZone org={ORG} /></MemoryRouter></QueryClientProvider>);
const button = () => screen.getByRole('button', { name: 'Delete organization' });

async function typeName() {
  const input = screen.getByLabelText(/Type Acme to confirm/);
  await waitFor(() => expect(input).toBeEnabled());
  await userEvent.type(input, 'Acme');
}

describe('who loses access, before an organization is deleted', () => {
  test('a member who joined after the list was read is named', async () => {
    const client = appClient();
    await client.fetchQuery({ queryKey: membersKey('o1'), queryFn: () => listOrgMembers('o1') });
    read = listed(ME, member('u-new'));
    zone(client);
    expect(screen.queryByText(ONLY_ME)).not.toBeInTheDocument();
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
  });

  test('a read that began before the join and is still unanswered is not used', async () => {
    const client = appClient();
    let answerOld: (members: OrgMember[]) => void = () => {};
    read = () => new Promise<OrgMember[]>((resolve) => { answerOld = resolve; });
    void client.prefetchQuery({ queryKey: membersKey('o1'), queryFn: () => listOrgMembers('o1') });
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/o1/members'));
    read = listed(ME, member('u-new'));
    zone(client);
    answerOld([ME]);
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
  });

  test('opened again, it reads again', async () => {
    const client = appClient();
    const first = zone(client);
    expect(await screen.findByText(ONLY_ME)).toBeInTheDocument();
    first.unmount();
    read = listed(ME, member('u-new'));
    zone(client);
    expect(screen.queryByText(ONLY_ME)).not.toBeInTheDocument();
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
  });

  test('opened again while the browser says it is offline, the earlier answer is not used', async () => {
    const client = appClient();
    const first = zone(client);
    expect(await screen.findByText(ONLY_ME)).toBeInTheDocument();
    first.unmount();
    read = listed(ME, member('u-new'));
    onlineManager.setOnline(false);
    zone(client);
    expect(screen.queryByText(ONLY_ME)).not.toBeInTheDocument();
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
  });

  test('left before the answer and opened again, the unfinished read is not reused', async () => {
    const client = appClient();
    const answers: ((members: OrgMember[]) => void)[] = [];
    read = () => new Promise<OrgMember[]>((resolve) => { answers.push(resolve); });
    const first = zone(client);
    await waitFor(() => expect(answers).toHaveLength(1));
    first.unmount();
    read = listed(ME, member('u-new'));
    zone(client);
    answers[0]([ME]);
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
  });

  test('while the members are read again, Delete is off and the earlier answer is not shown', async () => {
    const client = appClient();
    zone(client);
    await typeName();
    await waitFor(() => expect(button()).toBeEnabled());
    let answer: (members: OrgMember[]) => void = () => {};
    read = () => new Promise<OrgMember[]>((resolve) => { answer = resolve; });
    void client.invalidateQueries({ queryKey: membersKey('o1') });
    await waitFor(() => expect(button()).toBeDisabled());
    expect(screen.queryByText(ONLY_ME)).not.toBeInTheDocument();
    answer([ME, member('u-new')]);
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
    expect(button()).toBeEnabled();
  });

  test('a read that fails after one that worked takes the answer back', async () => {
    const client = appClient();
    zone(client);
    await typeName();
    await waitFor(() => expect(button()).toBeEnabled());
    read = async () => { throw new AxiosError('Network Error'); };
    await client.invalidateQueries({ queryKey: membersKey('o1') });
    expect(await screen.findByRole('alert')).toHaveTextContent(NOT_READ);
    expect(screen.queryByText(ONLY_ME)).not.toBeInTheDocument();
    expect(button()).toBeDisabled();
  });

  test('Delete stays off until the read is in', async () => {
    let answer: (members: OrgMember[]) => void = () => {};
    read = () => new Promise<OrgMember[]>((resolve) => { answer = resolve; });
    zone(appClient());
    await typeName();
    expect(screen.getByRole('status')).toHaveTextContent('Reading who else is a member');
    expect(button()).toBeDisabled();
    answer([ME]);
    await waitFor(() => expect(button()).toBeEnabled());
    expect(screen.getByText(ONLY_ME)).toBeInTheDocument();
  });

  test.each([
    ['fails', async () => { throw new AxiosError('Network Error'); }],
    ['comes back empty', listed()],
    ['comes back as nothing', async () => null],
  ])('a read that %s is said, Delete stays off, and Try again reads again', async (_, broken) => {
    read = broken;
    zone(appClient());
    await typeName();
    expect(await screen.findByRole('alert')).toHaveTextContent(NOT_READ);
    expect(screen.queryByText(ONLY_ME)).not.toBeInTheDocument();
    expect(button()).toBeDisabled();
    read = listed(ME, member('u-new'));
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByText('1 other person loses access: u-new@x.test.')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(button()).toBeEnabled();
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('a long list is shortened, and the reader is not counted', async () => {
    read = listed(...Array.from({ length: 500 }, (_, i) => member(`u-${i}`)), ME);
    zone(appClient());
    expect(await screen.findByText('500 other people lose access: u-0@x.test, u-1@x.test, u-2@x.test, u-3@x.test, u-4@x.test and 495 more.')).toBeInTheDocument();
  });

  test('five are all named, and somebody without an address by their user name', async () => {
    read = listed(ME, ...['a', 'b', 'c', 'd'].map((id) => member(id)), member('e', ''));
    zone(appClient());
    expect(await screen.findByText('5 other people lose access: a@x.test, b@x.test, c@x.test, d@x.test, e.')).toBeInTheDocument();
  });

  test('pressed twice before the answer, one delete is sent', async () => {
    vi.mocked(api.delete).mockImplementation(() => new Promise(() => {}));
    zone(appClient());
    await typeName();
    await waitFor(() => expect(button()).toBeEnabled());
    await userEvent.dblClick(button());
    expect(api.delete).toHaveBeenCalledTimes(1);
    expect(button()).toBeDisabled();
  });

  test('a delete the server refuses is said, and can be tried again', async () => {
    vi.mocked(api.delete).mockRejectedValue(new AxiosError('Network Error'));
    zone(appClient());
    await typeName();
    await waitFor(() => expect(button()).toBeEnabled());
    await userEvent.click(button());
    expect(await screen.findByRole('alert')).toHaveTextContent('The organization was not deleted');
    expect(button()).toBeEnabled();
  });
});
