import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import axios, { AxiosError, type AxiosRequestConfig } from 'axios';
import { api } from '../../../api/client';
import { useAuthStore } from '../../../stores/auth-store';
import { FunctionsPanel } from './FunctionsPanel';
import { FunctionDetail } from './functions/FunctionDetail';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const fn = (id: string, extra: Record<string, unknown> = {}) => ({
  id, projectId: 'p1', name: `Fn ${id}`, files: [{ path: 'index.ts', content: 'x' }], active: true, version: 3,
  createdAt: '2026-10-01T00:00:00Z', updatedAt: '2026-10-02T00:00:00Z', ...extra,
});

interface World {
  functions?: unknown[];
  secrets?: unknown[];
  logs?: unknown[];
  runtime?: unknown;
  apiUrl?: string;
  role?: string;
  orgsGate?: Promise<void>;
}
let world: World = {};

function route(url: string) {
  const ok = (data: unknown) => Promise.resolve({ data });
  if (url === '/orgs' && world.orgsGate) return world.orgsGate.then(() => ({ data: [{ id: 'org-1', name: 'Acme', role: world.role ?? 'owner' }] }));
  if (url === '/orgs') return ok([{ id: 'org-1', name: 'Acme', role: world.role ?? 'owner' }]);
  if (url === '/config') return ok({ deploymentMode: 'cloud', features: {}, ...(world.apiUrl ? { apiUrl: world.apiUrl } : {}) });
  if (url === '/provision/p1') return ok({ projectId: 'p1', orgId: 'org-1' });
  if (url.endsWith('/functions')) return ok(world.functions ?? []);
  if (url.endsWith('/functions/runtime/status')) return ok(world.runtime ?? { status: 'healthy', healthy: true });
  if (url.endsWith('/functions/secrets')) return ok(world.secrets ?? []);
  if (url.endsWith('/logs')) return ok({ logs: world.logs ?? [] });
  if (url.endsWith('/functions/egress') || url.includes('egress')) return ok({ hosts: [] });
  return Promise.reject(Object.assign(new Error('not mocked'), { response: { status: 404, data: {} } }));
}

function renderPanel(tab: string) {
  const onTab = vi.fn();
  const onClose = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <FunctionsPanel projectId="p1" tab={tab} onTab={onTab} onClose={onClose} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { onTab, onClose };
}

