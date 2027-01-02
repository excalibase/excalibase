import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderHook, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { api } from '../api/client';
import { SdkKeysV2 } from '../components/project/v2/SdkKeysV2';
import { ConnectApiCard } from '../components/services/v2/connect/ConnectApiCard';
import { CorsOriginsCard } from '../components/CorsOriginsCard';
import { database, plane, renderTab, resetPlane, settle } from '../components/services/v2/dbTabTestKit';
import { useProjectGate, useProjectRead } from './useProjectGate';
import { useContainerAdmin, useProjectRole } from './useProjectRole';
import { useAuthStore } from '../stores/auth-store';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn(), put: vi.fn() } }));

const RIGHTS = '/projects/p1/access/';
const DEVELOPER = { role: 'viewer', canDelete: true, canAdminister: false };
const VIEWER = { role: 'viewer', canDelete: false, canAdminister: false };
const ADMIN = { role: 'viewer', canDelete: true, canAdminister: true };
const KEYS = '/projects/p1/sdk-keys/';

const inQuery = ({ children }: { children: React.ReactNode }) => (
  <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>
);
const asked = () => vi.mocked(api.get).mock.calls.filter(([url]) => url === RIGHTS).length;

beforeEach(() => {
  resetPlane();
  vi.mocked(api.post).mockReset();
  useAuthStore.getState().setAuth({ id: 'u1', username: 'dev', email: 'd@x.test', role: 'user' });
  plane.role = 'viewer';
  plane.routes[KEYS] = { keys: [] };
  plane.routes['/provision/p1'] = database();
  plane.config = { apiUrl: 'https://api.example.com' };
});

describe('EXC-1562: a Viewer of the org who is Developer of this one project', () => {
  test('creates a publishable key on the API keys page', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    renderTab(<SdkKeysV2 />, '/project/p1');
    const button = await screen.findByRole('button', { name: 'Generate key' });
    await waitFor(() => expect(button).toBeEnabled());
    expect(screen.queryByText(/You are a/)).toBeNull();
    vi.mocked(api.post).mockResolvedValue({ data: { id: 1, key: 'esk_pub_live_X', keyPrefix: 'X', keyType: 'publishable' } } as never);
    await userEvent.click(button);
    expect(api.post).toHaveBeenCalledWith(expect.stringContaining('/projects/p1/sdk-keys'), { name: '', keyType: 'publishable' });
  });

  test('is not offered the secret key, which the server gives to an Admin', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    renderTab(<SdkKeysV2 />, '/project/p1');
    await waitFor(() => expect(screen.getByRole('button', { name: 'Generate key' })).toBeEnabled());
    expect(screen.getByRole('option', { name: /Secret/ })).toBeDisabled();
  });

  test('is offered the key on the Connect tab', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    renderTab(<ConnectApiCard projectId="p1" />);
    expect(await screen.findByRole('link', { name: 'Create a publishable key' })).toBeInTheDocument();
    expect(screen.queryByTestId('role-reason')).toBeNull();
  });

  test('changes an allowed origin', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    plane.routes['/projects/p1/cors'] = { allowedOrigins: [], allowWildcard: false };
    vi.mocked(api.post).mockResolvedValue({ data: { allowedOrigins: ['https://a.example.com'], allowWildcard: false } } as never);
    renderTab(<CorsOriginsCard projectId="p1" />);
    await userEvent.type(await screen.findByLabelText('Origin'), 'https://a.example.com');
    await userEvent.click(screen.getByRole('button', { name: /Add origin/ }));
    expect(api.post).toHaveBeenCalled();
  });

  test('reads their own role on the project, and what it lacks for an Admin action', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    const { result } = renderHook(() => useProjectGate('p1', 'admin', 'creating a secret key'), { wrapper: inQuery });
    await waitFor(() => expect(result.current.reason).toBe('You are a Developer on this project. Creating a secret key needs the Admin role or above.'));
    expect(result.current.allowed).toBe(false);
  });

  test('an Admin of this one project gets the Admin controls and reads, and not the Owner ones', async () => {
    plane.routes[RIGHTS] = ADMIN;
    const { result } = renderHook(() => ({ admin: useProjectGate('p1', 'admin', 'x'), owner: useProjectGate('p1', 'owner', 'x'), read: useProjectRead('p1', 'admin') }), { wrapper: inQuery });
    await waitFor(() => expect(result.current.admin.allowed).toBe(true));
    expect(result.current.read.ask).toBe(true);
    expect(result.current.owner.allowed).toBe(false);
  });

  test('adds a database to the project when the server lets them', async () => {
    plane.routes['/projects/prj-1/access/'] = ADMIN;
    const { result } = renderHook(() => useContainerAdmin('prj-1', 'viewer'), { wrapper: inQuery });
    await waitFor(() => expect(result.current.allowed).toBe(true));
  });
});

