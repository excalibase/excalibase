import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccessKeysPage } from './AccessKeysPage';
import { api } from '../api/client';
import { csvCell, newKeyCsv } from '../api/accessKeysCsv';
import { toIssuedKey } from '../api/accessKeys';
import type { AccessToken } from '../api/accessTokens';
import { KeyTable } from '../components/accesskeys/KeyTable';
import { NewKeyNotice } from '../components/accesskeys/NewKeyNotice';

vi.mock('../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() },
}));

const TOKENS_PATH = '/auth/tokens';
const SECRET = 'S3cretValue_abcdefghijklmnopqrstuvwxyz0123456';
const FUTURE = '2099-01-01T00:00:00Z';

const listed = [
  {
    id: 'EXCKAAAA1111BBBB',
    accessKeyId: 'EXCKAAAA1111BBBB',
    tokenPrefix: 'EXCKAAAA1111BBBB',
    name: 'ci deploy',
    scopes: 'read',
    projectId: 'proj-1',
    createdAt: '2026-09-27T01:00:00Z',
    expiresAt: FUTURE,
    lastUsed: '2026-10-01T08:00:00Z',
  },
  {
    id: 'EXCKCCCC2222DDDD',
    accessKeyId: 'EXCKCCCC2222DDDD',
    tokenPrefix: 'EXCKCCCC2222DDDD',
    name: 'old laptop',
    scopes: 'read,write',
    createdAt: '2026-09-01T01:00:00Z',
    expiresAt: '2020-01-01T00:00:00Z',
  },
  { id: 'hash-legacy', tokenPrefix: 'excb_9f8e7d6', name: 'legacy script', scopes: '', createdAt: '2026-08-01T01:00:00Z' },
];

const createdKey = {
  token: `EXCKNEWNEWNEW0001.${SECRET}`,
  accessKeyId: 'EXCKNEWNEWNEW0001',
  secretAccessKey: SECRET,
  prefix: 'EXCKNEWNEWNEW0001',
  name: 'storefront seed',
  scopes: 'read',
  expiresAt: FUTURE,
};

function mockGets(features: Record<string, boolean> = { accesskeys: true }, tokens: unknown = listed) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode: 'cloud', features } } as never;
    if (url === TOKENS_PATH) return { data: tokens } as never;
    if (url === '/provision') return { data: [{ projectId: 'proj-1', projectName: 'storefront', orgId: 'org-mine' }] } as never;
    if (url === '/orgs') return { data: [{ id: 'org-mine', name: 'Mine', slug: 'mine', tier: 'FREE', ownerId: 'u' }] } as never;
    throw new Error(`unexpected GET ${url}`);
  });
}

let client: QueryClient;
function renderPage() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <AccessKeysPage />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

function failWith(status: number, error: string, headers: Record<string, string> = {}) {
  return { response: { status, data: { error }, headers } };
}

async function createKey(u: ReturnType<typeof userEvent.setup>, name = 'storefront seed') {
  await u.type(screen.getByLabelText('Key name'), name);
  await u.click(screen.getByRole('button', { name: /create access key/i }));
}

describe('Access keys page, flag off', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockGets({});
  });

  test('is the page it is today, with no key controls', async () => {
    renderPage();
    expect(await screen.findByRole('button', { name: /create token/i })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: /access tokens/i })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /create access key/i })).not.toBeInTheDocument();
    expect(screen.queryByText(/key id/i)).not.toBeInTheDocument();
  });

  test('an unreachable config also leaves today\'s page', async () => {
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === '/config') throw new Error('down');
      if (url === TOKENS_PATH) return { data: [] } as never;
      return { data: [] } as never;
    });
    renderPage();
    expect(await screen.findByRole('button', { name: /create token/i })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /create access key/i })).not.toBeInTheDocument();
  });
});