beforeEach(() => {
  vi.clearAllMocks();
  world = { functions: [fn('hello'), fn('bye', { active: false, version: 1 })], apiUrl: 'https://api.example.com/' };
  useAuthStore.setState({ user: { id: '1', username: 'u', email: 'e', role: 'user' } } as never);
  vi.mocked(api.get).mockImplementation(route as never);
  vi.mocked(api.post).mockResolvedValue({ data: '{"ok":true}' } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
});

describe('functions panel: functions tab', () => {
  const rowOf = async (name: string) => (await screen.findByRole('button', { name })).closest('tr') as HTMLElement;

  test('lists each function in a table with its status and last deploy, and the runtime state', async () => {
    renderPanel('functions');
    const table = await screen.findByRole('table', { name: 'Functions' });
    expect(within(table).getAllByRole('columnheader').map((h) => h.textContent)).toEqual(['Name', 'Status', 'Last deployed']);
    expect(within(await rowOf('Fn hello')).getByText('Ready')).toBeInTheDocument();
    expect(within(await rowOf('Fn hello')).getByText('v3 · 1 file')).toBeInTheDocument();
    expect(within(await rowOf('Fn bye')).getByText('Inactive')).toBeInTheDocument();
    expect(await screen.findByTestId('panel-status')).toHaveTextContent('Running');
  });

  test('the first function is selected and its invoke URL is built from the API address', async () => {
    renderPanel('functions');
    expect(await screen.findByText('https://api.example.com/functions/v1/p1/hello')).toBeInTheDocument();
    await userEvent.click(await screen.findByRole('button', { name: 'Fn bye' }));
    expect(await screen.findByText('https://api.example.com/functions/v1/p1/bye')).toBeInTheDocument();
  });

  test('says so when the install reports no public address, instead of guessing one', async () => {
    world.apiUrl = undefined;
    renderPanel('functions');
    expect(await screen.findByText(/does not report its public API address/i)).toBeInTheDocument();
    expect(screen.queryByText(/functions\/v1/)).not.toBeInTheDocument();
  });

  test('says calls need a key from this project, with a link to the keys', async () => {
    renderPanel('functions');
    expect(await screen.findByText(/Calls need a key from this project/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'API keys' })).toHaveAttribute('href', '/project/p1/api-keys');
  });

  test('invoking posts the typed body to the project route and prints the answer with its time', async () => {
    renderPanel('functions');
    const body = await screen.findByLabelText('Test request body');
    await userEvent.clear(body);
    await userEvent.type(body, '{{"a":1}');
    await userEvent.click(await screen.findByRole('button', { name: 'Invoke' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/functions/hello/invoke', '{"a":1}', expect.anything());
    expect(await screen.findByTestId('invoke-result')).toHaveTextContent('{"ok":true}');
    expect(screen.getByText(/Took \d+ ms/)).toBeInTheDocument();
  });

  test('the result of one function is not shown under another', async () => {
    renderPanel('functions');
    await userEvent.click(await screen.findByRole('button', { name: 'Invoke' }));
    await screen.findByTestId('invoke-result');
    await userEvent.click(screen.getByRole('button', { name: 'Fn bye' }));
    expect(screen.queryByTestId('invoke-result')).not.toBeInTheDocument();
  });

  test('a viewer can read the list and the URL but cannot invoke or delete', async () => {
    world.role = 'viewer';
    renderPanel('functions');
    expect(await screen.findByText('https://api.example.com/functions/v1/p1/hello')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Invoke' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete function' })).not.toBeInTheDocument();
  });

  test('delete asks for the function id and sends nothing until it is typed', async () => {
    renderPanel('functions');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete function' }));
    const dialog = await screen.findByRole('dialog');
    const confirm = within(dialog).getByRole('button', { name: 'Delete' });
    expect(confirm).toBeDisabled();
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.type(within(dialog).getByRole('textbox'), 'hello');
    await userEvent.click(confirm);
    expect(api.delete).toHaveBeenCalledWith('/projects/p1/functions/hello');
  });

  test('a delete the server refuses is shown, not swallowed', async () => {
    vi.mocked(api.delete).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 409, data: { error: 'in use by a schedule' } } }));
    renderPanel('functions');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete function' }));
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(within(dialog).getByRole('textbox'), 'hello');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/in use by a schedule/);
  });

  test('recent logs of the selected function are shown, with a way to the Logs tab', async () => {
    world.logs = [{ level: 'info', msg: 'one', ts: 1 }, { level: 'info', msg: 'two', ts: 2 }, { level: 'error', msg: 'three', ts: 3 }, { level: 'info', msg: 'four', ts: 4 }];
    const { onTab } = renderPanel('functions');
    const card = (await screen.findByText('Recent logs')).closest('section') as HTMLElement;
    expect(await within(card).findByText('four')).toBeInTheDocument();
    expect(within(card).queryByText('one')).not.toBeInTheDocument();
    await userEvent.click(within(card).getByRole('button', { name: /Open Logs/ }));
    expect(onTab).toHaveBeenCalledWith('logs');
  });

  test('secrets are listed by name only, with a way to add one', async () => {
    world.secrets = [{ key: 'STRIPE_KEY' }];
    const { onTab } = renderPanel('functions');
    const card = (await screen.findByRole('heading', { name: 'Secrets' })).closest('section') as HTMLElement;
    expect(await within(card).findByText('STRIPE_KEY')).toBeInTheDocument();
    expect(within(card).getByText(/Values are hidden after you save them/)).toBeInTheDocument();
    await userEvent.click(within(card).getByRole('button', { name: 'Add secret' }));
    expect(onTab).toHaveBeenCalledWith('secrets');
  });
});

