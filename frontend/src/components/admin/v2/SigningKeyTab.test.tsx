import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { SigningKeyTab } from './SigningKeyTab';
import { api } from '../../../api/client';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const DAYS_AGO = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
const LATER = (hours: number) => new Date(Date.now() + hours * 3_600_000).toISOString();

const CURRENT_ONLY = { current: { kid: 'kid-current', at: DAYS_AGO(40) } };
const MID_ROTATION = {
  current: { kid: 'kid-current', at: DAYS_AGO(40) },
  staged: { kid: 'kid-staged', at: DAYS_AGO(0) },
  previous: { kid: 'kid-previous', at: DAYS_AGO(90) },
  retire_after: LATER(2),
  authPods: [{ pod: 'auth-0', kids: ['kid-current', 'kid-staged'] }, { pod: 'auth-1', error: 'unreachable' }],
  warnings: ['auth pod auth-2 still serves kid-old, which the ring no longer holds: it has not reloaded'],
};
const AUDIT = {
  items: [
    { id: '2', at: DAYS_AGO(0), actorEmail: 'root@x.test', action: 'signing_key.promote', details: '{"outcome":"refused","op":"promote","reason":"the staged key has not been published long enough"}' },
    { id: '1', at: DAYS_AGO(40), actorEmail: 'root@x.test', action: 'signing_key.stage', details: '{"outcome":"done","op":"stage","reason":""}' },
  ],
};

function mockServer(status: unknown, audit: unknown = AUDIT) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/admin/signing-key/status') return Promise.resolve({ data: status } as never);
    if (url === '/admin/audit/') return Promise.resolve({ data: audit } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderTab() {
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><SigningKeyTab /></QueryClientProvider>);
}

const posts = () => vi.mocked(api.post).mock.calls.map(([url]) => url);

async function confirmWith(user: ReturnType<typeof userEvent.setup>, word: string, button: RegExp) {
  await user.type(screen.getByLabelText(/to confirm/i), word);
  await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: button }));
}

