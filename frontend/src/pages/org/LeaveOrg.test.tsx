import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AxiosError } from 'axios';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { OrgsPage } from '../OrgsPage';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import type { Org } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const org = (id: string, name: string, ownerId = 'u-boss'): Org => ({ id, name, slug: id, tier: 'FREE', ownerId });
const ACME = org('o1', 'Acme');
const OTHER = org('o2', 'Other', 'u-me');
const HAND_OVER = 'Accountable owner: hand the organization over first.';
const CANNOT_ALWAYS = 'A deny policy that limits you means an Owner has to remove you. A suspended organization cannot be left: contact support.';
const handOverLink = () => screen.queryByRole('link', { name: 'hand the organization over' });

let orgs: Org[] = [];
let listFails = false;

const refused = (status: number, error: string) => Object.assign(new AxiosError('x'), { response: { status, data: { error } } });
const gone = () => { orgs = orgs.filter((o) => o.id !== 'o1'); };

function serve(mine: Org[]) {
  orgs = mine;
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs') {
      if (listFails) throw new AxiosError('Network Error');
      return { data: [...orgs] } as never;
    }
    if (url === '/orgs/o1/members') return { data: [{ orgId: 'o1', userId: 'u-me', role: 'developer', email: 'me@x.test', username: 'me' }] } as never;
    if (url === '/orgs/o1/invites') return { data: [] } as never;
    if (url === '/orgs/o2/members') return { data: [{ orgId: 'o2', userId: 'u-me', role: 'owner' }, { orgId: 'o2', userId: 'u-two', role: 'admin' }] } as never;
    return { data: { deploymentMode: 'cloud' } } as never;
  });
}

function open(page = <OrgsPage />, at = '/orgs') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Routes>
          <Route path="/orgs" element={<OrgsPage />} />
          <Route path="*" element={page} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return client;
}

async function askToLeave() {
  await userEvent.click(await screen.findByRole('button', { name: 'Leave organization Acme' }));
  return screen.getByRole('dialog', { name: 'Leave organization' });
}
async function leave() {
  await askToLeave();
  await userEvent.click(screen.getByTestId('modal-confirm'));
}

beforeEach(() => {
  listFails = false;
  vi.mocked(api.get).mockReset();
  vi.mocked(api.delete).mockReset();
  useAuthStore.setState({ user: { id: 'u-me', username: 'me', email: 'me@x.test', role: 'user' } });
});

