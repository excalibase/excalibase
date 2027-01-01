import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AxiosError } from 'axios';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import type { OrgAction, OrgMember } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

interface Table { actors: string[]; targets: string[]; mayChange: Record<string, string[]>; custom: { pageOffersRemove: string[]; serverRemoves: string[] } }
// The same table the server's test reads (server-go/internal/handler/org_member_table_integration_test.go).
const TABLE: Table = JSON.parse(readFileSync(resolve(__dirname, '../../../../shared-fixtures/org-member-changes.json'), 'utf8'));

const person = (id: string, role: string): OrgMember => ({ orgId: 'o1', userId: id, role, email: `${id}@x.test`, username: id });
const ACCOUNTABLE = person('boss', 'owner');
const HAND_OVER = 'Accountable owner: hand the organization over first.';
const OWNERS_ONLY = 'Only an owner can change or remove an owner.';

// What the next reads of the members do; a test sets it to make them hang.
let readsHang = false;

function setup(members: OrgMember[], me: string, can: OrgAction[] = ['iam:UpdateMember', 'iam:RemoveMember'], showAccess = false) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs/o1/members') return (readsHang ? new Promise(() => {}) : { data: [...members] }) as never;
    if (url.startsWith('/orgs/o1/iam/')) return { data: [] } as never;
    if (url === '/orgs/o1/invites') return { data: [] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = vi.spyOn(client, 'invalidateQueries');
  render(
    <QueryClientProvider client={client}>
    <MemoryRouter>
      <UsersSection orgId="o1" currentUserId={me} accountableId="boss" can={(a) => can.includes(a)} showAccess={showAccess} accessRead />
    </MemoryRouter>
    </QueryClientProvider>,
  );
  return invalidate;
}

const rowOf = async (name: string) => (await screen.findByText(name, { selector: 'b' })).closest('tr') as HTMLElement;
const boxOf = async (name: string) => within(await rowOf(name)).getByRole('combobox', { name: `Role for ${name}` });
// An Owner's role is lowered only after the question is answered.
async function lower(name: string, role: string) {
  await userEvent.selectOptions(await boxOf(name), role);
  await userEvent.click(screen.getByTestId('modal-confirm'));
}

beforeEach(() => {
  readsHang = false;
  vi.mocked(api.get).mockClear();
  vi.mocked(api.patch).mockReset();
  vi.mocked(api.delete).mockReset();
});

const CELLS = TABLE.actors.flatMap((actor) => TABLE.targets
  .filter((target) => !(actor === 'accountable' && target === 'accountable'))
  .map((target) => ({ actor, target, allowed: TABLE.mayChange[actor].includes(target) })));

describe('role box and Remove follow the server, for every pair of roles', () => {
  test.each(CELLS)('$actor acting on $target: allowed $allowed', async ({ actor, target, allowed }) => {
    const me = actor === 'accountable' ? ACCOUNTABLE : person('me', actor);
    const other = target === 'accountable' ? ACCOUNTABLE : person('them', target);
    const members = [...new Set([ACCOUNTABLE, me, other])];
    const may: OrgAction[] = TABLE.mayChange[actor].length > 0 ? ['iam:UpdateMember', 'iam:RemoveMember'] : [];
    setup(members, me.userId, may);
    const row = within(await rowOf(other.username));
    expect(row.queryByRole('combobox') !== null).toBe(allowed);
    expect(row.queryByRole('button', { name: `Remove ${other.username}` }) !== null).toBe(allowed);
    if (!allowed && may.length > 0) {
      expect(row.getByText(target === 'accountable' ? HAND_OVER : OWNERS_ONLY)).toBeInTheDocument();
    }
  });
});

