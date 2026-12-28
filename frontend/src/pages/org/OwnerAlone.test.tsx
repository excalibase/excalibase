import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AxiosError } from 'axios';
import { MemoryRouter } from 'react-router-dom';
import { OrgsPage } from '../OrgsPage';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import type { Org, OrgMember } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const org = (id: string, name: string, ownerId = 'u-me'): Org => ({ id, name, slug: id, tier: 'FREE', ownerId });
const member = (userId: string, role = 'developer', orgId = 'o1'): OrgMember => ({ orgId, userId, role, email: `${userId}@x.test`, username: userId });
const ME = member('u-me', 'owner');

const ALONE_CLOUD = 'Accountable owner, and the only member. Invite somebody and hand the organization over once they join, or delete it in its settings.';
const ALONE_SELF = 'Accountable owner, and the only member. Invite somebody and hand the organization over once they join.';
const HAND_OVER = 'Accountable owner: hand the organization over first.';
const UNKNOWN = 'Accountable owner: you cannot leave. See its members.';

interface World { mode: string; orgs: Org[]; members: Record<string, () => Promise<OrgMember[]>>; invites: unknown[] }
let world: World;
const listed = (...members: OrgMember[]) => async () => members;

beforeEach(() => {
  world = { mode: 'cloud', orgs: [org('o1', 'Acme')], members: { o1: listed(ME) }, invites: [] };
  useAuthStore.setState({ user: { id: 'u-me', username: 'me', email: 'me@x.test', role: 'user' } });
  vi.mocked(api.get).mockReset();
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: world.mode, features: {} } } as never;
    if (url === '/orgs') return { data: world.orgs } as never;
    const members = /^\/orgs\/([^/]+)\/members$/.exec(url);
    if (members) return { data: await world.members[members[1]]() } as never;
    if (url.endsWith('/invites')) return { data: world.invites } as never;
    throw new Error(`unexpected GET ${url}`);
  });
});

function open(page: React.ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}><MemoryRouter>{page}</MemoryRouter></QueryClientProvider>);
  return client;
}
const users = (me = 'u-me', can = true) => <UsersSection orgId="o1" currentUserId={me} accountableId="u-me" can={() => can} showAccess={false} accessRead />;

// The sentence holds links, so it is read from the element around them.
const says = (text: string) => screen.findByText((_content, el) => el?.tagName === 'SPAN' && el.textContent === text);
const hrefOf = (name: string) => screen.getByRole('link', { name }).getAttribute('href');

const PAGES = [['the list of organizations', () => <OrgsPage />], ['the Users page', () => users()]] as const;

describe.each(PAGES)('what the accountable owner is told on %s', (_, page) => {
  test('alone, cloud: invite somebody or delete it, with a link to each', async () => {
    open(page());
    expect(await says(ALONE_CLOUD)).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'delete it in its settings' })).toHaveAttribute('href', '/orgs/o1?tab=settings');
    expect(hrefOf('Invite somebody')).toBe('/orgs/o1?tab=members');
    expect(screen.queryByRole('link', { name: 'hand the organization over' })).not.toBeInTheDocument();
  });

  test('alone, self-hosted: only the invitation is offered', async () => {
    world.mode = 'selfhosted';
    open(page());
    expect(await says(ALONE_SELF)).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /delete/ })).not.toBeInTheDocument();
  });

  test('invited but not joined counts as alone', async () => {
    world.invites = [{ id: 'i1', email: 'next@x.test', role: 'admin', createdAt: '2026-01-01T00:00:00Z', expiresAt: '2027-01-01T00:00:00Z' }];
    open(page());
    expect(await says(ALONE_CLOUD)).toBeInTheDocument();
  });

  test('with a second member: hand it over, as before', async () => {
    world.members.o1 = listed(ME, member('u-two'));
    open(page());
    expect(await says(HAND_OVER)).toBeInTheDocument();
    expect(hrefOf('hand the organization over')).toBe('/account#delete-account');
  });

  test('a second member joins and leaves again while the page is open: the sentence follows each read', async () => {
    const client = open(page());
    expect(await says(ALONE_CLOUD)).toBeInTheDocument();
    world.members.o1 = listed(ME, member('u-two'));
    await act(() => client.refetchQueries({ queryKey: ['org-members', 'o1'] }));
    expect(await says(HAND_OVER)).toBeInTheDocument();
    world.members.o1 = listed(ME);
    await act(() => client.refetchQueries({ queryKey: ['org-members', 'o1'] }));
    expect(await says(ALONE_CLOUD)).toBeInTheDocument();
  });

  test('a long member list', async () => {
    world.members.o1 = listed(...Array.from({ length: 500 }, (_, i) => member(`u-${i}`)), ME);
    open(page());
    expect(await says(HAND_OVER)).toBeInTheDocument();
  });
});

describe('the list of organizations when the members are not known', () => {
  test.each([
    ['cannot be read', async () => { throw new AxiosError('Network Error'); }],
    ['does not answer', () => new Promise<OrgMember[]>(() => {})],
    ['come back empty', listed()],
  ])('the members %s: no way out is claimed, and they can be opened', async (_, read) => {
    world.members.o1 = read;
    open(<OrgsPage />);
    expect(await says(UNKNOWN)).toBeInTheDocument();
    expect(hrefOf('See its members')).toBe('/orgs/o1?tab=members');
    expect(screen.queryByRole('button', { name: /Leave organization/ })).not.toBeInTheDocument();
  });

  test('two organizations, alone in one: each says its own; one somebody else owns keeps Leave and is not read', async () => {
    world.orgs = [org('o1', 'Acme'), org('o2', 'Team'), org('o3', 'Theirs', 'u-boss')];
    world.members.o2 = listed(member('u-me', 'owner', 'o2'), member('u-two', 'admin', 'o2'));
    open(<OrgsPage />);
    const row = (name: RegExp) => screen.getByRole('link', { name }).closest('li') as HTMLElement;
    await says(ALONE_CLOUD);
    await says(HAND_OVER);
    expect(row(/Acme/)).toHaveTextContent('the only member');
    expect(row(/Team/)).toHaveTextContent('hand the organization over first');
    expect(within(row(/Theirs/)).getByRole('button', { name: 'Leave organization Theirs' })).toBeInTheDocument();
    expect(api.get).not.toHaveBeenCalledWith('/orgs/o3/members');
  });
});

test.each([['u-admin', 'admin'], ['u-viewer', 'viewer']])('%s sees nothing new on the accountable owner\'s row', async (me, role) => {
  world.members.o1 = listed(ME, member(me, role));
  open(users(me, role === 'admin'));
  await screen.findByText('u-me', { selector: 'b' });
  expect(screen.queryByText(/the only member|Invite somebody and|you cannot leave/)).not.toBeInTheDocument();
  expect(screen.queryByRole('link', { name: /hand the organization over|Invite somebody|delete it/ })).not.toBeInTheDocument();
});