describe('functions panel: access', () => {
  test('a viewer gets only the Functions tab, even from a link to Secrets or Logs', async () => {
    world.role = 'viewer';
    renderPanel('secrets');
    expect(await screen.findByRole('button', { name: 'Fn hello' })).toBeInTheDocument();
    expect(screen.getAllByRole('tab').map((t) => t.textContent)).toEqual(['Functions']);
    expect(screen.queryByTestId('function-secrets')).not.toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).endsWith('/secrets') || String(url).endsWith('/logs'))).toBe(false);
  });

  test('a developer opening a secrets link never sees the Functions tab while the role loads', async () => {
    let release: () => void = () => undefined;
    world.orgsGate = new Promise<void>((resolve) => { release = resolve; });
    renderPanel('secrets');
    await screen.findByRole('region', { name: 'Functions panel' });
    // The functions list has answered; only the role is still pending.
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/p1/functions'));
    await act(async () => { await Promise.resolve(); });
    expect(screen.queryByRole('tab')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Fn hello' })).not.toBeInTheDocument();
    release();
    expect(await screen.findByTestId('function-secrets')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Secrets' })).toHaveAttribute('aria-selected', 'true');
  });

  test('a viewer is not offered the New function link, a developer is', async () => {
    world.role = 'viewer';
    renderPanel('functions');
    expect(await screen.findByRole('button', { name: 'Fn hello' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'New function' })).not.toBeInTheDocument();
  });

  test('a developer gets all three tabs', async () => {
    renderPanel('functions');
    expect(await screen.findByRole('tab', { name: 'Secrets' })).toBeInTheDocument();
    expect(screen.getAllByRole('tab').map((t) => t.textContent)).toEqual(['Functions', 'Logs', 'Secrets']);
  });

  test('with no functions it says so and links to the page that deploys one', async () => {
    world.functions = [];
    renderPanel('functions');
    expect(await screen.findByText('No functions in this project.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'New function' })).toHaveAttribute('href', '/project/p1/edge-functions');
  });
});

describe('functions panel: logs tab', () => {
  test('reads the chosen function logs, newest lines as the runtime sends them', async () => {
    world.logs = [{ level: 'error', msg: 'boom happened', ts: 1760000000000 }, { level: 'info', msg: 'started', ts: 1760000001000 }];
    renderPanel('logs');
    expect(await screen.findByText('boom happened')).toBeInTheDocument();
    expect(screen.getByText('started')).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/projects/p1/functions/hello/logs')).toBe(true);
  });

  test('switching the function reads that function', async () => {
    renderPanel('logs');
    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Function' }), 'bye');
    expect(await screen.findByText(/No logs yet/)).toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/projects/p1/functions/bye/logs')).toBe(true);
  });
});

describe('functions panel: secrets tab', () => {
  test('lists key names only', async () => {
    world.secrets = [{ key: 'STRIPE_KEY' }];
    renderPanel('secrets');
    expect(await screen.findByText('STRIPE_KEY')).toBeInTheDocument();
  });

  test('saves a secret under an upper-cased key', async () => {
    renderPanel('secrets');
    await userEvent.type(await screen.findByLabelText('Key'), 'api_base');
    await userEvent.type(screen.getByLabelText('Value'), 'https://x');
    await userEvent.click(screen.getByRole('button', { name: 'Save secret' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/functions/secrets', { key: 'API_BASE', value: 'https://x' });
  });

  test('deleting a secret asks first', async () => {
    world.secrets = [{ key: 'STRIPE_KEY' }];
    renderPanel('secrets');
    await userEvent.click(await screen.findByRole('button', { name: 'Delete STRIPE_KEY' }));
    expect(api.delete).not.toHaveBeenCalled();
    await userEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }));
    expect(api.delete).toHaveBeenCalledWith('/projects/p1/functions/secrets/STRIPE_KEY');
  });
});

describe('FunctionDetail on its own', () => {
  test('Delete hands the function id to its caller, and a viewer has no Delete or Invoke', async () => {
    const onDelete = vi.fn();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}><MemoryRouter>
        <FunctionDetail projectId="p1" fn={fn('hello') as never} invokeBase="https://api.example.com/functions/v1/p1" canDevelop onDelete={onDelete} />
      </MemoryRouter></QueryClientProvider>,
    );
    await userEvent.click(screen.getByRole('button', { name: 'Delete function' }));
    expect(onDelete).toHaveBeenCalledWith('hello');
    view.rerender(
      <QueryClientProvider client={client}><MemoryRouter>
        <FunctionDetail projectId="p1" fn={fn('hello') as never} invokeBase={undefined} canDevelop={false} onDelete={onDelete} />
      </MemoryRouter></QueryClientProvider>,
    );
    expect(screen.queryByRole('button', { name: 'Delete function' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Invoke' })).not.toBeInTheDocument();
    expect(screen.getByText(/does not report its public API address/)).toBeInTheDocument();
  });
});

// EXC-1318: the answer of a test call is kept as text, a refusal included, so Studio has to read the platform's words
// out of that text. The call goes through axios itself, which is what turns (or does not turn) the text into an object.
describe('functions panel: a test call the platform refused', () => {
  const answeredWith = (status: number, text: string, headers: Record<string, string> = {}) => {
    const real = axios.create({
      adapter: (config) => Promise.reject(new AxiosError('refused', 'ERR_BAD_RESPONSE', config, null,
        { status, statusText: '', headers, config, data: text })),
    });
    vi.mocked(api.post).mockImplementation(((url: string, body: unknown, config: AxiosRequestConfig) => real.post(url, body, config)) as never);
  };
  const invoke = async () => {
    renderPanel('functions');
    await userEvent.click(await screen.findByRole('button', { name: 'Invoke' }));
    return screen.findByTestId('invoke-result');
  };

  test('shows the words the platform refused it with, such as those about a circle of calls', async () => {
    const words = 'the function runtime had no free worker. Functions that call each other in a circle end like this';
    answeredWith(503, JSON.stringify({ error: words, status: 503 }));
    const result = await invoke();
    expect(result).toHaveTextContent(`Error: ${words}`);
    // A long refusal is read to its end without scrolling sideways.
    expect(result).toHaveClass('whitespace-pre-wrap');
  });

  test.each([
    ['a page from a proxy', '<html>bad gateway</html>'],
    ['nothing', ''],
    ['a JSON value that is no object', 'null'],
  ])('says the call failed when the refusal is %s', async (_name, text) => {
    answeredWith(502, text);
    expect(await invoke()).toHaveTextContent('Error: The function did not answer: the server hit an error. Try again in a moment.');
  });

  test('shows the function\'s own error answer as the function wrote it', async () => {
    answeredWith(503, '{"error":"my own words"}', { 'x-excalibase-function-response': '1' });
    expect((await invoke()).textContent).toBe('HTTP 503\n{"error":"my own words"}');
  });
});
