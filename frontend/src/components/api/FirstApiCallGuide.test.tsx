import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { FirstApiCallGuide } from './FirstApiCallGuide';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';

vi.mock('../../api/client', () => ({ api: { get: vi.fn() } }));

interface World {
  tables?: unknown[];
  keys?: unknown[];
  cors?: { allowedOrigins: string[]; allowWildcard: boolean };
  failing?: string[];
}

function stub(world: World) {
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    const fail = world.failing?.some((part) => url.includes(part));
    if (fail) throw Object.assign(new Error('down'), { response: { status: 500, data: {} } });
    if (url.includes('/permissions')) return { data: { projectId: 'p1', version: 1, tables: world.tables ?? [], functions: [], functionPermissions: [] } };
    if (url.includes('/sdk-keys')) return { data: { keys: world.keys ?? [] } };
    if (url.includes('/cors')) return { data: world.cors ?? { allowedOrigins: [], allowWildcard: false } };
    return { data: [] };
  }) as never);
}

function renderGuide() {
  useAuthStore.setState({ user: { id: 'u', username: 'u', email: 'u@e.test', role: 'platform_admin' }, isAuthenticated: true });
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter><FirstApiCallGuide projectId="p1" /></MemoryRouter>
    </QueryClientProvider>,
  );
}

const readable = { table: 'public.orders', role: 'anon', select: { columns: '*' } };
const publishable = { id: 1, keyPrefix: 'abc', keyType: 'publishable', name: 'web', createdAt: '2026-01-01T00:00:00Z' };

// Every read has answered, so an unticked step is a finished answer and not one still loading.
async function settled() {
  await vi.waitFor(() => expect(api.get).toHaveBeenCalledTimes(3));
  await new Promise((resolve) => setTimeout(resolve, 50));
}

function step(name: RegExp) {
  const found = screen.getAllByRole('listitem').find((item) => name.test(item.textContent ?? ''));
  if (!found) throw new Error(`no step matches ${name}`);
  return found;
}

describe('FirstApiCallGuide', () => {
  beforeEach(() => vi.clearAllMocks());

  test('lists the three steps in order, each linking to the page that does it', async () => {
    stub({});
    renderGuide();
    const steps = await screen.findAllByRole('listitem');
    expect(steps).toHaveLength(3);
    expect(steps[0]).toHaveTextContent(/create a table and allow a role to read it/i);
    expect(steps[1]).toHaveTextContent(/create a publishable key/i);
    expect(steps[2]).toHaveTextContent(/allow your site's origin \(cors\)/i);
    expect(within(steps[0]).getByRole('link')).toHaveAttribute('href', '/project/p1/database/tables');
    expect(within(steps[1]).getByRole('link')).toHaveAttribute('href', '/project/p1/api-keys');
    expect(within(steps[2]).getByRole('link')).toHaveAttribute('href', '/project/p1/settings');
  });

  test('nothing is ticked on a project with no table, key or origin', async () => {
    stub({});
    renderGuide();
    await screen.findAllByRole('listitem');
    await settled();
    expect(screen.queryByText('Done')).toBeNull();
    expect(screen.getAllByText('To do')).toHaveLength(3);
  });

  test('ticks the table step once a role can read a table', async () => {
    stub({ tables: [readable] });
    renderGuide();
    expect(await within(step(/create a table/i)).findByText('Done')).toBeInTheDocument();
    expect(within(step(/publishable key/i)).getByText('To do')).toBeInTheDocument();
  });

  test('a table with permissions but no read does not tick the table step', async () => {
    stub({ tables: [{ table: 'public.orders', role: 'anon', insert: {} }] });
    renderGuide();
    await settled();
    expect(within(step(/create a table/i)).getByText('To do')).toBeInTheDocument();
  });

  test('ticks the key step for a publishable key, not for a secret one', async () => {
    stub({ keys: [{ ...publishable, id: 2, keyType: 'secret' }] });
    const { unmount } = renderGuide();
    await settled();
    expect(within(step(/publishable key/i)).getByText('To do')).toBeInTheDocument();
    unmount();
    stub({ keys: [publishable] });
    renderGuide();
    expect(await within(step(/publishable key/i)).findByText('Done')).toBeInTheDocument();
  });

  test('ticks the origin step once an origin is allowed', async () => {
    stub({ cors: { allowedOrigins: ['http://localhost:5173'], allowWildcard: false } });
    renderGuide();
    expect(await within(step(/origin/i)).findByText('Done')).toBeInTheDocument();
  });

  // An unreadable answer is not "done": the step stays open rather than claiming a state it could not read.
  test('a step whose state could not be read stays unticked', async () => {
    stub({ failing: ['/permissions'], keys: [publishable] });
    renderGuide();
    expect(await within(step(/publishable key/i)).findByText('Done')).toBeInTheDocument();
    expect(within(step(/create a table/i)).getByText('To do')).toBeInTheDocument();
  });

  test('says so when all three are done', async () => {
    stub({ tables: [readable], keys: [publishable], cors: { allowedOrigins: [], allowWildcard: true } });
    renderGuide();
    expect(await screen.findByText(/ready for your first api call/i)).toBeInTheDocument();
  });
});