describe('leaving from the list of organizations', () => {
  test('asks first, in the words of Remove, and Cancel sends nothing', async () => {
    serve([ACME]);
    open();
    const dialog = await askToLeave();
    expect(dialog).toHaveTextContent('Leave Acme? Your sign-in and own access keys stop working here at once. Secret keys and database passwords you may have copied keep working until somebody revokes the keys and resets the passwords.');
    expect(dialog).toHaveTextContent('Invites you sent will end.');
    expect(dialog).toHaveTextContent('Service account keys you made will be revoked if the account has any access here.');
    await userEvent.click(screen.getByTestId('modal-cancel'));
    expect(api.delete).not.toHaveBeenCalled();
  });

  test('says before the click when leaving will be refused and what to do then', async () => {
    serve([ACME]);
    open();
    expect(await askToLeave()).toHaveTextContent(CANNOT_ALWAYS);
  });

  test('removes only oneself and shows the organizations that are left, without cached data of the one left', async () => {
    serve([ACME, OTHER]);
    vi.mocked(api.delete).mockImplementation(async () => { gone(); return {} as never; });
    const client = open();
    client.setQueryData(['org-members', 'o1'], ['old']);
    await leave();
    expect(await screen.findByTestId('left-org')).toHaveTextContent('You left Acme.');
    expect(api.delete).toHaveBeenCalledExactlyOnceWith('/orgs/o1/members/u-me');
    expect(await screen.findByRole('link', { name: /Other/ })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Acme/ })).not.toBeInTheDocument();
    expect(client.getQueryData(['org-members', 'o1'])).toBeUndefined();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('after the last one the list is an empty start', async () => {
    serve([ACME]);
    vi.mocked(api.delete).mockImplementation(async () => { gone(); return {} as never; });
    open();
    await leave();
    expect(await screen.findByText('No organizations yet.')).toBeInTheDocument();
  });

  test('the accountable owner is told to hand over and has no button', async () => {
    serve([OTHER]);
    open();
    const link = await screen.findByRole('link', { name: 'hand the organization over' });
    expect(link).toHaveAttribute('href', '/account#delete-account');
    expect(link.closest('li')).toHaveTextContent(HAND_OVER);
    expect(screen.queryByRole('button', { name: /Leave organization/ })).not.toBeInTheDocument();
  });

  test.each([
    [409, 'the accountable owner stays an owner of the organization; transfer ownership first'],
    [403, 'only an owner can remove this person, because their access is limited by a deny policy; ask an owner'],
    [500, 'failed to remove member'],
  ])('a %i shows the reason and the organization stays', async (status, reason) => {
    serve([ACME]);
    vi.mocked(api.delete).mockRejectedValue(refused(status, reason));
    open();
    await leave();
    expect(await screen.findByRole('alert')).toHaveTextContent(reason);
    expect(screen.getByRole('link', { name: /Acme/ })).toBeInTheDocument();
  });

  test.each([
    ['the answer is lost', new AxiosError('Network Error')],
    ['a gateway answers in place of the server', refused(504, 'upstream')],
    ['no answer comes in time', new AxiosError('timeout of 1ms exceeded', 'ECONNABORTED')],
    ['it was already left in another tab', refused(404, 'not found')],
  ])('%s after the person left: they are shown as gone, with no error', async (_, error) => {
    serve([ACME]);
    vi.mocked(api.delete).mockImplementation(async () => { gone(); throw error; });
    open();
    await leave();
    expect(await screen.findByTestId('left-org')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('a lost answer with the organization still listed says so', async () => {
    serve([ACME]);
    vi.mocked(api.delete).mockRejectedValue(new AxiosError('Network Error'));
    open();
    await leave();
    expect(await screen.findByRole('alert')).toHaveTextContent('you are still listed as a member');
  });

  test('a lost answer and a list that cannot be read says the person may have left', async () => {
    serve([ACME]);
    vi.mocked(api.delete).mockImplementation(async () => { listFails = true; throw new AxiosError('Network Error'); });
    open();
    await leave();
    expect(await screen.findByRole('alert')).toHaveTextContent('You may have left');
  });

  test('while the server does not answer, nothing can be sent a second time', async () => {
    serve([ACME]);
    vi.mocked(api.delete).mockReturnValue(new Promise(() => {}) as never);
    open();
    await leave();
    const button = screen.getByRole('button', { name: 'Leave organization Acme' });
    expect(button).toBeDisabled();
    expect(button).toHaveTextContent('Leaving');
    await userEvent.click(button);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.delete).toHaveBeenCalledTimes(1);
  });
});

test('on the Users page a member who may remove nobody can leave from their own row', async () => {
  serve([ACME]);
  vi.mocked(api.delete).mockImplementation(async () => { gone(); return {} as never; });
  open(<UsersSection orgId="o1" currentUserId="u-me" accountableId="u-boss" can={() => false} showAccess={false} accessRead />, '/users');
  const row = (await screen.findByText('me', { selector: 'b' })).closest('tr') as HTMLElement;
  await userEvent.click(within(row).getByRole('button', { name: 'Leave organization' }));
  expect(screen.getByRole('dialog')).toHaveTextContent('Leave the organization?');
  await userEvent.click(screen.getByTestId('modal-confirm'));
  expect(await screen.findByTestId('left-org')).toHaveTextContent('You left the organization.');
  expect(api.delete).toHaveBeenCalledExactlyOnceWith('/orgs/o1/members/u-me');
});

describe('the rows of the Users page', () => {
  const member = (userId: string, role: string) => ({ orgId: 'o1', userId, role, email: `${userId}@x.test`, username: userId });

  function openUsers(me: string) {
    serve([ACME]);
    vi.mocked(api.get).mockImplementation(async (url: string) => ({
      data: url === '/orgs/o1/members' ? [member('u-boss', 'owner'), member('u-me', 'admin'), member('u-peer', 'viewer')] : url === '/orgs' ? [ACME] : [],
    }) as never);
    open(<UsersSection orgId="o1" currentUserId={me} accountableId="u-boss" can={() => true} showAccess={false} accessRead />, '/users');
  }

  test('Leave is on the own row only, and only one\'s own row links to the handover', async () => {
    openUsers('u-me');
    const own = (await screen.findByText('u-me', { selector: 'b' })).closest('tr') as HTMLElement;
    expect(screen.getAllByRole('button', { name: /Leave organization/ })).toHaveLength(1);
    expect(within(own).getByRole('button', { name: 'Leave organization' })).toBeInTheDocument();
    // The accountable owner's row, seen by somebody else: their handover is not this person's to make.
    expect(screen.getByText(HAND_OVER)).toBeInTheDocument();
    expect(handOverLink()).not.toBeInTheDocument();
  });

  test('the accountable owner\'s own row links to the handover', async () => {
    openUsers('u-boss');
    await screen.findByText('u-boss', { selector: 'b' });
    expect(handOverLink()).toHaveAttribute('href', '/account#delete-account');
    expect(screen.queryByRole('button', { name: /Leave organization/ })).not.toBeInTheDocument();
  });
});
