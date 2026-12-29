import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AxiosError } from 'axios';
import { MemoryRouter } from 'react-router-dom';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import type { Attachment, Policy } from '../../api/iam';
import type { OrgMember } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const person = (id: string, role: string): OrgMember => ({ orgId: 'o1', userId: id, role, email: `${id}@x.test`, username: id });
const policy = (id: string, name = id, denyBearing = false) => ({ id, name, denyBearing, managed: id.endsWith('Access'), version: 1 }) as Policy;
const held = (id: string, scope = '*'): Attachment => ({ policy: id, scope, managed: id.endsWith('Access'), denyBearing: false });

// In the server's order: the built-in ones, lowest first, so the picker starts on ViewerAccess.
const POLICIES = [
  policy('ViewerAccess'), policy('DeveloperAccess'), policy('AdminAccess'), policy('OwnerAccess'),
  policy('pol-deploy', 'deploy'), policy('pol-deny', 'no-deploys', true),
];
const MEMBERS = [person('boss', 'owner'), person('former', 'owner')];
const POLICY_PATH = '/orgs/o1/iam/members/former/policies/';

function setup(holds: Attachment[] = [held('OwnerAccess')], members: OrgMember[] = [...MEMBERS], target = 'former') {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs/o1/members') return { data: [...members] } as never;
    if (url === '/orgs/o1/iam/policies/') return { data: { policies: POLICIES } } as never;
    if (url === `/orgs/o1/iam/members/${target}/policies/`) return { data: { attachments: [...holds] } } as never;
    if (url.startsWith('/orgs/o1/iam/members/')) return { data: { attachments: [] } } as never;
    if (url === '/orgs/o1/invites') return { data: [] } as never;
    if (url === '/projects') return { data: [{ id: 'prj-a', orgId: 'o1', name: 'shop', services: [] }] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <UsersSection orgId="o1" currentUserId="boss" accountableId="boss" can={() => true} showAccess accessRead />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function openPolicies(name = 'former') {
  await userEvent.click(await screen.findByRole('button', { name: `Edit policies for ${name}` }));
  const panel = within(await screen.findByTestId('attachments'));
  await panel.findByRole('option', { name: 'OwnerAccess' });
  return panel;
}
type Panel = Awaited<ReturnType<typeof openPolicies>>;

const detach = async (panel: Panel, name: string) => userEvent.click(await panel.findByRole('button', { name: `Detach ${name}` }));
async function attach(panel: Panel, id: string) {
  await userEvent.selectOptions(panel.getByRole('combobox', { name: 'Policy' }), id);
  await userEvent.click(panel.getByRole('button', { name: 'Attach' }));
}
const pointsOf = () => within(screen.getByRole('dialog')).getAllByRole('listitem').map((item) => item.textContent);
const sent = () => [...vi.mocked(api.delete).mock.calls, ...vi.mocked(api.post).mock.calls];

const ENDS = [
  'Invites they sent and may no longer send will end.',
  'Service account keys they made that reach further than their new rights will be revoked.',
  'Copied secret keys and database passwords keep working.',
];

beforeEach(() => {
  vi.mocked(api.get).mockReset();
  vi.mocked(api.post).mockReset().mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockReset().mockResolvedValue({ data: {} } as never);
});

describe('Edit policies takes the owner right only after the question', () => {
  test('Detach of the owner policy asks, says what ends, and sends after the click and a fresh read', async () => {
    setup();
    await detach(await openPolicies(), 'OwnerAccess');
    const question = screen.getByRole('dialog', { name: 'Lower an owner' });
    expect(question).toHaveTextContent('Detach OwnerAccess from former? They stop being an Owner.');
    expect(pointsOf()).toEqual(expect.arrayContaining([...ENDS,
      'Raising them again brings neither back.',
      'Policies attached to them besides the role stay.',
      'If they hold no other policy, this takes them out of the organization, and only a new invite brings them back.',
      'The role box cannot give Owner back. Only handing the organization over to them or Edit policies makes them an Owner again.',
    ]));
    expect(screen.getByTestId('modal-cancel')).toHaveFocus();
    expect(sent()).toEqual([]);
    vi.mocked(api.get).mockClear();
    await userEvent.click(within(question).getByRole('button', { name: 'Detach' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${POLICY_PATH}OwnerAccess?scope=*&seenRole=owner`));
    expect(vi.mocked(api.get).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(api.delete).mock.invocationCallOrder[0]);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  test.each([['ViewerAccess', 'Viewer'], ['DeveloperAccess', 'Developer'], ['AdminAccess', 'Admin']])(
    'Attach of %s on the whole organization asks what the role box asks', async (id, role) => {
      setup();
      await attach(await openPolicies(), id);
      expect(screen.getByRole('dialog')).toHaveTextContent(`Lower former from Owner to ${role}?`);
      expect(pointsOf()).toEqual(expect.arrayContaining([...ENDS, 'Raising them again brings neither back.']));
      expect(sent()).toEqual([]);
      await userEvent.click(screen.getByRole('button', { name: `Lower to ${role}` }));
      await waitFor(() => expect(api.post).toHaveBeenCalledWith(POLICY_PATH, { policy: id, scope: '*', seenRole: 'owner' }));
    });

  test('Attach of a policy with a deny asks, and says that detaching it gives Owner back but nothing else', async () => {
    setup();
    await attach(await openPolicies(), 'pol-deny');
    expect(screen.getByRole('dialog')).toHaveTextContent('Attach no-deploys to former? They stop being an Owner.');
    expect(pointsOf()).toEqual(expect.arrayContaining([...ENDS, 'Detaching it again makes them an Owner again, and brings neither back.']));
    expect(sent()).toEqual([]);
    await userEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Attach' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(POLICY_PATH, { policy: 'pol-deny', scope: '*', seenRole: 'owner' }));
  });

  test('Attach of a deny for one project to an Owner asks, because it takes the whole Owner role', async () => {
    setup();
    const panel = await openPolicies();
    await userEvent.selectOptions(panel.getByRole('combobox', { name: 'Scope' }), 'project');
    await panel.findByRole('option', { name: 'shop' });
    await userEvent.selectOptions(panel.getByRole('combobox', { name: 'Project' }), 'prj-a');
    await attach(panel, 'pol-deny');
    expect(screen.getByRole('dialog')).toHaveTextContent('Attach no-deploys to former? They stop being an Owner.');
    expect(sent()).toEqual([]);
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(POLICY_PATH, { policy: 'pol-deny', scope: 'project/prj-a', seenRole: 'owner' }));
  });

  test('a deny just detached, the member list not read again yet: Detach of the owner policy asks', async () => {
    const holds = [held('OwnerAccess'), { ...held('pol-deny'), denyBearing: true }];
    setup(holds, [person('boss', 'owner'), person('former', 'custom')]);
    const panel = await openPolicies();
    await panel.findByRole('button', { name: 'Detach no-deploys' });
    const read = vi.mocked(api.get).getMockImplementation() as (url: string) => Promise<never>;
    vi.mocked(api.get).mockImplementation((url: string) => (url === '/orgs/o1/members' ? new Promise(() => {}) : read(url)));
    vi.mocked(api.delete).mockImplementationOnce(async () => {
      holds.pop();
      return { data: {} } as never;
    });
    await detach(panel, 'no-deploys');
    await waitFor(() => expect(panel.queryByRole('button', { name: 'Detach no-deploys' })).not.toBeInTheDocument());
    await detach(panel, 'OwnerAccess');
    expect(screen.getByRole('dialog')).toHaveTextContent('Detach OwnerAccess from former? They stop being an Owner.');
    expect(sent()).toHaveLength(1);
  });

  test('an old member list that does not yet say Owner still asks, from the policy they hold', async () => {
    setup([held('OwnerAccess')], [person('boss', 'owner'), person('former', 'developer')]);
    await detach(await openPolicies(), 'OwnerAccess');
    expect(screen.getByRole('dialog')).toHaveTextContent('They stop being an Owner.');
    expect(sent()).toEqual([]);
  });

  test.each(['Cancel', 'Escape'])('%s sends nothing', async (way) => {
    setup();
    await detach(await openPolicies(), 'OwnerAccess');
    if (way === 'Escape') await userEvent.keyboard('{Escape}');
    else await userEvent.click(screen.getByTestId('modal-cancel'));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(sent()).toEqual([]);
  });
});

describe('what takes no owner right is sent at once', () => {
  const developer = [person('boss', 'owner'), person('former', 'developer')];

  test.each([
    ['detaching another policy of an Owner', [held('OwnerAccess'), held('pol-deploy')], MEMBERS, (p: Panel) => detach(p, 'deploy')],
    ['detaching owner access on one project', [held('OwnerAccess', 'project/prj-a')], developer, (p: Panel) => detach(p, 'OwnerAccess')],
    ['attaching a policy with no deny to an Owner', [held('OwnerAccess')], MEMBERS, (p: Panel) => attach(p, 'pol-deploy')],
  ])('%s', async (_name, holds, members, act) => {
    setup(holds, [...members]);
    await act(await openPolicies());
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await waitFor(() => expect(sent()).toHaveLength(1));
  });

  test.each(['ViewerAccess', 'pol-deny'])('attaching %s to somebody who is not an Owner', async (id) => {
    setup([held('DeveloperAccess')], [person('boss', 'owner'), person('former', 'developer')]);
    await attach(await openPolicies(), id);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await waitFor(() => expect(sent()).toHaveLength(1));
  });
});

describe('when the change cannot go through as asked', () => {
  const error = () => screen.findByTestId('org-action-error');
  async function askToDetach() {
    await detach(await openPolicies(), 'OwnerAccess');
  }
  const confirm = () => userEvent.click(screen.getByTestId('modal-confirm'));
  const UNCHECKED = 'Could not check that former is still an Owner. Nothing was sent. Try again.';

  test.each([
    ['is now an Admin', person('former', 'admin'), 'former is no longer an Owner. Nothing was sent.'],
    ['is gone', undefined, 'former is no longer in the organization. Nothing was sent.'],
  ])('the person %s: nothing is sent', async (_name, now, words) => {
    const members = [...MEMBERS];
    setup([held('OwnerAccess')], members);
    await askToDetach();
    if (now) members[1] = now;
    else members.pop();
    await confirm();
    expect(await error()).toHaveTextContent(words);
    expect(sent()).toEqual([]);
  });

  test('the read is refused: nothing is sent', async () => {
    setup();
    await askToDetach();
    vi.mocked(api.get).mockRejectedValueOnce({ response: { status: 403, data: { error: 'forbidden' } } });
    await confirm();
    expect(await error()).toHaveTextContent(UNCHECKED);
    expect(sent()).toEqual([]);
  });

  test('the read hangs: the controls wait, then come back and nothing was sent', async () => {
    setup();
    const panel = await openPolicies();
    await detach(panel, 'OwnerAccess');
    let giveUp: (err: unknown) => void = () => {};
    vi.mocked(api.get).mockImplementationOnce(() => new Promise((_, reject) => { giveUp = reject; }));
    await confirm();
    expect(panel.getByRole('button', { name: 'Detach OwnerAccess' })).toBeDisabled();
    expect(panel.getByRole('button', { name: 'Attach' })).toBeDisabled();
    expect(screen.getByRole('combobox', { name: 'Role for former' })).toBeDisabled();
    giveUp(new AxiosError('timeout of 135000ms exceeded', 'ECONNABORTED'));
    expect(await error()).toHaveTextContent(UNCHECKED);
    expect(panel.getByRole('button', { name: 'Detach OwnerAccess' })).toBeEnabled();
    expect(sent()).toEqual([]);
  });

  test('two quick clicks on the question send one change', async () => {
    setup();
    vi.mocked(api.delete).mockImplementation(() => new Promise(() => {}));
    await askToDetach();
    await userEvent.dblClick(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(api.delete).toHaveBeenCalledTimes(1);
  });

  test.each([
    ['the accountable owner is refused by the server', { response: { status: 403, data: { error: 'transfer ownership first' } } }, 'transfer ownership first'],
    ['a full disk, say', { response: { status: 500, data: {} } }, 'The server hit an error. The policy was not detached.'],
    ['a lost answer', new AxiosError('Network Error', 'ERR_NETWORK'), 'The change may have been made'],
  ])('%s: the reason is shown and what they hold is read again', async (_name, failure, words) => {
    setup([held('OwnerAccess')], [...MEMBERS], 'boss');
    vi.mocked(api.delete).mockRejectedValue(failure);
    await detach(await openPolicies('boss'), 'OwnerAccess');
    vi.mocked(api.get).mockClear();
    await confirm();
    expect(await error()).toHaveTextContent(words);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs/o1/iam/members/boss/policies/'));
  });

  test('what they hold cannot be read: an attach that lowers an Owner still asks', async () => {
    setup();
    const read = vi.mocked(api.get).getMockImplementation() as (url: string) => Promise<never>;
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === POLICY_PATH) throw { response: { status: 500, data: {} } };
      return read(url);
    });
    await attach(await openPolicies(), 'ViewerAccess');
    expect(screen.getByRole('dialog')).toHaveTextContent('Lower former from Owner to Viewer?');
    expect(sent()).toEqual([]);
  });

  test('an attach that the server refuses says so', async () => {
    setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 500, data: {} } });
    await attach(await openPolicies(), 'ViewerAccess');
    await confirm();
    expect(await error()).toHaveTextContent('The server hit an error. The policy was not attached.');
  });
});