// Seen on staging: an Admin was offered Detach and Attach on an Owner, and the server refused both.
describe('Attach and Detach follow the same rule, for every pair of roles', () => {
  const BUILT_IN = ['OwnerAccess', 'AdminAccess'].map((id) => ({ id, name: id, managed: true, denyBearing: false, version: 1 }));
  const shows = CELLS.filter(({ actor }) => TABLE.mayChange[actor].length > 0);
  const own = [{ actor: 'accountable', target: 'self', allowed: false }, { actor: 'owner', target: 'self', allowed: true }, { actor: 'admin', target: 'self', allowed: true }];
  test.each([...shows, ...own])('$actor opens the policies of $target: may change them $allowed', async ({ actor, target, allowed }) => {
    const me = actor === 'accountable' ? ACCOUNTABLE : person('me', actor);
    const others: Record<string, OrgMember> = { self: me, accountable: ACCOUNTABLE };
    const other = others[target] ?? person('them', target);
    setup([...new Set([ACCOUNTABLE, me, other, person('dev', 'developer')])], me.userId, ['iam:UpdateMember', 'iam:RemoveMember'], true);
    const holds = other.role === 'owner' ? 'OwnerAccess' : 'AdminAccess';
    const reads = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(async (url, config) => {
      if (url === '/orgs/o1/iam/policies/') return { data: { policies: BUILT_IN } } as never;
      if (url.startsWith('/orgs/o1/iam/members/')) return { data: { attachments: [{ policy: holds, scope: '*', managed: true, denyBearing: false }] } } as never;
      return reads(url, config);
    });
    const row = within(await rowOf(other.username));
    await userEvent.click(row.getByRole('button', { name: `${allowed ? 'Edit' : 'View'} policies for ${other.username}` }));
    const panel = within(await screen.findByTestId('attachments'));
    expect(await panel.findByTestId('held-row')).toHaveTextContent(holds);
    expect(panel.queryByRole('button', { name: /^Detach/ }) !== null).toBe(allowed);
    expect(panel.queryByRole('button', { name: 'Attach' }) !== null).toBe(allowed);
    if (!allowed) expect(row.getByText((_, el) => el?.tagName === 'SPAN' && [HAND_OVER, OWNERS_ONLY].includes(el.textContent ?? ''))).toBeInTheDocument();
  });
});

describe('owner access is given and taken by an Owner only', () => {
  const BUILT_IN = ['OwnerAccess', 'AdminAccess'].map((id) => ({ id, name: id, managed: true, denyBearing: false, version: 1 }));
  async function open(actor: string, target: OrgMember, holds: string, scope: string) {
    const me = actor === 'accountable' ? ACCOUNTABLE : person('me', actor);
    setup([...new Set([ACCOUNTABLE, me, target])], me.userId, ['iam:UpdateMember', 'iam:RemoveMember'], true);
    const reads = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation(async (url, config) => {
      if (url === '/orgs/o1/iam/policies/') return { data: { policies: BUILT_IN } } as never;
      if (url.startsWith('/orgs/o1/iam/members/')) return { data: { attachments: [{ policy: holds, scope, managed: true, denyBearing: false }] } } as never;
      return reads(url, config);
    });
    await userEvent.click(within(await rowOf(target.username)).getByRole('button', { name: `Edit policies for ${target.username}` }));
    const panel = within(await screen.findByTestId('attachments'));
    await panel.findByTestId('held-row');
    return panel;
  }
  const ACTORS = [['accountable', true], ['owner', true], ['admin', false]] as const;

  test.each(ACTORS)('%s picks a policy for a Developer: owner access is offered %s', async (actor, offered) => {
    const panel = await open(actor, person('dev', 'developer'), 'AdminAccess', '*');
    await panel.findByRole('option', { name: 'AdminAccess' });
    expect(panel.queryByRole('option', { name: 'OwnerAccess' }) !== null).toBe(offered);
    expect(panel.getByRole('button', { name: 'Detach AdminAccess' })).toBeInTheDocument();
  });

  test.each(ACTORS)('%s opens a person with owner access on one project: may change them %s', async (actor, allowed) => {
    const panel = await open(actor, person('cust', 'custom'), 'OwnerAccess', 'project/p1');
    expect(panel.queryByRole('button', { name: /^Detach/ }) !== null).toBe(allowed);
    expect(panel.queryByRole('button', { name: 'Attach' }) !== null).toBe(allowed);
    expect(panel.queryByText('Only an owner can change somebody who holds owner access.') === null).toBe(allowed);
  });
});