describe('EXC-1562: everybody else as today', () => {
  test('a Viewer reads the sentence and is offered nothing', async () => {
    plane.routes[RIGHTS] = VIEWER;
    renderTab(<SdkKeysV2 />, '/project/p1');
    expect(await screen.findByText('You are a Viewer on this project. Creating an API key needs the Developer role or above.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Generate key' })).toBeDisabled();
  });

  test('a project being deleted answers 409: the role counts, and nothing breaks', async () => {
    plane.failing.add(RIGHTS);
    const { result } = renderHook(() => useProjectRole('p1'), { wrapper: inQuery });
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(result.current).toMatchObject({ role: 'viewer', canDevelop: false, failed: false });
  });

  test('parts that open one after the other ask a project that answers 409 only once', async () => {
    plane.failing.add(RIGHTS);
    renderTab(<SdkKeysV2 />, '/project/p1');
    expect(await screen.findByText(/Creating an API key needs the Developer role/)).toBeInTheDocument();
    await settle();
    expect(asked()).toBe(1);
  });

  test('a Developer keeps what the role gives when the server says less', async () => {
    plane.role = 'developer';
    plane.routes[RIGHTS] = VIEWER;
    const { result } = renderHook(() => useProjectRole('p1'), { wrapper: inQuery });
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(result.current.canDevelop).toBe(true);
  });

  test.each(['admin', 'owner'])('an org %s does not wait for the answer', async (role) => {
    plane.role = role;
    const usual = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((url: string) => (url === RIGHTS ? new Promise(() => undefined) as never : usual(url)));
    const { result } = renderHook(() => useProjectRole('p1'), { wrapper: inQuery });
    await waitFor(() => expect(result.current).toMatchObject({ canAdmin: true, isLoading: false }));
  });

  test('nothing is said before the server has answered', async () => {
    let answer: (value: unknown) => void = () => undefined;
    const usual = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((url: string) => (url === RIGHTS ? new Promise((resolve) => { answer = resolve; }) as never : usual(url)));
    const { result } = renderHook(() => useProjectGate('p1', 'developer', 'x'), { wrapper: inQuery });
    await settle(); // the org and the project have answered, only the rights have not
    expect(asked()).toBe(1);
    expect(result.current).toEqual({ allowed: false, reason: null });
    answer({ data: DEVELOPER });
    await waitFor(() => expect(result.current.allowed).toBe(true));
  });

  test('a right that was taken away turns the control off at the next read', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result } = renderHook(() => useProjectGate('p1', 'developer', 'x'), { wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> });
    await waitFor(() => expect(result.current.allowed).toBe(true));
    plane.routes[RIGHTS] = VIEWER;
    await client.invalidateQueries({ queryKey: ['project-rights', 'p1'] });
    await waitFor(() => expect(result.current.reason).toMatch(/You are a Viewer/));
  });

  test.each([[500, true], [undefined, true], [429, true], [403, false], [404, false], [409, false]])('a later read that ends with %s: the right stays is %s', async (status, stays) => {
    plane.routes[RIGHTS] = DEVELOPER;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result } = renderHook(() => useProjectGate('p1', 'developer', 'x'), { wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> });
    await waitFor(() => expect(result.current.allowed).toBe(true));
    const usual = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((url: string) => (url === RIGHTS ? Promise.reject(Object.assign(new Error('x'), { response: status && { status } })) as never : usual(url)));
    await client.invalidateQueries({ queryKey: ['project-rights', 'p1'] });
    await settle();
    expect(asked()).toBe(2);
    expect(result.current.allowed).toBe(stays);
  });

  test.each([['null', null], ['text', '<html>'], ['an empty object', {}], ['a list', []]])('an answer of %s gives nothing more and ends the wait', async (_name, body) => {
    plane.routes[RIGHTS] = body;
    const { result } = renderHook(() => useProjectGate('p1', 'developer', 'x'), { wrapper: inQuery });
    await waitFor(() => expect(result.current.reason).toMatch(/You are a Viewer/));
    expect(result.current.allowed).toBe(false);
  });

  test('a right on one project offers nothing on its neighbour, at no moment', async () => {
    plane.routes[RIGHTS] = DEVELOPER;
    plane.routes['/projects/p2/access/'] = VIEWER;
    plane.routes['/provision/p2'] = database();
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const offered: string[] = [];
    const { result, rerender } = renderHook(({ id }) => {
      const gate = useProjectGate(id, 'developer', 'x');
      if (gate.allowed) offered.push(id);
      return gate;
    }, { wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>, initialProps: { id: 'p1' } });
    await waitFor(() => expect(result.current.allowed).toBe(true));
    rerender({ id: 'p2' });
    await waitFor(() => expect(result.current.reason).toMatch(/You are a Viewer/));
    expect(offered).not.toContain('p2');
  });

  test.each([['answers', VIEWER], ['fails', undefined]])('the next person on the same tab is not offered the rights of the one before, when the read %s', async (_name, body) => {
    plane.routes[RIGHTS] = DEVELOPER;
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const open = () => renderHook(() => useProjectGate('p1', 'developer', 'x'), { wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> });
    const first = open();
    await waitFor(() => expect(first.result.current.allowed).toBe(true));
    first.unmount();
    useAuthStore.getState().setAuth({ id: 'u2', username: 'next', email: 'n@x.test', role: 'user' });
    const usual = vi.mocked(api.get).getMockImplementation()!;
    vi.mocked(api.get).mockImplementation((url: string) => (url === RIGHTS ? (body ? Promise.resolve({ data: body }) : Promise.reject(new Error('x'))) as never : usual(url)));
    const next = open();
    expect(next.result.current.allowed).toBe(false);
    await waitFor(() => expect(next.result.current.reason).toMatch(/You are a Viewer/));
    await client.invalidateQueries({ queryKey: ['project-rights', 'p1'] });
    await settle();
    expect(next.result.current.allowed).toBe(false);
  });
});
