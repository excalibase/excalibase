import { describe, expect, test, vi, beforeEach } from 'vitest';
import { act, fireEvent, render, screen, within, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { api } from '../../../api/client';
import { DeployFunctionV2 } from './DeployFunctionV2';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const fn = { id: 'hello', projectId: 'p1', name: 'Hello function', files: [{ path: 'index.ts', content: 'export default () => new Response("hi")' }, { path: 'util.ts', content: '// util' }], active: true, version: 3, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' };
const refusal = (message: string) => Object.assign(new Error('x'), { isAxiosError: true, response: { status: 400, data: { error: message } } });

let world: { functions: () => Promise<unknown>; offered: boolean; egress?: unknown };

function install() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', functions: world.offered } } as never);
    if (url === '/projects/p1/functions') return world.functions() as never;
    if (url === '/projects/p1/functions/runtime/status') return Promise.resolve({ data: { status: 'healthy', healthy: true } } as never);
    if (url === '/projects/p1/functions/egress') return Promise.resolve({ data: world.egress } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function Where() {
  const location = useLocation();
  return <p data-testid="where">{location.pathname + location.search}</p>;
}

function mount() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1/edge-functions']}>
        <Where />
        <Routes>
          <Route path="/project/:projectId/edge-functions" element={<DeployFunctionV2 />} />
          <Route path="/project/:projectId" element={<p>canvas</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const fill = async (id: string, name: string) => {
  await userEvent.type(await screen.findByLabelText('ID (slug)'), id);
  await userEvent.type(screen.getByLabelText('Display name'), name);
};

describe('DeployFunctionV2', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
    world = { functions: () => Promise.resolve({ data: [fn] }), offered: true };
    install();
  });

  const write = async (code: string) => {
    const editor = await screen.findByTestId('fn-code-input');
    fireEvent.change(editor, { target: { value: code } });
  };
  const EGRESS = { allowedHosts: [], defaultHosts: [], effectiveHosts: ['*.deno.land:443'], builtInImports: ['npm:zod@^3.22.0'] };

  test('an import from a host the functions may not reach is told before the deploy, with the way to allow it', async () => {
    world.egress = EGRESS;
    mount();
    await write('import postgres from "npm:postgres@3.4.5";\nimport { z } from "npm:zod@^3.22.0";\nimport "https://cdn.deno.land/x.ts";');
    const note = await screen.findByTestId('imports-to-allow');
    expect(note).toHaveTextContent('Before you deploy, allow registry.npmjs.org: this code imports npm:postgres@3.4.5 from there');
    expect(note).not.toHaveTextContent('zod');
    expect(note).not.toHaveTextContent('deno.land');
    const link = within(note).getByRole('link', { name: 'Open Outbound hosts in a new tab' });
    expect(link).toHaveAttribute('href', '/project/p1?service=functions&tab=secrets');
    expect(link).toHaveAttribute('target', '_blank');
    // It is a note, not a lock: the server decides.
    await fill('db', 'Db');
    expect(screen.getByTestId('submit-fn-btn')).toBeEnabled();
  });

  test('back from allowing the host in the other tab, the note is gone', async () => {
    world.egress = EGRESS;
    mount();
    await write('import postgres from "npm:postgres@3.4.5";');
    await screen.findByTestId('imports-to-allow');
    world.egress = { ...EGRESS, effectiveHosts: ['registry.npmjs.org:443'] };
    act(() => { window.dispatchEvent(new Event('visibilitychange')); });
    await waitFor(() => expect(screen.queryByTestId('imports-to-allow')).toBeNull());
  });

  test('where a deploy does not check imports, and for code that imports nothing from outside, nothing is said', async () => {
    world.egress = { allowedHosts: [], defaultHosts: [], effectiveHosts: [] };
    mount();
    await screen.findByTestId('fn-code-input');
    const asked = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === '/projects/p1/functions/egress').length;
    expect(asked()).toBe(0);
    await write('import postgres from "npm:postgres@3.4.5";');
    await waitFor(() => expect(asked()).toBe(1));
    expect(screen.queryByTestId('imports-to-allow')).toBeNull();
  });

  test('one h1, the runtime state, and links to the panel for logs, secrets and outbound hosts', async () => {
    mount();
    expect(await screen.findByRole('heading', { level: 1, name: 'Deploy a function' })).toBeInTheDocument();
    expect(await screen.findByTestId('runtime-status')).toHaveTextContent('Runtime healthy');
    expect(screen.getByRole('link', { name: 'Logs' })).toHaveAttribute('href', '/project/p1?service=functions&tab=logs');
    expect(screen.getByRole('link', { name: 'Secrets and outbound hosts' })).toHaveAttribute('href', '/project/p1?service=functions&tab=secrets');
    expect(screen.getByRole('link', { name: 'All functions' })).toHaveAttribute('href', '/project/p1?service=functions&tab=functions');
  });

  test('the page is marked Beta with the sentence', async () => {
    mount();
    expect(await screen.findByRole('heading', { level: 1, name: 'Deploy a function' })).toBeInTheDocument();
    expect(screen.getByText('Beta')).toBeVisible();
    expect(screen.getByRole('note')).toHaveTextContent('Functions are in beta. They work, and we are still improving them. Test a change before you rely on it.');
  });

  test('an install with no function runtime says so and asks for nothing', async () => {
    world.offered = false;
    mount();
    expect(await screen.findByTestId('functions-unavailable')).toHaveTextContent('functions are not available here');
    expect(vi.mocked(api.get).mock.calls.map(([u]) => u)).not.toContain('/projects/p1/functions');
  });

  test('Deploy waits for an id and a name, sends them with the files, and a fast double click sends one request', async () => {
    let finish: (value: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { finish = resolve; }) as never);
    mount();
    const deploy = await screen.findByRole('button', { name: 'Deploy' });
    expect(deploy).toBeDisabled();
    await fill('greet', 'Greeter');
    expect(deploy).toBeEnabled();
    // Two clicks in one tick, before the button can show it is busy.
    await act(async () => { deploy.click(); deploy.click(); });
    expect(api.post).toHaveBeenCalledTimes(1);
    expect(api.post).toHaveBeenCalledWith('/projects/p1/functions', expect.objectContaining({ id: 'greet', name: 'Greeter', files: [expect.objectContaining({ path: 'index.ts' })] }), { headers: { 'If-None-Match': '*' } });
    finish({ data: { ...fn, id: 'greet', name: 'Greeter', version: 1 } });
    const done = await screen.findByTestId('deploy-done');
    expect(done).toHaveTextContent('Greeter');
    expect(within(done).getByRole('link', { name: 'Open it in the Functions panel' })).toHaveAttribute('href', '/project/p1?service=functions&tab=functions');
    expect(screen.getByLabelText('ID (slug)')).toHaveValue('');
  });

  test('a refused deploy keeps the form and shows the reason', async () => {
    vi.mocked(api.post).mockRejectedValue(refusal('index.ts does not compile'));
    mount();
    await fill('greet', 'Greeter');
    await userEvent.click(screen.getByRole('button', { name: 'Deploy' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('index.ts does not compile');
    expect(screen.getByLabelText('ID (slug)')).toHaveValue('greet');
    expect(screen.queryByTestId('deploy-done')).not.toBeInTheDocument();
  });

  test('a new function never replaces one: the taken ID is named, and that function opens from there', async () => {
    world.functions = () => Promise.resolve({ data: [] });
    vi.mocked(api.post).mockRejectedValue(Object.assign(new Error('x'), { isAxiosError: true, response: { status: 412, data: { error: 'a function with the ID "hello" exists already; nothing was changed', code: 'function_exists' } } }));
    mount();
    await fill('hello', 'Mine');
    // Another tab deployed it after this page read the list.
    world.functions = () => Promise.resolve({ data: [fn] });
    await userEvent.click(screen.getByRole('button', { name: 'Deploy' }));
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('A function with the ID hello exists already, and it was not changed. Choose another ID, or open that function');
    expect(screen.getByLabelText('ID (slug)')).toHaveValue('hello');
    expect(screen.queryByTestId('deploy-done')).not.toBeInTheDocument();
    await userEvent.click(within(alert).getByRole('button', { name: 'Open hello' }));
    expect(await screen.findByRole('heading', { level: 2, name: 'Redeploy Hello function' })).toBeInTheDocument();
    expect(screen.getByLabelText('File content')).toHaveValue('export default () => new Response("hi")');
  });

  test('a taken ID whose function cannot be read opens nothing, and the sentence and the code stay', async () => {
    world.functions = () => Promise.resolve({ data: [] });
    vi.mocked(api.post).mockRejectedValue(Object.assign(new Error('x'), { isAxiosError: true, response: { status: 412, data: { error: 'exists', code: 'function_exists' } } }));
    mount();
    await fill('hello', 'Mine');
    await userEvent.click(screen.getByRole('button', { name: 'Deploy' }));
    const read = vi.fn(() => Promise.reject(new Error('down')));
    world.functions = read;
    await userEvent.click(await screen.findByRole('button', { name: 'Open hello' }));
    await waitFor(() => expect(read).toHaveBeenCalled());
    expect(screen.getByRole('button', { name: 'Open hello' }).closest('[role=alert]')).toHaveTextContent('A function with the ID hello exists already');
    expect(screen.getByRole('heading', { level: 2, name: 'New function' })).toBeInTheDocument();
    expect(screen.getByLabelText('ID (slug)')).toHaveValue('hello');
  });

  test('a deployed function opens its source for editing, and Deploy sends that id again', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...fn, version: 4 } } as never);
    mount();
    await userEvent.click(await screen.findByRole('button', { name: /Edit Hello function/ }));
    expect(screen.getByRole('heading', { level: 2, name: 'Redeploy Hello function' })).toBeInTheDocument();
    expect(screen.getByLabelText('ID (slug)')).toHaveValue('hello');
    expect(screen.getByLabelText('ID (slug)')).toHaveAttribute('readonly');
    expect(screen.getByLabelText('File content')).toHaveValue('export default () => new Response("hi")');
    await userEvent.click(screen.getByRole('tab', { name: 'util.ts' }));
    expect(screen.getByLabelText('File content')).toHaveValue('// util');
    await userEvent.click(screen.getByRole('button', { name: 'Redeploy' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/functions', expect.objectContaining({ id: 'hello', files: fn.files }));
  });

  test('a successful redeploy keeps its "Deployed" confirmation and a new edit clears it', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { ...fn, version: 4 } } as never);
    mount();
    await userEvent.click(await screen.findByRole('button', { name: /Edit Hello function/ }));
    await userEvent.click(screen.getByRole('button', { name: 'Redeploy' }));
    const done = await screen.findByTestId('deploy-done');
    expect(done).toHaveTextContent('Deployed Hello function');
    expect(screen.getByRole('heading', { level: 2, name: 'New function' })).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: /Edit Hello function/ }));
    expect(screen.queryByTestId('deploy-done')).not.toBeInTheDocument();
  });

  test('files: add, rename and remove; index.ts stays; two files with one path block Deploy and say why', async () => {
    mount();
    await fill('greet', 'Greeter');
    await userEvent.click(screen.getByRole('button', { name: 'Add file' }));
    expect(screen.getByRole('tab', { name: 'helper-1.ts' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.queryByRole('button', { name: 'Remove index.ts' })).not.toBeInTheDocument();
    const path = screen.getByLabelText('File name');
    await userEvent.clear(path);
    await userEvent.type(path, 'index.ts');
    expect(screen.getByRole('button', { name: 'Deploy' })).toBeDisabled();
    expect(screen.getByTestId('files-problem')).toHaveTextContent(/two files|same name/i);
    await userEvent.clear(path);
    await userEvent.type(path, 'util.ts');
    expect(screen.getByRole('button', { name: 'Deploy' })).toBeEnabled();
    await userEvent.click(screen.getByRole('button', { name: 'Remove util.ts' }));
    expect(screen.queryByRole('tab', { name: 'util.ts' })).not.toBeInTheDocument();
  });

  test('a failed list read says why, with Try again, and the form still works', async () => {
    let fail = true;
    world.functions = () => (fail ? Promise.reject(refusal('runtime down')) : Promise.resolve({ data: [fn] }));
    mount();
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('runtime down');
    expect(screen.getByLabelText('ID (slug)')).toBeInTheDocument();
    fail = false;
    await userEvent.click(within(alert).getByRole('button', { name: 'Try again' }));
    await waitFor(() => expect(screen.getByRole('button', { name: /Edit Hello function/ })).toBeInTheDocument());
  });

  test('with no functions the list says what to do', async () => {
    world.functions = () => Promise.resolve({ data: [] });
    mount();
    expect(await screen.findByText(/No functions in this project yet/)).toBeInTheDocument();
  });
});