describe('an accountable owner the list does not call an Owner', () => {
  test.each(['developer', 'custom'])('%s: an Owner can still edit their policies', async (role) => {
    const me = person('me', 'owner');
    const broken = { ...ACCOUNTABLE, role };
    setup([broken, me], me.userId, ['iam:UpdateMember', 'iam:RemoveMember'], true);
    const row = within(await rowOf(broken.username));
    expect(row.getByRole('button', { name: `Edit policies for ${broken.username}` })).toBeInTheDocument();
    expect(row.queryByRole('button', { name: `Remove ${broken.username}` })).not.toBeInTheDocument();
  });
});

describe('a custom person who holds owner access on one project', () => {
  test.each(TABLE.actors)('%s: Remove as the table says, never a role box, and a refusal shows the reason', async (actor) => {
    const me = actor === 'accountable' ? ACCOUNTABLE : person('me', actor);
    const offered = TABLE.custom.pageOffersRemove.includes(actor);
    setup([...new Set([ACCOUNTABLE, me, person('cust', 'custom')])], me.userId, offered ? ['iam:UpdateMember', 'iam:RemoveMember'] : []);
    const row = within(await rowOf('cust'));
    expect(row.queryByRole('combobox')).not.toBeInTheDocument();
    expect(row.queryByRole('button', { name: 'Remove cust' }) !== null).toBe(offered);
    if (offered && !TABLE.custom.serverRemoves.includes(actor)) {
      vi.mocked(api.delete).mockRejectedValue({ response: { status: 403, data: { error: 'only an owner can change or remove an owner' } } });
      await userEvent.click(row.getByRole('button', { name: 'Remove cust' }));
      await userEvent.click(screen.getByTestId('modal-confirm'));
      expect(await screen.findByText('only an owner can change or remove an owner')).toBeInTheDocument();
    }
  });
});

describe('yourself and the only owner', () => {
  test.each(['owner', 'admin', 'developer', 'viewer', 'custom'])('an %s has no role box or Remove on their own row, and can leave', async (role) => {
    setup([ACCOUNTABLE, person('me', role)], 'me');
    const me = within(await rowOf('me'));
    expect(me.queryByRole('combobox')).not.toBeInTheDocument();
    expect(me.queryByRole('button', { name: 'Remove me' })).not.toBeInTheDocument();
    expect(me.getByRole('button', { name: 'Leave organization' })).toBeInTheDocument();
  });

  test('the only owner can be neither lowered nor removed, by themselves', async () => {
    setup([ACCOUNTABLE, person('dev', 'developer')], 'boss');
    const boss = within(await rowOf('boss'));
    expect(boss.queryByRole('combobox')).not.toBeInTheDocument();
    expect(boss.queryByRole('button', { name: 'Remove boss' })).not.toBeInTheDocument();
    expect(boss.getByText((_, el) => el?.tagName === 'SPAN' && el.textContent === HAND_OVER)).toBeInTheDocument();
    expect(boss.queryByRole('button', { name: 'Leave organization' })).not.toBeInTheDocument();
  });
});

