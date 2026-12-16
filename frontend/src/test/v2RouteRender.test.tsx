/// <reference types="node" />
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, test, vi } from 'vitest';
import { render, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import App from '../App';
import { api } from '../api/client';
import { useAuthStore } from '../stores/auth-store';

// Every path of the routes table is opened (the real App, a MemoryRouter, a mocked API) and must show one of the
// console's shells: the customer console, the operator console or the sign-in card. A page that crashed shows none of
// them, so it cannot pass for a clean one.

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const SRC = join(__dirname, '..');
const ROUTES_FILE = readFileSync(join(SRC, 'App.tsx'), 'utf8');

// Every routed path of App.tsx, nested paths joined, with ids filled in. A route with no element of its own is a layout.
export function routedPaths(source: string): string[] {
  const paths: string[] = [];
  const stack: string[] = [];
  let index = 0;
  while (index < source.length) {
    const close = source.indexOf('</Route>', index);
    const open = source.indexOf('<Route', index);
    if (open === -1 && close === -1) break;
    if (open !== -1 && (close === -1 || open < close)) {
      let depth = 0;
      let end = open;
      for (; end < source.length; end += 1) {
        if (source[end] === '{') depth += 1;
        else if (source[end] === '}') depth -= 1;
        else if (source[end] === '>' && depth === 0) break;
      }
      const tag = source.slice(open, end + 1);
      const path = /\bpath="([^"]*)"/.exec(tag)?.[1];
      const full = path === undefined ? stack.at(-1) ?? '' : (path.startsWith('/') ? path : `${stack.at(-1) ?? ''}/${path}`);
      if (tag.includes('element={') || /\bindex\b/.test(tag)) paths.push(full || '/');
      if (!tag.endsWith('/>')) stack.push(full);
      index = end + 1;
    } else {
      stack.pop();
      index = close + '</Route>'.length;
    }
  }
  return [...new Set(paths.map((p) => p.replace(/:\w*Id\b|:schema|:table/g, 'x1').replace(/\/\/+/g, '/')))].sort();
}

const ADMIN_PATHS = (path: string) => path === '/admin' || path.startsWith('/admin/');
const SHELLS = '[data-testid="studio-shell"], [data-testid="admin-shell"], [data-testid="auth-layout-v2"]';
const INSTANCE = { projectId: 'x1', orgId: 'o1', status: 'ACTIVE', databaseType: 'POSTGRESQL', noDatabase: false, tier: 'FREE', canAddDatabase: true };
const USER = { id: '1', username: 'admin', email: 'a@e.test', role: 'platform_admin' };

function serve(path: string) {
  const features = Object.fromEntries(['accesskeys', 'hostmetrics', 'accountdelete', 'adminanalytics', 'attackview', 'credits', 'queryactivity'].map((f) => [f, true]));
  const unsealed = path !== '/setup';
  vi.mocked(api.get).mockImplementation((url: string) => {
    const bodies: Record<string, unknown> = {
      '/config': { deploymentMode: 'cloud', adminHost: ADMIN_PATHS(path) ? 'localhost' : 'admin.example.test', appHosting: true, sites: true, mysql: true, features },
      '/vault/status': { initialized: unsealed, sealed: !unsealed, threshold: 1, shares: 1, progress: 0 },
      '/auth/setup-status': { hasAdmin: unsealed },
      '/auth/me': USER,
      '/provision/x1': INSTANCE,
    };
    // What the test does not serve is a failed read, which every page shows as its error state; an empty body would crash pages that expect an object.
    if (!(url in bodies)) return Promise.reject({ response: { status: 404, data: { error: 'not served by the test' } } }) as never;
    return Promise.resolve({ data: bodies[url] }) as never;
  });
}

const SLOW = { timeout: 20_000 };

describe('every route renders the v2 shell', () => {
  const paths = routedPaths(ROUTES_FILE);

  test('reads the route table', () => {
    expect(paths.length).toBeGreaterThan(60);
    expect(paths).toContain('/project/x1/containers/x1/edit');
    expect(paths).toContain('/admin/users/x1');
  });

  test.each(paths)('%s', async (path) => {
    serve(path);
    useAuthStore.setState({ user: USER, isAuthenticated: true });
    const { container, unmount } = render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={[path]}><App /></MemoryRouter>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(container.querySelector(SHELLS)).not.toBeNull(), SLOW);
    unmount();
  }, 30_000);
});
