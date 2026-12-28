import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AxiosError } from 'axios';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import type { OrgAction, OrgMember } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

interface Table { actors: string[]; targets: string[]; mayChange: Record<string, string[]> }
// The same table the server's test reads (server-go/internal/handler/org_member_table_integration_test.go).
const TABLE: Table = JSON.parse(readFileSync(resolve(__dirname, '../../../../shared-fixtures/org-member-changes.json'), 'utf8'));

const person = (id: string, role: string): OrgMember => ({ orgId: 'o1', userId: id, role, email: `${id}@x.test`, username: id });
const ACCOUNTABLE = person('boss', 'owner');
const HAND_OVER = 'Accountable owner: hand the organization over first.';
const OWNERS_ONLY = 'Only an owner can change or remove an owner.';

function setup(members: OrgMember[], me: string, can: OrgAction[] = ['iam:UpdateMember', 'iam:RemoveMember']) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs/o1/members') return { data: members } as never;
    if (url === '/orgs/o1/invites') return { data: [] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = vi.spyOn(client, 'invalidateQueries');
  render(
    <QueryClientProvider client={client}>
      <UsersSection orgId="o1" currentUserId={me} accountableId="boss" can={(a) => can.includes(a)} showAccess={false} accessRead />
    </QueryClientProvider>,
  );
  return invalidate;
}

const rowOf = async (name: string) => (await screen.findByText(name, { selector: 'b' })).closest('tr') as HTMLElement;

beforeEach(() => {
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

describe('yourself and the only owner', () => {
  test.each(['owner', 'admin'])('an %s has no role box or Remove on their own row', async (role) => {
    setup([ACCOUNTABLE, person('me', role)], 'me');
    const me = within(await rowOf('me'));
    expect(me.queryByRole('combobox')).not.toBeInTheDocument();
    expect(me.queryByRole('button', { name: 'Remove me' })).not.toBeInTheDocument();
    expect(me.getByText('You cannot remove yourself here.')).toBeInTheDocument();
  });

  test('the only owner can be neither lowered nor removed, by themselves', async () => {
    setup([ACCOUNTABLE, person('dev', 'developer')], 'boss');
    const boss = within(await rowOf('boss'));
    expect(boss.queryByRole('combobox')).not.toBeInTheDocument();
    expect(boss.queryByRole('button', { name: 'Remove boss' })).not.toBeInTheDocument();
    expect(boss.getByText(HAND_OVER)).toBeInTheDocument();
  });
});

describe('lowering and removing another owner', () => {
  const members = [ACCOUNTABLE, person('former', 'owner')];

  test('one pick lowers them, and Owner cannot be picked back from the box', async () => {
    setup(members, 'boss');
    vi.mocked(api.patch).mockResolvedValue({ data: {} } as never);
    const box = within(await rowOf('former')).getByRole('combobox', { name: 'Role for former' });
    expect(box).toHaveValue('owner');
    expect(within(box).getByRole('option', { name: 'Owner' })).toBeDisabled();
    await userEvent.selectOptions(box, 'developer');
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/former', { role: 'developer' }));
  });

  test('a refusal is shown and the page reads the members, the organization and the rights again', async () => {
    const invalidate = setup(members, 'boss');
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 403, data: { error: 'only an owner can change or remove an owner' } } });
    await userEvent.selectOptions(within(await rowOf('former')).getByRole('combobox'), 'developer');
    expect(await screen.findByText('only an owner can change or remove an owner')).toBeInTheDocument();
    for (const queryKey of [['org-members', 'o1'], ['org', 'o1'], ['org-access', 'o1']]) {
      expect(invalidate).toHaveBeenCalledWith({ queryKey });
    }
  });

  test('a server error (a full disk, say) says the role was not changed', async () => {
    setup(members, 'boss');
    vi.mocked(api.patch).mockRejectedValue({ response: { status: 500, data: {} } });
    await userEvent.selectOptions(within(await rowOf('former')).getByRole('combobox'), 'developer');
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