describe('the signing key tab', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.post).mockResolvedValue({ data: CURRENT_ONLY } as never);
  });

  test('shows the current key id and how old it is', async () => {
    mockServer(CURRENT_ONLY);
    renderTab();
    const current = await screen.findByTestId('current-key');
    expect(current).toHaveTextContent('kid-current');
    expect(current).toHaveTextContent('40 days');
    expect(screen.queryByTestId('staged-key')).toBeNull();
    expect(screen.queryByTestId('previous-key')).toBeNull();
  });

  test('shows the staged key with when it may sign, and the previous key with until when it is accepted', async () => {
    mockServer(MID_ROTATION);
    renderTab();
    const staged = await screen.findByTestId('staged-key');
    expect(staged).toHaveTextContent('kid-staged');
    expect(staged).toHaveTextContent(/may sign from/i);
    const previous = screen.getByTestId('previous-key');
    expect(previous).toHaveTextContent('kid-previous');
    expect(previous).toHaveTextContent(/still accepted until/i);
  });

  test('lists what each auth pod serves and warns about a pod on a key the ring dropped', async () => {
    mockServer(MID_ROTATION);
    renderTab();
    const pods = await screen.findByTestId('auth-pods');
    expect(pods).toHaveTextContent('auth-0');
    expect(pods).toHaveTextContent('kid-staged');
    expect(pods).toHaveTextContent('auth-1');
    expect(screen.getByRole('alert', { name: /auth pods/i })).toHaveTextContent('auth-2 still serves kid-old');
  });

  test('offers only the step that fits: stage when nothing is staged, promote and retire when they exist', async () => {
    mockServer(CURRENT_ONLY);
    const { unmount } = render(<QueryClientProvider client={new QueryClient()}><SigningKeyTab /></QueryClientProvider>);
    expect(await screen.findByRole('button', { name: 'Stage a new key' })).toBeEnabled();
    expect(screen.queryByRole('button', { name: 'Promote staged key' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retire previous key' })).toBeNull();
    unmount();
    mockServer(MID_ROTATION);
    renderTab();
    expect(await screen.findByRole('button', { name: 'Promote staged key' })).toBeEnabled();
    expect(screen.getByRole('button', { name: 'Retire previous key' })).toBeEnabled();
    expect(screen.queryByRole('button', { name: 'Stage a new key' })).toBeNull();
  });

  test('Stage is not offered while the previous key may still have live tokens, and comes back once it cannot', async () => {
    mockServer({ current: { kid: 'kid-current', at: DAYS_AGO(1) }, previous: { kid: 'kid-previous', at: DAYS_AGO(40) }, retire_after: LATER(2) });
    const { unmount } = render(<QueryClientProvider client={new QueryClient()}><SigningKeyTab /></QueryClientProvider>);
    await screen.findByTestId('previous-key');
    expect(screen.queryByRole('button', { name: 'Stage a new key' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Retire previous key' })).toBeEnabled();
    unmount();
    mockServer({ current: { kid: 'kid-current', at: DAYS_AGO(1) }, previous: { kid: 'kid-previous', at: DAYS_AGO(40) }, retire_after: LATER(-2) });
    renderTab();
    expect(await screen.findByRole('button', { name: 'Stage a new key' })).toBeEnabled();
  });

  test('a step asks for its name to be typed, and sends nothing until it is', async () => {
    const user = userEvent.setup();
    mockServer(MID_ROTATION);
    renderTab();
    await user.click(await screen.findByRole('button', { name: 'Promote staged key' }));
    const confirm = within(screen.getByRole('dialog')).getByRole('button', { name: /^promote$/i });
    expect(confirm).toBeDisabled();
    await user.type(screen.getByLabelText(/to confirm/i), 'promot');
    expect(confirm).toBeDisabled();
    await user.type(screen.getByLabelText(/to confirm/i), 'e');
    expect(confirm).toBeEnabled();
    expect(posts()).toEqual([]);
    await user.click(confirm);
    await waitFor(() => expect(posts()).toEqual(['/admin/signing-key/promote']));
  });

  test('cancelling a step sends nothing', async () => {
    const user = userEvent.setup();
    mockServer(CURRENT_ONLY);
    renderTab();
    await user.click(await screen.findByRole('button', { name: 'Stage a new key' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(posts()).toEqual([]);
  });

  test('an emergency replacement needs the server word and says what it does', async () => {
    const user = userEvent.setup();
    mockServer(CURRENT_ONLY);
    renderTab();
    await user.click(await screen.findByRole('button', { name: /replace key now/i }));
    expect(screen.getByRole('dialog')).toHaveTextContent(/every access token stops verifying/i);
    await confirmWith(user, 'promote', /replace key/i);
    expect(posts()).toEqual([]);
    await user.clear(screen.getByLabelText(/to confirm/i));
    await confirmWith(user, 'expire-access-tokens', /replace key/i);
    await waitFor(() => expect(vi.mocked(api.post)).toHaveBeenCalledWith('/admin/signing-key/emergency', { confirm: 'expire-access-tokens' }));
  });

  test('says what happened after a step, with the new current key', async () => {
    const user = userEvent.setup();
    mockServer(CURRENT_ONLY);
    vi.mocked(api.post).mockResolvedValue({ data: { current: { kid: 'kid-new', at: DAYS_AGO(0) } } } as never);
    renderTab();
    await user.click(await screen.findByRole('button', { name: 'Stage a new key' }));
    await confirmWith(user, 'stage', /^stage$/i);
    expect(await screen.findByRole('status')).toHaveTextContent(/stage.*done/i);
    expect(screen.getByRole('status')).toHaveTextContent('kid-new');
  });

  test('a refusal is shown in the server words and the dialog closes', async () => {
    const user = userEvent.setup();
    mockServer(MID_ROTATION);
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'the staged key has not been published long enough' } } });
    renderTab();
    await user.click(await screen.findByRole('button', { name: 'Promote staged key' }));
    await confirmWith(user, 'promote', /^promote$/i);
    expect(await screen.findByRole('alert', { name: /rotation failed/i })).toHaveTextContent('the staged key has not been published long enough');
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  test('a server failure shows a fixed sentence, never what the server said', async () => {
    const user = userEvent.setup();
    mockServer(CURRENT_ONLY);
    vi.mocked(api.post).mockRejectedValue({ response: { status: 500, data: { error: 'vault at 10.0.0.9 said: token s.abc123' } } });
    renderTab();
    await user.click(await screen.findByRole('button', { name: 'Stage a new key' }));
    await confirmWith(user, 'stage', /^stage$/i);
    const failure = await screen.findByRole('alert', { name: /rotation failed/i });
    expect(failure).toHaveTextContent(/nothing is known to have changed/i);
    expect(failure).not.toHaveTextContent('10.0.0.9');
    expect(failure).not.toHaveTextContent('s.abc123');
  });

  test('a half-done rotation offers the repair, and only then', async () => {
    const user = userEvent.setup();
    mockServer(CURRENT_ONLY);
    renderTab();
    await screen.findByTestId('current-key');
    expect(screen.queryByRole('button', { name: /repair legacy/i })).toBeNull();
    vi.mocked(api.post).mockRejectedValueOnce({ response: { status: 500, data: { error: 'the ring is written but the legacy key leaves are not updated; run mirror-legacy to repair' } } });
    await user.click(screen.getByRole('button', { name: 'Stage a new key' }));
    await confirmWith(user, 'stage', /^stage$/i);
    await user.click(await screen.findByRole('button', { name: /repair legacy/i }));
    await waitFor(() => expect(posts()).toContain('/admin/signing-key/mirror-legacy'));
  });

  test('lists the recent changes from the audit log, refusals included', async () => {
    mockServer(CURRENT_ONLY);
    renderTab();
    const audit = await screen.findByTestId('signing-audit');
    await waitFor(() => expect(audit).toHaveTextContent('signing_key.promote'));
    expect(audit).toHaveTextContent('refused');
    expect(audit).toHaveTextContent('root@x.test');
    expect(audit).toHaveTextContent('signing_key.stage');
    expect(vi.mocked(api.get)).toHaveBeenCalledWith('/admin/audit/', expect.objectContaining({ params: expect.objectContaining({ action: 'signing_key.' }) }));
  });

  test('routes that are not mounted say that rotation is not available here', async () => {
    vi.mocked(api.get).mockImplementation((url: string) => (url === '/admin/signing-key/status'
      ? Promise.reject({ response: { status: 404, data: {} } })
      : Promise.resolve({ data: AUDIT } as never)));
    renderTab();
    expect(await screen.findByRole('alert', { name: /signing key status/i })).toHaveTextContent('Key rotation is not available on this install');
    expect(screen.queryByRole('button', { name: /stage a new key/i })).toBeNull();
  });

  test('the emergency text says what to check afterwards, and the intro says a staged rotation signs nobody out', async () => {
    const user = userEvent.setup();
    mockServer(CURRENT_ONLY);
    renderTab();
    expect(await screen.findByText(/staged rotation never signs anyone out/i)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /replace key now/i }));
    expect(screen.getByRole('dialog')).toHaveTextContent(/restart any pod still serving the old key/i);
    expect(screen.getByRole('dialog')).toHaveTextContent(/about 30 s/i);
  });

  test('a status that cannot be read says so without internals', async () => {
    vi.mocked(api.get).mockImplementation((url: string) => (url === '/admin/signing-key/status'
      ? Promise.reject({ response: { status: 500, data: { error: 'vault sealed at 10.0.0.9' } } })
      : Promise.resolve({ data: AUDIT } as never)));
    renderTab();
    const failure = await screen.findByRole('alert', { name: /signing key status/i });
    expect(failure).not.toHaveTextContent('10.0.0.9');
  });
});