describe('Access keys page', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    sessionStorage.clear();
    mockGets();
  });

  test('lists key ID, name, created, last used, expiry and status', async () => {
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    expect(row).toHaveTextContent('EXCKAAAA1111BBBB');
    expect(row).toHaveTextContent('ci deploy');
    expect(within(row).getByTestId('key-created')).toHaveTextContent('2026');
    expect(within(row).getByTestId('key-last-used')).toHaveTextContent('2026');
    expect(within(row).getByTestId('key-expires')).toHaveTextContent('2099');
    expect(within(row).getByTestId('key-status')).toHaveTextContent('Active');
    const old = screen.getByTestId('access-key-EXCKCCCC2222DDDD');
    expect(within(old).getByTestId('key-status')).toHaveTextContent('Expired');
    expect(within(old).getByTestId('key-last-used')).toHaveTextContent('Never');
  });

  test('a key about to expire reads as ending soon', async () => {
    const soon = new Date(Date.now() + 20 * 60_000).toISOString();
    mockGets({ accesskeys: true }, [{ ...listed[0], expiresAt: soon }]);
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    expect(within(row).getByTestId('key-status')).toHaveTextContent(/ending soon/i);
  });

  test('says how many of the two active keys are held, and lists a legacy token without a key ID', async () => {
    renderPage();
    expect(await screen.findByText(/1 of 2 active access keys/i)).toBeInTheDocument();
    const legacy = screen.getByTestId('access-key-hash-legacy');
    expect(legacy).toHaveTextContent('legacy script');
    expect(legacy).toHaveTextContent(/legacy token/i);
    expect(within(legacy).queryByRole('button', { name: /rotate/i })).not.toBeInTheDocument();
  });

  test('creating sends the request, shows the key ID and secret once, then forgets them', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: createdKey } as never);
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.selectOptions(screen.getByLabelText('Project'), 'proj-1');
    await u.selectOptions(screen.getByLabelText('Expires'), '30d');
    await createKey(u, '  storefront seed ');

    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(TOKENS_PATH, {
        name: 'storefront seed', scopes: ['read'], expiresIn: '30d', projectId: 'proj-1',
      }),
    );
    const shown = await screen.findByTestId('new-access-key');
    expect(shown).toHaveTextContent('EXCKNEWNEWNEW0001');
    expect(shown).toHaveTextContent(SECRET);
    expect(shown).toHaveTextContent(/will not be shown again/i);
    expect(shown).toHaveFocus();

    expect(JSON.stringify({ ...localStorage })).not.toContain(SECRET);
    expect(JSON.stringify({ ...sessionStorage })).not.toContain(SECRET);
    expect(globalThis.location.href).not.toContain(SECRET);
    expect(JSON.stringify(client.getQueryCache().getAll().map((q) => q.state.data))).not.toContain(SECRET);
    expect(client.getMutationCache().getAll().some((m) => JSON.stringify(m.state.data ?? null).includes(SECRET))).toBe(false);

    await u.click(within(shown).getByRole('button', { name: /i have saved it/i }));
    expect(screen.queryByText(SECRET)).not.toBeInTheDocument();
    expect(screen.queryByTestId('new-access-key')).not.toBeInTheDocument();
    expect(screen.getByLabelText('Key name')).toHaveFocus();
  });

  test('the form offers no "never expires" choice', async () => {
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    const labels = within(screen.getByLabelText('Expires')).getAllByRole('option').map((o) => o.textContent);
    expect(labels.join()).not.toMatch(/no expiry|never/i);
  });

  test('a name is required before anything is sent', async () => {
    const u = userEvent.setup();
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(screen.getByRole('button', { name: /create access key/i }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/give the key a name/i);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('copy puts the secret on the clipboard and says so', async () => {
    const u = userEvent.setup();
    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    vi.mocked(api.post).mockResolvedValue({ data: createdKey } as never);
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await createKey(u);
    const shown = await screen.findByTestId('new-access-key');
    await u.click(within(shown).getByRole('button', { name: /copy secret/i }));
    expect(writeText).toHaveBeenCalledWith(SECRET);
    expect(await within(shown).findByText(/secret copied/i)).toBeInTheDocument();
  });

  test('a refused clipboard says so', async () => {
    const u = userEvent.setup();
    Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockRejectedValue(new Error('no')) }, configurable: true });
    vi.mocked(api.post).mockResolvedValue({ data: createdKey } as never);
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await createKey(u);
    const shown = await screen.findByTestId('new-access-key');
    await u.click(within(shown).getByRole('button', { name: /copy secret/i }));
    expect(await within(shown).findByText(/copy it by hand/i)).toBeInTheDocument();
  });

  test('download CSV saves the key ID and secret, with a formula-looking name made safe', async () => {
    const u = userEvent.setup();
    let saved: Blob | undefined;
    const create = vi.fn((blob: Blob) => { saved = blob; return 'blob:test'; });
    const revoke = vi.fn();
    Object.assign(URL, { createObjectURL: create, revokeObjectURL: revoke });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    vi.mocked(api.post).mockResolvedValue({ data: { ...createdKey, name: '=HYPERLINK("http://x","y")' } } as never);
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await createKey(u, '=HYPERLINK("http://x","y")');
    const shown = await screen.findByTestId('new-access-key');
    await u.click(within(shown).getByRole('button', { name: /download csv/i }));

    expect(create).toHaveBeenCalledTimes(1);
    expect(click.mock.contexts[0]).toHaveProperty('download', 'excalibase-access-key-EXCKNEWNEWNEW0001.csv');
    click.mockRestore();
    expect(revoke).toHaveBeenCalledWith('blob:test');
    const text = await saved!.text();
    const [header, line] = text.trim().split('\r\n');
    expect(header).toBe('"Access key ID","Secret access key","Name","Expires","Bearer token"');
    expect(line).toContain('"EXCKNEWNEWNEW0001"');
    expect(line).toContain(`"${SECRET}"`);
    expect(line).toContain(`"EXCKNEWNEWNEW0001.${SECRET}"`);
    expect(line).toContain(`"'=HYPERLINK(""http://x"",""y"")"`);
  });

  test('a 409 at the limit says to revoke a key first', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(failWith(409, 'you already hold 2 active access keys: revoke one, then create another'));
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await createKey(u);
    expect(await screen.findByRole('alert')).toHaveTextContent(/already hold 2 active access keys: revoke one/i);
    expect(screen.queryByTestId('new-access-key')).not.toBeInTheDocument();
  });

  test('a 429 says to wait, and gives the wait the server names', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(failWith(429, 'rate limit exceeded', { 'retry-after': '30' }));
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await createKey(u);
    expect(await screen.findByRole('alert')).toHaveTextContent(/too many requests.*30 seconds/i);
  });

  test('a 503 says access keys are unavailable', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(failWith(503, 'access keys are unavailable on this platform'));
    renderPage();
    await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await createKey(u);
    expect(await screen.findByRole('alert')).toHaveTextContent(/unavailable/i);
  });

  test('rotating with no grace sends graceSeconds 0 and shows the new secret once', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: { ...createdKey, previousExpiresAt: null } } as never);
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /rotate/i }));
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveTextContent('ci deploy');
    expect(dialog).toHaveTextContent('EXCKAAAA1111BBBB');
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${TOKENS_PATH}/EXCKAAAA1111BBBB/rotate`, { graceSeconds: 0 }));
    const shown = await screen.findByTestId('new-access-key');
    expect(shown).toHaveTextContent(SECRET);
    await u.click(within(shown).getByRole('button', { name: /i have saved it/i }));
    expect(screen.queryByText(SECRET)).not.toBeInTheDocument();
  });

  test('rotating with a grace keeps the old key for the chosen time', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: createdKey } as never);
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /rotate/i }));
    await u.click(screen.getByRole('radio', { name: /keep the old key for 1 hour/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(`${TOKENS_PATH}/EXCKAAAA1111BBBB/rotate`, { graceSeconds: 3600 }));
  });

  test('a 409 on rotate for a key about to expire says to create a new one', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(failWith(409, 'this key is about to expire; create a new one'));
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /rotate/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/about to expire; create a new one/i);
    expect(screen.queryByTestId('new-access-key')).not.toBeInTheDocument();
  });

  test('a 409 on rotate with grace over the limit says to rotate with no grace', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue(failWith(409, 'you hold too many access keys to keep the old key during a grace period: rotate with no grace, or wait'));
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /rotate/i }));
    await u.click(screen.getByRole('radio', { name: /15 minutes/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/rotate with no grace/i);
  });

  test('a 429 and a 503 on rotate read plainly', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValueOnce(failWith(429, 'rate limit exceeded')).mockRejectedValueOnce(failWith(503, 'x'));
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /rotate/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/too many requests/i);
    await u.click(within(row).getByRole('button', { name: /rotate/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent(/unavailable/i));
  });

  test('revoke names the key and its ID, cancel sends nothing, confirm deletes by key ID', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockResolvedValue({ data: { status: 'revoked' } } as never);
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /revoke/i }));
    const modal = screen.getByTestId('confirm-modal');
    expect(modal).toHaveTextContent('ci deploy');
    expect(modal).toHaveTextContent('EXCKAAAA1111BBBB');
    await u.click(screen.getByTestId('modal-cancel'));
    expect(api.delete).not.toHaveBeenCalled();

    await u.click(within(row).getByRole('button', { name: /revoke/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${TOKENS_PATH}/EXCKAAAA1111BBBB`));
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.filter(([url]) => url === TOKENS_PATH).length).toBeGreaterThan(1));
  });

  test('a failed revoke shows why', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue(failWith(403, 'a key narrowed by a policy may not mint, rotate or revoke keys'));
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    await u.click(within(row).getByRole('button', { name: /revoke/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/may not mint, rotate or revoke/i);
  });

  test('the row buttons say which key they act on', async () => {
    renderPage();
    const row = await screen.findByTestId('access-key-EXCKAAAA1111BBBB');
    expect(within(row).getByRole('button', { name: /rotate ci deploy/i })).toBeInTheDocument();
    expect(within(row).getByRole('button', { name: /revoke ci deploy/i })).toBeInTheDocument();
  });

  test('a list that cannot load says so', async () => {
    vi.mocked(api.get).mockImplementation(async (url: string) => {
      if (url === '/config') return { data: { deploymentMode: 'cloud', features: { accesskeys: true } } } as never;
      if (url === TOKENS_PATH) throw failWith(500, 'failed to list tokens');
      return { data: [] } as never;
    });
    renderPage();
    expect(await screen.findByText('failed to list tokens')).toBeInTheDocument();
  });
});