describe('lowering and removing another owner', () => {
  const members = [ACCOUNTABLE, person('former', 'owner')];

  test('a pick asks first: the person, the new role and what ends; nothing is sent before the click', async () => {
    setup(members, 'boss');
    const box = await boxOf('former');
    expect(box).toHaveValue('owner');
    expect(within(box).getByRole('option', { name: 'Owner' })).toBeDisabled();
    await userEvent.selectOptions(box, 'developer');
    const question = screen.getByRole('dialog', { name: 'Lower an owner' });
    expect(question).toHaveTextContent('Lower former from Owner to Developer?');
    const points = within(question).getAllByRole('listitem').map((item) => item.textContent);
    expect(points).toEqual(expect.arrayContaining([
      'Invites they sent and may no longer send will end.',
      'Service account keys they made that reach further than their new rights will be revoked.',
      'Raising them again brings neither back.',
      'Copied secret keys and database passwords keep working.',
      'Policies attached to them besides the role stay.',
    ]));
    expect(question).toHaveTextContent('Only handing the organization over to them makes them an Owner again');
    expect(question).not.toHaveTextContent('Edit policies');
    expect(box).toHaveValue('owner');
    expect(api.patch).not.toHaveBeenCalled();
    vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
    await userEvent.click(within(question).getByRole('button', { name: 'Lower to Developer' }));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/former', { role: 'developer', seenRole: 'owner' });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test('with policies on the page, the question names Edit policies as a way back', async () => {
    setup(members, 'boss', ['iam:UpdateMember'], true);
    await userEvent.selectOptions(await boxOf('former'), 'admin');
    expect(screen.getByRole('dialog')).toHaveTextContent('Only handing the organization over to them or Edit policies makes them an Owner again');
  });

  test.each(['Cancel', 'Escape'])('%s leaves the box on Owner and sends nothing', async (way) => {
    setup(members, 'boss');
    await userEvent.selectOptions(await boxOf('former'), 'viewer');
    if (way === 'Escape') await userEvent.keyboard('{Escape}');
    else await userEvent.click(screen.getByTestId('modal-cancel'));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(await boxOf('former')).toHaveValue('owner');
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('by keyboard: the question takes the focus on Cancel, and gives it back to the box', async () => {
    setup(members, 'boss');
    const box = await boxOf('former');
    box.focus();
    await userEvent.selectOptions(box, 'admin');
    expect(screen.getByTestId('modal-cancel')).toHaveFocus();
    await userEvent.keyboard('{Enter}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(box).toHaveFocus();
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('two quick clicks on the question send one change', async () => {
    setup(members, 'boss');
    vi.mocked(api.patch).mockImplementation(() => new Promise(() => {}));
    await userEvent.selectOptions(await boxOf('former'), 'viewer');
    vi.mocked(api.get).mockClear();
    await userEvent.dblClick(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    expect(api.patch).toHaveBeenCalledTimes(1);
    expect(api.get).toHaveBeenCalledTimes(1);
  });

  test('removed by somebody else while the question is open: the reason is shown and the row goes', async () => {
    const list = [...members];
    setup(list, 'boss');
    await userEvent.selectOptions(await boxOf('former'), 'viewer');
    vi.mocked(api.patch).mockImplementation(async () => {
      list.pop();
      throw { response: { status: 404, data: { error: 'member not found' } } };
    });
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByText('member not found')).toBeInTheDocument();
    await waitFor(() => expect(screen.queryByText('former', { selector: 'b' })).not.toBeInTheDocument());
  });

  test.each([
    ['is now a Viewer', person('former', 'viewer'), 'former is no longer an Owner. Nothing was sent.'],
    ['is gone', undefined, 'former is no longer in the organization. Nothing was sent.'],
  ])('somebody else acts while the question is open and the person %s: nothing is sent, the new list is shown', async (_name, now, words) => {
    const list = [...members];
    setup(list, 'boss');
    await userEvent.selectOptions(await boxOf('former'), 'admin');
    if (now) list[1] = now;
    else list.pop();
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent(words);
    expect(api.patch).not.toHaveBeenCalled();
    if (now) await waitFor(async () => expect(await boxOf('former')).toHaveValue('viewer'));
    else await waitFor(() => expect(screen.queryByText('former', { selector: 'b' })).not.toBeInTheDocument());
  });

  const UNCHECKED = 'Could not check that former is still an Owner. Nothing was sent. Try again.';

  test.each([
    ['is refused', { response: { status: 403, data: { error: 'forbidden' } } }],
    ['ends in a server error', { response: { status: 500, data: {} } }],
    ['gets no answer', new AxiosError('Network Error', 'ERR_NETWORK')],
  ])('the read before the change %s: it says that nothing was sent', async (_name, failure) => {
    setup(members, 'boss');
    await userEvent.selectOptions(await boxOf('former'), 'viewer');
    vi.mocked(api.get).mockRejectedValueOnce(failure);
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent(UNCHECKED);
    expect(api.patch).not.toHaveBeenCalled();
    expect(await boxOf('former')).toBeEnabled();
  });

  test('the read before the change hangs: the controls wait, then come back and nothing was sent', async () => {
    setup(members, 'boss');
    await userEvent.selectOptions(await boxOf('former'), 'viewer');
    let giveUp: (err: unknown) => void = () => {};
    vi.mocked(api.get).mockImplementationOnce(() => new Promise((_, reject) => { giveUp = reject; }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await boxOf('former')).toBeDisabled();
    giveUp(new AxiosError('timeout of 135000ms exceeded', 'ECONNABORTED'));
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent(UNCHECKED);
    expect(await boxOf('former')).toBeEnabled();
    expect(api.patch).not.toHaveBeenCalled();
  });

  const ENDS = [
    'Invites they sent will end.',
    'Service account keys they made will be revoked if the account has any access here.',
  ];

  test('the question for removing an Owner says that their invites and service account keys end', async () => {
    setup(members, 'boss');
    await userEvent.click(within(await rowOf('former')).getByRole('button', { name: 'Remove former' }));
    const points = within(screen.getByRole('dialog')).getAllByRole('listitem').map((item) => item.textContent);
    expect(points).toEqual(ENDS);
  });

  test('the question for removing somebody else does not', async () => {
    setup([ACCOUNTABLE, person('dev', 'developer')], 'boss');
    await userEvent.click(within(await rowOf('dev')).getByRole('button', { name: 'Remove dev' }));
    expect(within(screen.getByRole('dialog')).queryByRole('listitem')).not.toBeInTheDocument();
  });

  test('a role other than Owner is changed on the pick, with no question', async () => {
    setup([ACCOUNTABLE, person('dev', 'developer')], 'boss');
    vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
    await userEvent.selectOptions(await boxOf('dev'), 'viewer');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/dev', { role: 'viewer', seenRole: 'developer' });
  });

  test('a refusal is shown and the page reads the members, the organization and the rights again', async () => {
    const invalidate = setup(members, 'boss');
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 403, data: { error: 'only an owner can change or remove an owner' } } });
    await lower('former', 'developer');
    expect(await screen.findByText('only an owner can change or remove an owner')).toBeInTheDocument();
    for (const queryKey of [['org-members', 'o1'], ['org', 'o1'], ['org-access', 'o1']]) {
      expect(invalidate).toHaveBeenCalledWith({ queryKey });
    }
  });

  test('a server error (a full disk, say) says the role was not changed', async () => {
    setup(members, 'boss');
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 500, data: {} } });
    await lower('former', 'developer');
    expect(await screen.findByText('The server hit an error. The role was not changed.')).toBeInTheDocument();
  });

  test('while an answer is awaited nothing can be sent twice; when none comes the button is back and a text says so', async () => {
    setup(members, 'boss');
    let giveUp: (err: unknown) => void = () => {};
    vi.mocked(api.delete).mockImplementation(() => new Promise((_, reject) => { giveUp = reject; }));
    const row = within(await rowOf('former'));
    await userEvent.click(row.getByRole('button', { name: 'Remove former' }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(row.getByRole('button', { name: 'Remove former' })).toBeDisabled();
    expect(row.getByRole('combobox')).toBeDisabled();
    giveUp(new AxiosError('timeout of 135000ms exceeded', 'ECONNABORTED'));
    expect(await screen.findByText('The request took too long. It may still be running, so check before you try again.')).toBeInTheDocument();
    expect(row.getByRole('button', { name: 'Remove former' })).toBeEnabled();
    expect(row.getByRole('combobox')).toBeEnabled();
    expect(api.delete).toHaveBeenCalledTimes(1);
  });
});

describe('a change with no clear end', () => {
  const members = [ACCOUNTABLE, person('dev', 'developer')];
  const UNSURE = 'No clear answer came back. The change may have been made: look at the list before you try again.';

  test('a refusal is shown at once and the controls come back, though reading the list again hangs', async () => {
    setup(members, 'boss');
    const box = await boxOf('dev');
    vi.mocked(api.patch).mockImplementation(async () => {
      readsHang = true;
      throw { response: { status: 503, data: {} } };
    });
    await userEvent.selectOptions(box, 'viewer');
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent('The server hit an error. The role was not changed.');
    expect(box).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Remove dev' })).toBeEnabled();
  });

  test('after a change that was made the controls wait for the new list, so no old role can be picked', async () => {
    setup(members, 'boss');
    const box = await boxOf('dev');
    vi.mocked(api.patch).mockImplementation(async () => {
      readsHang = true;
      return { data: {} } as never;
    });
    await userEvent.selectOptions(box, 'viewer');
    // The members were read once when the page opened; the second read is the one after the change.
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === '/orgs/o1/members')).toHaveLength(2));
    expect(box).toBeDisabled();
  });

  test.each([
    ['a lost answer', new AxiosError('Network Error', 'ERR_NETWORK')],
    ['a 502', { response: { status: 502, data: '<html>' } }],
    ['a 504', { response: { status: 504, data: {} } }],
  ])('%s says the change may have been made, and the list is read again', async (_name, failure) => {
    const list = [...members];
    setup(list, 'boss');
    const box = await boxOf('dev');
    vi.mocked(api.patch).mockImplementation(async () => {
      list[1] = person('dev', 'viewer');
      throw failure;
    });
    await userEvent.selectOptions(box, 'viewer');
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent(UNSURE);
    await waitFor(() => expect(box).toHaveValue('viewer'));
  });

  test('a removal whose answer is lost says the same', async () => {
    setup(members, 'boss');
    vi.mocked(api.delete).mockRejectedValue(new AxiosError('Network Error', 'ERR_NETWORK'));
    await userEvent.click(within(await rowOf('dev')).getByRole('button', { name: 'Remove dev' }));
    await userEvent.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByTestId('org-action-error')).toHaveTextContent(UNSURE);
  });
});

