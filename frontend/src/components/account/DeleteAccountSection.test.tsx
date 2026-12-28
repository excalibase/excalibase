import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { DeleteAccountSection } from './DeleteAccountSection';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import type { DeletionPreview } from '../../api/accountDelete';
import { BLOCKED_PREVIEW, OPEN_PREVIEW, SHARED_ORG } from './deletionFixtures';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const PASSWORD = ['Acct', '9', 'pass'].join('');
const EMAIL = 'dev@test.com';
const PREVIEW_PATH = '/auth/account/deletion-preview';
const DUE = '2026-12-19T10:00:00Z';
const DELETE_BUTTON = 'Delete my account';

function Scheduled() {
  const location = useLocation();
  const state = location.state as { dueAt?: string; sessionEnded?: boolean; deleteNow?: boolean } | null;
  return <p data-testid="scheduled-page">{state?.dueAt} {state?.sessionEnded ? 'session ended' : ''} {state?.deleteNow ? 'delete now' : ''}</p>;
}

function mockGets(previews: Array<DeletionPreview | Error>, features: Record<string, boolean> = { accountdelete: true }) {
  let call = 0;
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } } as never;
    if (url === PREVIEW_PATH) {
      const next = previews[Math.min(call++, previews.length - 1)];
      if (next instanceof Error) throw next;
      return { data: next } as never;
    }
    if (url === `/orgs/${SHARED_ORG.id}/members`) {
      return { data: [
        { orgId: SHARED_ORG.id, userId: 'me', role: 'owner', email: EMAIL, username: 'dev' },
        { orgId: SHARED_ORG.id, userId: 'u-2', role: 'owner', email: 'bo@test.com', username: 'bo' },
      ] } as never;
    }
    throw new Error(`unexpected GET ${url}`);
  });
}

function renderSection(twoStepOn = false, at = '/account/security') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <Routes>
          <Route path="/account/security" element={<DeleteAccountSection twoStepOn={twoStepOn} />} />
          <Route path="/account/delete/scheduled" element={<Scheduled />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...view, client };
}

const previewCalls = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === PREVIEW_PATH).length;