describe('CSV cells', () => {
  test.each(['=1+1', '+1', '-1', '@SUM(A1)', '\tx', '\rx', ' =1+1'])('%j is made text, not a formula', (value) => {
    expect(csvCell(value).startsWith(`"'`)).toBe(true);
  });

  test('quotes are doubled and plain text is untouched', () => {
    expect(csvCell('say "hi", ok')).toBe('"say ""hi"", ok"');
  });

  test('the secret is written exactly as issued, even when it starts with a dash', () => {
    const csv = newKeyCsv({ keyId: 'EXCKX', secret: '-abc_DEF', bearer: 'EXCKX.-abc_DEF', name: 'n', expiresAt: null });
    expect(csv).toContain('"EXCKX.-abc_DEF"');
    expect(csv).toContain('"-abc_DEF"');
  });
});

describe('A newly issued credential', () => {
  const issued = { id: 'x', name: 'ci', prefix: 'excb_old', token: 'excb_old_one', scopes: '' };

  test('an access key is sent as its ID and secret', () => {
    const key = toIssuedKey({ ...issued, accessKeyId: 'EXCKX', secretAccessKey: '-abc' });
    expect(key).toMatchObject({ keyId: 'EXCKX', secret: '-abc', bearer: 'EXCKX.-abc', isLegacy: false });
  });

  test('a legacy token is sent on its own', () => {
    const token = toIssuedKey(issued);
    expect(token).toMatchObject({ secret: 'excb_old_one', bearer: 'excb_old_one', isLegacy: true });
    render(<NewKeyNotice issued={token} onDone={() => {}} />);
    expect(screen.getByText(/^Authorization: Bearer/)).toHaveTextContent('Authorization: Bearer <secret>');
  });
});