describe('who became an Owner first changes nothing', () => {
  const second = person('second', 'owner');
  const third = person('third', 'owner');
  const sends = () => vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);

  test('a third Owner lowers the second', async () => {
    setup([ACCOUNTABLE, second, third], 'third');
    sends();
    await lower('second', 'viewer');
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/second', { role: 'viewer', seenRole: 'owner' }));
  });

  test('an Owner added later is lowered and removed by the one before', async () => {
    setup([ACCOUNTABLE, second, third], 'second');
    const row = within(await rowOf('third'));
    expect(row.getByRole('button', { name: 'Remove third' })).toBeEnabled();
    sends();
    await lower('third', 'admin');
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/third', { role: 'admin', seenRole: 'owner' }));
  });

  test('lowered, made Owner again and lowered again: the question is asked both times', async () => {
    const list = [ACCOUNTABLE, second];
    const reread = setup(list, 'boss');
    vi.mocked(api.patch).mockImplementation(async () => {
      list[1] = person('second', 'developer');
      return { data: {} } as never;
    });
    await lower('second', 'developer');
    await waitFor(async () => expect(await boxOf('second')).toHaveValue('developer'));
    // Made Owner again elsewhere (a handover), and the page reads the members again.
    list[1] = second;
    await (reread.mock.contexts[0] as QueryClient).invalidateQueries({ queryKey: ['org-members', 'o1'] });
    await waitFor(async () => expect(await boxOf('second')).toHaveValue('owner'));
    vi.mocked(api.patch).mockClear();
    await userEvent.selectOptions(await boxOf('second'), 'admin');
    expect(screen.getByRole('dialog', { name: 'Lower an owner' })).toHaveTextContent('Lower second from Owner to Admin?');
    expect(api.patch).not.toHaveBeenCalled();
  });
});