describe('DeleteAccountSection', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useAuthStore.setState({ user: { id: 'me', username: 'dev', email: EMAIL, role: 'user' }, isAuthenticated: true });
  });


  test.each([
    ['/account/security#delete-account', 1],
    ['/account/security', 0],
  ])('at %s the section is brought into view %i times, once it says what it holds', async (at, times) => {
    const scrolled = vi.fn();
    Element.prototype.scrollIntoView = scrolled;
    mockGets([BLOCKED_PREVIEW]);
    renderSection(false, at);
    await screen.findByTestId('delete-blocked');
    expect(screen.getByTestId('delete-account')).toHaveAttribute('id', 'delete-account');
    expect(scrolled).toHaveBeenCalledTimes(times);
  });

  test('explains the grace, what goes and what is kept, and asks for the address before the button works', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    renderSection();
    const button = await screen.findByRole('button', { name: DELETE_BUTTON });
    const zone = screen.getByTestId('delete-account');
    expect(zone).toHaveTextContent('7 days');
    expect(zone).toHaveTextContent('Side projects');
    expect(zone).toHaveTextContent('storefront');
    expect(zone).toHaveTextContent(/audit log/i);
    expect(zone).toHaveTextContent(/abuse/i);
    expect(zone).toHaveTextContent(/credit/i);
    expect(screen.queryByLabelText('Code from the app')).not.toBeInTheDocument();

    await u.type(screen.getByLabelText('Your password'), PASSWORD);
    await u.type(screen.getByLabelText(/type your email address/i), 'dev@test.co');
    expect(button).toBeDisabled();
    await u.type(screen.getByLabelText(/type your email address/i), 'm');
    expect(button).toBeEnabled();
  });

  test('the default is the 7 days: no typed words, and the request is the one it always was', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'pending', dueAt: DUE } } as never);
    renderSection();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    expect(screen.getByTestId('delete-timing-wait')).toBeChecked();
    expect(screen.queryByLabelText(/type the words/i)).not.toBeInTheDocument();
    await u.type(screen.getByLabelText(/type your email address/i), EMAIL);
    await u.click(screen.getByRole('button', { name: DELETE_BUTTON }));
    await screen.findByTestId('scheduled-page');
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete', { password: PASSWORD, confirm: EMAIL });
  });

  test('delete now needs the address and the words, says it cannot be undone, and ends the session', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'deleting', dueAt: DUE } } as never);
    renderSection();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByTestId('delete-timing-now'));
    expect(screen.getByTestId('delete-account')).toHaveTextContent(/no way back/i);
    const button = screen.getByRole('button', { name: 'Delete my account now' });
    await u.type(screen.getByLabelText(/type your email address/i), EMAIL);
    expect(button).toBeDisabled();
    await u.type(screen.getByLabelText(/type the words/i), 'delete');
    expect(button).toBeDisabled();
    await u.type(screen.getByLabelText(/type the words/i), ' now');
    expect(button).toBeEnabled();
    await u.click(button);
    expect(await screen.findByTestId('scheduled-page')).toHaveTextContent('session ended delete now');
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete', { password: PASSWORD, confirm: EMAIL, deleteNow: true, confirmNow: 'delete now' });
  });

  test('going back to the 7 days drops what was typed for delete now', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    renderSection();
    await u.click(await screen.findByTestId('delete-timing-now'));
    await u.type(screen.getByLabelText(/type the words/i), 'delete now');
    await u.click(screen.getByTestId('delete-timing-wait'));
    await u.click(screen.getByTestId('delete-timing-now'));
    expect(screen.getByLabelText(/type the words/i)).toHaveValue('');
  });

  test('a request with the code goes to the scheduled page with its due date, which ends the session', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'pending', dueAt: DUE } } as never);
    renderSection(true);
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.type(screen.getByLabelText('Code from the app'), '123456');
    await u.type(screen.getByLabelText(/type your email address/i), ` ${EMAIL.toUpperCase()} `);
    await u.click(screen.getByRole('button', { name: DELETE_BUTTON }));

    expect(await screen.findByTestId('scheduled-page')).toHaveTextContent(`${DUE} session ended`);
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete', { password: PASSWORD, code: '123456', confirm: EMAIL.toUpperCase() });
  });

  test('a recovery code can stand in for the app code', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'pending', dueAt: DUE } } as never);
    renderSection(true);
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    await u.type(screen.getByLabelText('Recovery code'), 'AAAAA-BBBBB');
    await u.type(screen.getByLabelText(/type your email address/i), EMAIL);
    await u.click(screen.getByRole('button', { name: DELETE_BUTTON }));
    await screen.findByTestId('scheduled-page');
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete', { password: PASSWORD, recoveryCode: 'AAAAA-BBBBB', confirm: EMAIL });
  });

  test('an account with no password is told to confirm from the mailed link, and stays signed in', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    vi.mocked(api.post).mockResolvedValueOnce({ status: 202, data: { status: 'confirm_by_email' } } as never);
    renderSection();
    await u.type(await screen.findByLabelText(/type your email address/i), EMAIL);
    await u.click(screen.getByRole('button', { name: DELETE_BUTTON }));
    expect(await screen.findByTestId('delete-confirm-mailed')).toHaveTextContent(/30 minutes/);
    expect(api.post).toHaveBeenCalledWith('/auth/account/delete', { confirm: EMAIL });
    expect(useAuthStore.getState().isAuthenticated).toBe(true);
  });

  test('a refused password shows the reason and keeps the form', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW]);
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 403, data: { error: 'incorrect password' } } });
    renderSection();
    await u.type(await screen.findByLabelText('Your password'), 'nope');
    await u.type(screen.getByLabelText(/type your email address/i), EMAIL);
    await u.click(screen.getByRole('button', { name: DELETE_BUTTON }));
    expect(await screen.findByRole('alert')).toHaveTextContent('incorrect password');
    expect(screen.getByRole('button', { name: DELETE_BUTTON })).toBeInTheDocument();
    expect(useAuthStore.getState().isAuthenticated).toBe(true);
  });

  test('a shared org blocks the delete: no form, the org is named and offered a transfer', async () => {
    mockGets([BLOCKED_PREVIEW]);
    renderSection();
    const blocked = await screen.findByTestId('delete-blocked');
    expect(blocked).toHaveTextContent('Acme team');
    expect(blocked).toHaveTextContent(/2 other members/);
    // EXC-1301: the server takes any active member, not only an Owner.
    expect(blocked).toHaveTextContent('Hand each one to another active member first. That member becomes an Owner:');
    expect(within(blocked).getByTestId(`transfer-${SHARED_ORG.id}`)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: DELETE_BUTTON })).not.toBeInTheDocument();
  });

  test('a 409 naming a shared org reads the preview again, which now blocks', async () => {
    const u = userEvent.setup();
    mockGets([OPEN_PREVIEW, BLOCKED_PREVIEW]);
    vi.mocked(api.post).mockRejectedValueOnce({
      response: { status: 409, data: { error: 'transfer ownership of your shared organizations first', orgs: [SHARED_ORG] } },
    });
    renderSection();
    await u.type(await screen.findByLabelText('Your password'), PASSWORD);
    await u.type(screen.getByLabelText(/type your email address/i), EMAIL);
    await u.click(screen.getByRole('button', { name: DELETE_BUTTON }));
    expect(await screen.findByTestId('delete-blocked')).toHaveTextContent('Acme team');
    expect(previewCalls()).toBe(2);
  });

  test('protected and unscheduled projects, the last admin and a suspension each say what to do', async () => {
    const protectedProject = { id: 'p-9', name: 'billing-db', orgId: 'org-solo', status: 'ACTIVE', deletionProtection: true };
    const unscheduled = { id: 'p-8', name: 'empty-shell', orgId: 'org-solo', status: 'ACTIVE', deletionProtection: false };
    mockGets([{ ...OPEN_PREVIEW, canDelete: false, protectedProjects: [protectedProject], unscheduledProjects: [unscheduled], lastAdmin: true }]);
    renderSection();
    const blocked = await screen.findByTestId('delete-blocked');
    expect(blocked).toHaveTextContent(/deletion protection/i);
    expect(within(blocked).getByRole('link', { name: 'billing-db' })).toHaveAttribute('href', '/project/p-9/settings');
    expect(blocked).toHaveTextContent('empty-shell');
    expect(blocked).toHaveTextContent(/last platform admin/i);
  });

  test('a suspended account cannot delete itself', async () => {
    mockGets([{ ...OPEN_PREVIEW, canDelete: false, suspended: true }]);
    renderSection();
    expect(await screen.findByTestId('delete-suspended')).toHaveTextContent(/suspended/i);
    expect(screen.queryByRole('button', { name: DELETE_BUTTON })).not.toBeInTheDocument();
  });

  test('a pending deletion shows its due date and how to cancel, and no form', async () => {
    mockGets([{ ...OPEN_PREVIEW, canDelete: false, pendingDueAt: DUE }]);
    renderSection();
    const pending = await screen.findByTestId('delete-pending');
    expect(pending).toHaveTextContent(new Date(DUE).toLocaleString());
    expect(pending).toHaveTextContent(/cancel link/i);
    expect(screen.queryByRole('button', { name: DELETE_BUTTON })).not.toBeInTheDocument();
  });

  test('team keys the account made are named before they stop working', async () => {
    mockGets([{ ...OPEN_PREVIEW, teamKeys: [{ kind: 's3', id: 'k1', name: 'uploads', orgId: 'org-team' }] }]);
    renderSection();
    expect(await screen.findByTestId('delete-team-keys')).toHaveTextContent('uploads');
  });

  test('a preview that cannot be read says so', async () => {
    mockGets([new Error('down')]);
    renderSection();
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not read/i);
  });

  test('after a handover it says you stay an Owner, and links to where that is changed', async () => {
    const u = userEvent.setup();
    mockGets([BLOCKED_PREVIEW, OPEN_PREVIEW]);
    vi.mocked(api.post).mockResolvedValueOnce({ data: { status: 'transferred' } } as never);
    renderSection();
    const transfer = await screen.findByTestId(`transfer-${SHARED_ORG.id}`);
    expect(screen.queryByTestId('transfer-done')).not.toBeInTheDocument();
    await u.selectOptions(await within(transfer).findByLabelText('New owner'), 'u-2');
    await u.type(within(transfer).getByLabelText('Your password'), PASSWORD);
    await u.click(within(transfer).getByRole('button', { name: 'Transfer ownership' }));
    const done = await screen.findByTestId('transfer-done');
    expect(done).toHaveTextContent(`${SHARED_ORG.name} was handed over. You stay an Owner until another Owner changes that on the organization's Access (IAM) page, under Users.`);
    expect(within(done).getByRole('link', { name: 'Access (IAM)' })).toHaveAttribute('href', `/orgs/${SHARED_ORG.id}?tab=members`);
  });
});
