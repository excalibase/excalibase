import { useHeldSecret } from '../stores/held-secret';
import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ResetPasswordButton } from './ResetPasswordButton';
import { api } from '../api/client';
import type { StaleReplica } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
vi.mock('../hooks/useProjectRole', async (original) => ({ ...(await original() as object), useProjectRole: () => ({ canAdmin: true, canDevelop: true, role: 'admin', isLoading: false, failed: false }) }));

const GENERATED = 'Gen3rated-Pass-9x2Kq';
const READER = 'Re4der-Pass-7w3Zp';
const CHOSEN = 'my chosen passphrase here';

function mockApi(staleReplicas?: StaleReplica[], replicasUnchecked?: boolean, extra: Record<string, unknown> = {}) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features: {} } } as never;
    if (url === '/provision/p-1/credentials') {
      return { data: { projectId: 'p-1', host: 'h', port: 5432, databaseName: 'appdb', username: 'app', sslMode: 'require', connectionUrl: 'postgresql://app:<password>@h:5432/appdb' } } as never;
    }
    return { data: [] } as never;
  });
  vi.mocked(api.post).mockImplementation(async (_url: string, body?: unknown) => ({
    data: { projectId: 'p-1', password: (body as { password?: string } | undefined)?.password ?? GENERATED, staleReplicas, replicasUnchecked, ...extra },
  }) as never);
}

function renderButton() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <ResetPasswordButton projectId="p-1" />
    </QueryClientProvider>,
  );
}

describe('ResetPasswordButton', () => {
  beforeEach(() => { vi.clearAllMocks(); mockApi(); });

  test('a blank reset sends no body and shows the generated password once', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(api.post).toHaveBeenCalledWith('/provision/p-1/credentials/rotate');
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(GENERATED);
    await user.click(screen.getByRole('button', { name: /i've saved it/i }));
    await user.click(screen.getByRole('button', { name: 'Close anyway' }));
    expect(document.body.innerHTML).not.toContain(GENERATED);
  });

  test('a project with a read-only login is shown its new password too, once, and it is gone after saving', async () => {
    const user = userEvent.setup();
    mockApi(undefined, undefined, { readerUsername: 'excalibase_reader', readerPassword: READER });
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(GENERATED);
    expect(screen.getByTestId('reset-reader-username')).toHaveTextContent('excalibase_reader');
    expect(screen.getByTestId('reset-reader-password')).toHaveTextContent(READER);
    expect(useHeldSecret.getState().holders).toContain('reset-password');
    expect(screen.getByTestId('reset-reader-block')).toHaveTextContent(/will not be shown again/i);
    await user.click(screen.getByRole('button', { name: /i've saved it/i }));
    await user.click(screen.getByRole('button', { name: 'Close anyway' }));
    expect(document.body.innerHTML).not.toContain(READER);
  });

  test('a project with no read-only login shows no reader block', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(GENERATED);
    expect(screen.queryByTestId('reset-reader-block')).toBeNull();
  });

  test('a chosen password is sent and shown back', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.type(screen.getByLabelText(/new password/i), CHOSEN);
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(api.post).toHaveBeenCalledWith('/provision/p-1/credentials/rotate', { password: CHOSEN });
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(CHOSEN);
  });

  test('a weak password is refused before anything is sent', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.type(screen.getByLabelText(/new password/i), 'short');
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(screen.getByRole('alert')).toHaveTextContent(/at least 16/i);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('the server refusal is shown', async () => {
    const user = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ message: 'x', response: { status: 400, data: { error: 'password is too weak' } } });
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(await screen.findByRole('alert')).toHaveTextContent('password is too weak');
  });

  test('the dialog says every login of the project changes, the read-only one included', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    expect(screen.getByRole('dialog')).toHaveTextContent(/read-only/i);
  });

  test('a rotation that left no replica stale shows no warning', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    await screen.findByTestId('otp-password');
    expect(screen.queryByTestId('stale-replicas')).not.toBeInTheDocument();
  });

  test('replicas whose saved read-only login could not be replaced are named, before and after the password is saved', async () => {
    mockApi([{ replicaId: 'proj-rep-1', reason: 'refile_failed' }, { replicaId: 'proj-rep-2', reason: 'replay_timeout' }]);
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    await screen.findByTestId('otp-password');
    const warning = screen.getByTestId('stale-replicas');
    expect(warning).toHaveAttribute('role', 'alert');
    expect(warning).toHaveTextContent('proj-rep-1');
    expect(warning).toHaveTextContent('proj-rep-2');
    expect(warning).toHaveTextContent(/not fully updated/i);
    expect(warning).toHaveTextContent(/next rotation/i);
    const [saved, late] = Array.from(warning.querySelectorAll('li'));
    expect(saved).toHaveTextContent(/could not be saved.*still has the old password/i);
    expect(late).toHaveTextContent(/had not caught up.*sessions opened with the old password/i);
    expect(late).not.toHaveTextContent(/still has the old password/i);
    await user.click(screen.getByRole('button', { name: /i've saved it/i }));
    await user.click(screen.getByRole('button', { name: 'Close anyway' }));
    expect(screen.getByTestId('stale-replicas')).toHaveTextContent('proj-rep-2');
    await user.click(screen.getByRole('button', { name: /dismiss/i }));
    expect(screen.queryByTestId('stale-replicas')).not.toBeInTheDocument();
  });

  test('replicas that could not be listed are said, with no list', async () => {
    mockApi(undefined, true);
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    await screen.findByTestId('otp-password');
    const warning = screen.getByTestId('stale-replicas');
    expect(warning).toHaveTextContent(/could not be checked/i);
    expect(warning.querySelector('li')).toBeNull();
  });

  test('a copy still catching up: the reset shows its password and says the old connections close when it is ready', async () => {
    mockApi(undefined, undefined, { copiesCatchingUp: 1 });
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(GENERATED);
    expect(screen.getByTestId('old-sessions')).toHaveTextContent(/still catching up/i);
    expect(screen.getByTestId('old-sessions')).toHaveTextContent(/closed as soon as it is ready/i);
    await user.click(screen.getByRole('button', { name: /i've saved it/i }));
    await user.click(screen.getByRole('button', { name: 'Close anyway' }));
    expect(screen.getByTestId('old-sessions')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /dismiss/i }));
    expect(screen.queryByTestId('old-sessions')).not.toBeInTheDocument();
  });

  test('old sessions that could not be closed are said, with the new password still shown', async () => {
    mockApi(undefined, undefined, { oldSessionsOpen: true });
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    expect(await screen.findByTestId('otp-password')).toHaveTextContent(GENERATED);
    expect(screen.getByTestId('old-sessions')).toHaveTextContent(/could not all be closed/i);
  });

  test('a clean reset shows no notice', async () => {
    const user = userEvent.setup();
    renderButton();
    await user.click(await screen.findByRole('button', { name: /reset password/i }));
    await user.click(screen.getByRole('button', { name: /^reset$/i }));
    await screen.findByTestId('otp-password');
    expect(screen.queryByTestId('old-sessions')).not.toBeInTheDocument();
  });
});
