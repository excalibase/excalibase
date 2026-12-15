import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { OnboardingPage } from './OnboardingPage';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

interface World {
  tables?: unknown[];
  perms?: unknown[];
  keys?: unknown[];
  cors?: { allowedOrigins: string[]; allowWildcard: boolean };
  status?: string;
  failing?: string[];
  role?: string;
  orgRole?: string;
}
const pub = { id: 1, keyType: 'publishable', keyPrefix: 'abcd', name: 'web', createdAt: '2026-12-01T00:00:00Z' };

function setup(world: World = {}) {
  vi.clearAllMocks();
  useAuthStore.setState({ user: { id: 'u', username: 'u', email: 'u@e.test', role: world.role ?? 'platform_admin' }, isAuthenticated: true } as never);
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (world.failing?.some((part) => url.includes(part))) throw Object.assign(new Error('down'), { response: { status: 500, data: {} } });
    if (url === '/config') return { data: { deploymentMode: 'cloud', apiUrl: 'https://api.example.test', features: {} } };
    if (url === '/provision/p1') return { data: { projectId: 'p1', projectName: 'Shop', orgId: 'o1', status: world.status ?? 'ACTIVE', databaseType: 'POSTGRESQL' } };
    if (url === '/orgs') return { data: [{ id: 'o1', name: 'Acme', role: world.orgRole ?? 'owner' }] };
    if (url.endsWith('/tables')) return { data: world.tables ?? [{ name: 'orders', schema: 'public', type: 'table', comment: null }] };
    if (url.includes('/permissions')) return { data: { projectId: 'p1', version: 1, tables: world.perms ?? [], functions: [], functionPermissions: [] } };
    if (url.includes('/sdk-keys')) return { data: { keys: world.keys ?? [] } };
    if (url.includes('/cors')) return { data: world.cors ?? { allowedOrigins: [], allowWildcard: false } };
    return { data: [] };
  }) as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.delete).mockResolvedValue({ data: {} } as never);
  vi.mocked(api.post).mockImplementation((async (url: string) => {
    if (url.includes('/sdk-keys')) return { data: { ...pub, id: 2, plaintext: 'esk_pub_live_abcd_SECRETPART' } };
    return { data: { allowedOrigins: ['http://localhost:5173'], allowWildcard: false } };
  }) as never);
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1/onboarding']}>
        <Routes><Route path="/project/:projectId/onboarding" element={<OnboardingPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return userEvent.setup();
}

const step = (name: RegExp) => {
  const found = screen.getAllByRole('listitem').find((item) => name.test(item.textContent ?? ''));
  if (!found) throw new Error(`no step ${name}`);
  return found;
};
const loaded = () => screen.findByText(/2 of 6 done|[0-6] of 6 done/);

