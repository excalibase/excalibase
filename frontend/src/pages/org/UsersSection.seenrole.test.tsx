import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { UsersSection } from './UsersSection';
import { api } from '../../api/client';
import type { OrgMember } from '../../api/orgs';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const MOVED = "this person's role is no longer the one you saw, so nothing was changed; look at the member list and try again";
const refused = { response: { status: 409, data: { error: MOVED } } };
const person = (id: string, role: string): OrgMember => ({ orgId: 'o1', userId: id, role, email: `${id}@x.test`, username: id });
const POLICIES = [
  { id: 'AdminAccess', name: 'AdminAccess', managed: true, denyBearing: false },
  { id: 'ViewerAccess', name: 'ViewerAccess', managed: true, denyBearing: false },
];
const POLICY_PATH = '/orgs/o1/iam/members/them/policies/';

// What the server holds now; a test moves it while the page still shows the old role.
let role = 'admin';

function setup(showAccess = false) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/orgs/o1/members') return { data: [person('me', 'owner'), person('them', role)] } as never;
    if (url === '/orgs/o1/invites') return { data: [] } as never;
    if (url.startsWith('/orgs/o1/iam/policies')) return { data: { policies: POLICIES } } as never;
    if (url === POLICY_PATH) return { data: { attachments: [{ policy: 'ViewerAccess', scope: '*', managed: true, denyBearing: false }] } } as never;
    if (url.startsWith('/orgs/o1/iam/')) return { data: { attachments: [] } } as never;
    throw new Error(`unexpected GET ${url}`);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <UsersSection orgId="o1" currentUserId="me" accountableId="me" can={() => true} showAccess={showAccess} accessRead />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const box = async () => (await screen.findByRole('combobox', { name: 'Role for them' })) as HTMLSelectElement;
const refusal = async () => expect(await screen.findByTestId('org-action-error')).toHaveTextContent(MOVED);

beforeEach(() => {
  role = 'admin';
  vi.mocked(api.patch).mockReset().mockResolvedValue({ data: {} } as never);
  vi.mocked(api.post).mockReset().mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockReset().mockResolvedValue({ data: {} } as never);
});

describe('a change sends the role the page showed', () => {
  test.each([['admin', 'viewer'], ['viewer', 'admin'], ['developer', 'viewer'], ['viewer', 'developer']])('%s to %s', async (seen, to) => {
    role = seen;
    setup();
    await userEvent.selectOptions(await box(), to);
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/them', { role: to, seenRole: seen }));
  });

  test('refused: the sentence is shown and the box shows the new role', async () => {
    setup();
    const shown = await box();
    vi.mocked(api.patch).mockImplementation(async () => { role = 'viewer'; throw refused; });
    await userEvent.selectOptions(shown, 'developer');
    await refusal();
    await waitFor(async () => expect((await box()).value).toBe('viewer'));
  });

  test('lowering an Owner says Owner was seen', async () => {
    role = 'owner';
    setup();
    await userEvent.selectOptions(await box(), 'viewer');
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith('/orgs/o1/members/them', { role: 'viewer', seenRole: 'owner' }));
  });

  test('removing: the role at the question is sent, and a refusal shows the new list', async () => {
    setup();
    await userEvent.click(await screen.findByRole('button', { name: 'Remove them' }));
    vi.mocked(api.delete).mockImplementation(async () => { role = 'viewer'; throw refused; });
    await userEvent.click(screen.getByTestId('modal-confirm'));
    await refusal();
    expect(api.delete).toHaveBeenCalledWith('/orgs/o1/members/them', { params: { seenRole: 'admin' } });
    await waitFor(async () => expect((await box()).value).toBe('viewer'));
  });
});

describe('Edit policies', () => {
  const open = async () => {
    setup(true);
    await userEvent.click(await screen.findByRole('button', { name: 'Edit policies for them' }));
    const panel = await screen.findByTestId('attachments');
    await within(panel).findByRole('button', { name: 'Detach ViewerAccess' });
    return panel;
  };

  test.each(['attach', 'detach'])('a refused %s sends the seen role and reads the members again', async (verb) => {
    const panel = await open();
    const call = verb === 'attach' ? vi.mocked(api.post) : vi.mocked(api.delete);
    call.mockImplementation(async () => { role = 'developer'; throw refused; });
    await userEvent.click(within(panel).getByRole('button', { name: verb === 'attach' ? 'Attach' : 'Detach ViewerAccess' }));
    expect(await within(panel).findByRole('alert')).toHaveTextContent(MOVED);
    if (verb === 'attach') expect(api.post).toHaveBeenCalledWith(POLICY_PATH, { policy: 'AdminAccess', scope: '*', seenRole: 'admin' });
    else expect(api.delete).toHaveBeenCalledWith(`${POLICY_PATH}ViewerAccess?scope=*&seenRole=admin`);
    await waitFor(async () => expect((await box()).value).toBe('developer'));
  });

  // A person with a deny stays custom in the list whatever org-wide policy somebody else gives them.
  test.each(['attach', 'detach'])('%s for a custom person names the org-wide policy the page showed', async (verb) => {
    role = 'custom';
    const panel = await open();
    await userEvent.click(within(panel).getByRole('button', { name: verb === 'attach' ? 'Attach' : 'Detach ViewerAccess' }));
    if (verb === 'attach') await waitFor(() => expect(api.post).toHaveBeenCalledWith(POLICY_PATH, { policy: 'AdminAccess', scope: '*', seenRole: 'custom:ViewerAccess' }));
    else await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${POLICY_PATH}ViewerAccess?scope=*&seenRole=custom%3AViewerAccess`));
  });
});