describe('Rotate', () => {
  test.each([['in its last hour', 30 * 60_000, 0], ['expired', -60_000, 0], ['active', 24 * 3_600_000, 1]])(
    'a key that is %s', (_name, left, buttons) => {
      const token = { id: 'k', accessKeyId: 'EXCKX', tokenPrefix: 'EXCKX', name: 'ci', scopes: '', createdAt: '2026-08-01T01:00:00Z', expiresAt: new Date(Date.now() + left).toISOString() };
      render(<KeyTable tokens={[token as AccessToken]} policyName={() => undefined} projectName={(id) => id} onRotate={() => {}} onRevoke={() => {}} />);
      expect(screen.queryAllByRole('button', { name: /rotate/i })).toHaveLength(buttons);
    });
});

describe('Access keys page, studio_v2', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  test('serves the board layout, with a dialog instead of the inline form', async () => {
    mockGets({ accesskeys: true, studio_v2: true });
    renderPage();
    expect(await screen.findByTestId('access-keys-page')).toBeInTheDocument();
    expect(await screen.findByText('EXCKAAAA1111BBBB')).toBeInTheDocument();
    expect(screen.queryByLabelText('Key name')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create access key' })).toBeInTheDocument();
  });

  test('without the access keys feature it is still the token page', async () => {
    mockGets({ studio_v2: true });
    renderPage();
    expect(await screen.findByRole('button', { name: /create token/i })).toBeInTheDocument();
    expect(screen.queryByTestId('access-keys-page')).not.toBeInTheDocument();
  });
});
