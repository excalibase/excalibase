import { describe, expect, test, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from '../../../api/client';
import { QueryActivityV2 } from './QueryActivityV2';
import { SlowQueriesV2 } from './SlowQueriesV2';
import { AllLogsV2 } from './AllLogsV2';
import { AuthUsersV2 } from '../../auth/v2/AuthUsersV2';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const refusal = (message: string) => Object.assign(new Error('x'), { isAxiosError: true, response: { status: 502, data: { error: message } } });
const activity = { engine: 'postgresql', total: 1, canCancel: true, canExplain: true, locks: [], sessions: [{ pid: 7, backendStart: '2026-12-01T10:00:00Z', role: 'app', state: 'active', durationMs: 1500, statement: 'select 1', statementAvailable: true }] };
const slow = { engine: 'postgresql', enabled: true, sort: 'total', canReset: true, canEnable: true, queries: [{ query: 'select 2', calls: 1, totalTimeMs: 10, meanTimeMs: 10, rows: 1 }] };
const users = { users: [{ id: 1, email: 'a@test.com', role: 'user', allowedRoles: ['user'] }], total: 1 };

type Page = [string, React.ReactElement, string, string, unknown];
const PAGES: Page[] = [
  ['running queries', <QueryActivityV2 key="a" />, '/provision/p1/activity/', 'select 1', activity],
  ['slow queries', <SlowQueriesV2 key="s" />, '/provision/p1/slow-queries/', 'select 2', slow],
  ['users', <AuthUsersV2 key="u" />, '/projects/p1/end-users/', 'a@test.com', users],
];

function mount(element: React.ReactElement, handler: (url: string) => Promise<unknown>) {
  vi.mocked(api.get).mockImplementation(((raw: string) => {
    const url = String(raw).split('?')[0];
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', orgId: 'o1' } });
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'o1', name: 'Acme', role: 'owner' }] });
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', features: {} } });
    return handler(url);
  }) as never);
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1/x']}><Routes><Route path="/project/:projectId/x" element={element} /></Routes></MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('the older v2 pages use the States patterns', () => {
  beforeEach(() => { vi.mocked(api.get).mockReset(); });

  for (const [name, element, path, text, body] of PAGES) {
    test(`${name}: loading is an announced status`, async () => {
      mount(element, (url) => (url === path ? new Promise(() => undefined) : Promise.reject(new Error(url))));
      expect(await screen.findByRole('status', { name: 'Loading' })).toBeInTheDocument();
    });

    test(`${name}: a failed read shows the server's reason and Try again reads again`, async () => {
      let fail = true;
      mount(element, (url) => {
        if (url !== path) return Promise.reject(new Error(url));
        return fail ? Promise.reject(refusal('statistics service is down')) : Promise.resolve({ data: body });
      });
      const alert = await screen.findByRole('alert');
      expect(alert).toHaveTextContent('statistics service is down');
      fail = false;
      await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
      expect(await screen.findByText(text)).toBeInTheDocument();
    });
  }

  test('logs: the search box and the source list are the board inputs', async () => {
    mount(<AllLogsV2 />, (url) => Promise.resolve({ data: url.includes('functions') ? [] : { lines: [] } }));
    expect((await screen.findByRole('searchbox', { name: 'Search logs' })).className).toMatch(/\binp\b/);
    expect(screen.getByRole('combobox').className).toMatch(/\binp\b/);
  });

  test('users: the search box is the board input', async () => {
    mount(<AuthUsersV2 />, () => Promise.resolve({ data: users }));
    expect((await screen.findByRole('searchbox', { name: 'Search users' })).className).toMatch(/\binp\b/);
  });
});