describe('OnboardingPage', () => {
  beforeEach(() => vi.clearAllMocks());

  test('says how far along the project is and shows the six steps', async () => {
    setup();
    expect(await screen.findByRole('heading', { level: 1, name: 'Your first API call' })).toBeInTheDocument();
    expect(await screen.findByText(/Shop · 2 of 6 done/)).toBeInTheDocument();
    expect(screen.getByRole('progressbar', { name: 'Setup progress' })).toHaveAttribute('aria-valuenow', '2');
    expect(screen.getAllByRole('listitem').slice(0, 6)).toHaveLength(6);
    expect(step(/Create a table/)).toHaveTextContent('orders');
  });

  test('does not pretend a step is done while its data is loading or failed', async () => {
    setup({ failing: ['/permissions', '/sdk-keys', '/cors'] });
    await screen.findByText(/Shop · 2 of 6 done/);
    expect(screen.getByRole('progressbar')).toHaveAttribute('aria-valuenow', '2');
  });

  test('saving access grants the checked role read on the first table', async () => {
    const user = setup();
    await loaded();
    const access = step(/Let a role read it/);
    const anon = within(access).getByRole('checkbox', { name: /Anyone with the publishable key/ });
    expect(anon).toBeChecked();
    expect(within(access).getByRole('checkbox', { name: /Signed-in users/ })).not.toBeChecked();
    await user.click(within(access).getByRole('button', { name: 'Save access' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/provision/p1/permissions/tables/public.orders/roles/anon/select', { filter: {}, columns: '*' }));
    expect(api.put).toHaveBeenCalledTimes(1);
  });

  test('unticking a role that can read removes that read', async () => {
    const user = setup({ perms: [{ table: 'public.orders', role: 'anon', select: { columns: '*' } }] });
    await screen.findByText(/Shop · 3 of 6 done/);
    const access = step(/Let a role read it/);
    await user.click(within(access).getByRole('checkbox', { name: /Anyone with the publishable key/ }));
    await user.click(within(access).getByRole('button', { name: 'Save access' }));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/provision/p1/permissions/tables/public.orders/roles/anon/select'));
  });

  test('a failed save says so and keeps the step open', async () => {
    const user = setup();
    await loaded();
    vi.mocked(api.put).mockRejectedValue(Object.assign(new Error('x'), { response: { status: 500, data: { error: 'permission store down' } } }));
    await user.click(within(step(/Let a role read it/)).getByRole('button', { name: 'Save access' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('permission store down');
  });

  test('without a table the access step points at the table instead of offering to save', async () => {
    setup({ tables: [] });
    await screen.findByText(/Shop · 1 of 6 done/);
    const access = step(/Let a role read it/);
    expect(within(access).queryByRole('button', { name: 'Save access' })).not.toBeInTheDocument();
    expect(within(access).getByRole('link', { name: 'Open Data' })).toHaveAttribute('href', '/project/p1?service=database&tab=data');
  });

  test('Copy in Try it is disabled until a publishable key exists', async () => {
    setup();
    await loaded();
    const tryIt = screen.getByRole('complementary', { name: 'Try it' });
    expect(within(tryIt).getByRole('button', { name: 'Copy snippet' })).toBeDisabled();
    expect(within(tryIt).getByRole('button', { name: 'Copy snippet' })).toHaveAttribute('title', 'Available after step 4');
    expect(within(tryIt).getByText(/Create a key in step 4/)).toBeInTheDocument();
  });

  test('creating the key shows it once and puts it in the code', async () => {
    const user = setup();
    await loaded();
    await user.click(within(step(/Create a publishable key/)).getByRole('button', { name: 'Create key' }));
    expect(api.post).toHaveBeenCalledWith('/projects/p1/sdk-keys/', { name: 'web', keyType: 'publishable' });
    const shown = await screen.findByTestId('new-key');
    expect(shown).toHaveTextContent('esk_pub_live_abcd_SECRETPART');
    const tryIt = screen.getByRole('complementary', { name: 'Try it' });
    expect(within(tryIt).getByTestId('try-code')).toHaveTextContent("key: PUBLISHABLE_KEY");
    expect(within(tryIt).getByTestId('try-code')).toHaveTextContent('esk_pub_live_abcd_SECRETPART');
    expect(within(tryIt).getByRole('button', { name: 'Copy snippet' })).toBeEnabled();
  });

  test('an existing key leaves a placeholder, since its secret is never shown again', async () => {
    setup({ keys: [pub] });
    await screen.findByText(/Shop · 3 of 6 done/);
    const code = screen.getByTestId('try-code');
    expect(code).toHaveTextContent('YOUR_PUBLISHABLE_KEY');
    expect(within(screen.getByRole('complementary', { name: 'Try it' })).getByRole('button', { name: 'Copy snippet' })).toBeEnabled();
  });

  test('the snippets use the token exchange, not an apikey header', async () => {
    const user = setup({ keys: [pub] });
    await screen.findByText(/Shop · 3 of 6 done/);
    expect(screen.getByTestId('try-code')).toHaveTextContent('signInWithApiKey');
    await user.click(screen.getByRole('tab', { name: 'curl' }));
    expect(screen.getByTestId('try-code')).toHaveTextContent('"grant_type\\":\\"api_key\\"');
    expect(screen.getByTestId('try-code').textContent).not.toMatch(/apikey:/i);
    await user.click(screen.getByRole('tab', { name: 'GraphQL' }));
    expect(screen.getByTestId('try-code')).toHaveTextContent('/p1/graphql');
  });

  test('an origin is added to the allow list; one that is not an origin is refused first', async () => {
    const user = setup();
    await loaded();
    const origin = step(/Allow your site/);
    await user.type(within(origin).getByLabelText('Allowed origin'), 'localhost:5173');
    await user.click(within(origin).getByRole('button', { name: 'Add' }));
    expect(await within(origin).findByText(/full address/)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    await user.clear(within(origin).getByLabelText('Allowed origin'));
    await user.type(within(origin).getByLabelText('Allowed origin'), 'http://localhost:5173/app');
    await user.click(within(origin).getByRole('button', { name: 'Add' }));
    expect(await within(origin).findByText(/with no path/)).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
    await user.clear(within(origin).getByLabelText('Allowed origin'));
    await user.type(within(origin).getByLabelText('Allowed origin'), 'http://localhost:5173');
    await user.click(within(origin).getByRole('button', { name: 'Add' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/projects/p1/cors/origins', { origin: 'http://localhost:5173' }));
  });

  test('the first call is ticked when a publishable key has been used', async () => {
    setup({
      perms: [{ table: 'public.orders', role: 'anon', select: {} }],
      keys: [{ ...pub, lastUsedAt: '2026-12-16T01:00:00Z' }],
      cors: { allowedOrigins: ['http://localhost:5173'], allowWildcard: false },
    });
    expect(await screen.findByText(/Shop · 6 of 6 done/)).toBeInTheDocument();
    expect(screen.getByText(/Your first request arrived/)).toBeInTheDocument();
  });

  test('Skip goes back to the project', async () => {
    setup();
    expect(await screen.findByRole('link', { name: "Skip, I'll explore on my own" })).toHaveAttribute('href', '/project/p1');
  });

  test('a viewer cannot change anything and is told why', async () => {
    setup({ role: 'user', orgRole: 'viewer' });
    await screen.findByRole('heading', { name: 'Your first API call' });
    expect(await screen.findByText(/needs the developer role/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Create key' })).not.toBeInTheDocument();
  });
});
