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

// EXC-762 PR 10: the proof that no v1 page is reachable with studio_v2 on. Every path of the routes table is opened
// (the real App, a MemoryRouter, a mocked API that answers /config with the flag on). Each page and layout that only
// the flag-off Studio shows is replaced by a marker that says its name, and pages with a flag-off branch of their own
// wrap it in V1Marker; one marker on screen fails the test. A route that shows none of the v2 layouts fails too, so a
// page that crashed cannot pass for a clean one.

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

// A flag-off page or layout becomes a marker; the module's other exports stay real.
const { v1 } = vi.hoisted(() => ({
  v1: (name: string, original: Record<string, unknown>) => ({
    ...original,
    [name]: (props: { headless?: boolean }) => {
      // The site form also sits inside the v2 Add site page, as its body without a page of its own.
      if (props?.headless) return null;
      const marker = document.createElement('div');
      marker.setAttribute('data-v1', name);
      document.body.appendChild(marker);
      return null;
    },
  }),
}));

vi.mock('../pages/TablesPage', async (original) => v1('TablesPage', await original()));
vi.mock('../pages/SqlEditorPage', async (original) => v1('SqlEditorPage', await original()));
vi.mock('../pages/SchemaDesignerPage', async (original) => v1('SchemaDesignerPage', await original()));
vi.mock('../pages/TablePermissionsPage', async (original) => v1('TablePermissionsPage', await original()));
vi.mock('../pages/BackupsPage', async (original) => v1('BackupsPage', await original()));
vi.mock('../pages/MetricsPage', async (original) => v1('MetricsPage', await original()));
vi.mock('../pages/ExtensionsPage', async (original) => v1('ExtensionsPage', await original()));
vi.mock('../pages/RolesPage', async (original) => v1('RolesPage', await original()));
vi.mock('../pages/RlsPage', async (original) => v1('RlsPage', await original()));
vi.mock('../pages/TriggersPage', async (original) => v1('TriggersPage', await original()));
vi.mock('../pages/TypesPage', async (original) => v1('TypesPage', await original()));
vi.mock('../pages/DocumentsPage', async (original) => v1('DocumentsPage', await original()));
vi.mock('../pages/MongoUsersPage', async (original) => v1('MongoUsersPage', await original()));
vi.mock('../pages/IndexesPage', async (original) => v1('IndexesPage', await original()));
vi.mock('../pages/FunctionsPage', async (original) => v1('FunctionsPage', await original()));
vi.mock('../pages/MigrationsPage', async (original) => v1('MigrationsPage', await original()));
vi.mock('../pages/SnapshotsPage', async (original) => v1('SnapshotsPage', await original()));
vi.mock('../pages/ProvisionPage', async (original) => v1('ProvisionPage', await original()));
vi.mock('../pages/SiteFormPage', async (original) => v1('SiteFormPage', await original()));
vi.mock('../pages/AuthSettingsPage', async (original) => v1('AuthSettingsPage', await original()));
vi.mock('../pages/LogExplorerPage', async (original) => v1('LogExplorerPage', await original()));
vi.mock('../pages/SlowQueriesPage', async (original) => v1('SlowQueriesPage', await original()));
vi.mock('../pages/QueryActivityPage', async (original) => v1('QueryActivityPage', await original()));
vi.mock('../pages/SdkKeysPage', async (original) => v1('SdkKeysPage', await original()));
vi.mock('../pages/VaultPage', async (original) => v1('VaultPage', await original()));
vi.mock('../pages/ConnectAiToolPage', async (original) => v1('ConnectAiToolPage', await original()));
vi.mock('../pages/RealtimePage', async (original) => v1('RealtimePage', await original()));
vi.mock('../pages/ApiInfoPage', async (original) => v1('ApiInfoPage', await original()));
vi.mock('../pages/SettingsPage', async (original) => v1('SettingsPage', await original()));
vi.mock('../pages/PerformancePage', async (original) => v1('PerformancePage', await original()));
vi.mock('../pages/RequestsPage', async (original) => v1('RequestsPage', await original()));
vi.mock('../pages/AlertsPage', async (original) => v1('AlertsPage', await original()));
vi.mock('../pages/EdgeFunctionsPage', async (original) => v1('EdgeFunctionsPage', await original()));
vi.mock('../pages/ContainerDetailPage', async (original) => v1('ContainerDetailPage', await original()));
vi.mock('../pages/SiteDetailPage', async (original) => v1('SiteDetailPage', await original()));
vi.mock('../pages/AuthUsersPage', async (original) => v1('AuthUsersPage', await original()));
vi.mock('../pages/StoragePage', async (original) => v1('StoragePage', await original()));
vi.mock('../components/layout/AuthLayout', async (original) => v1('AuthLayout', await original()));
vi.mock('../components/layout/PlatformLayout', async (original) => v1('PlatformLayout', await original()));
vi.mock('../components/layout/ProjectLayout', async (original) => v1('ProjectLayout', await original()));
vi.mock('../components/layout/IconRail', async (original) => v1('IconRail', await original()));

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
  const features = Object.fromEntries(['studio_v2', 'accesskeys', 'hostmetrics', 'accountdelete', 'adminanalytics', 'attackview', 'credits', 'queryactivity'].map((f) => [f, true]));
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

describe('no route renders a v1 page or layout with studio_v2 on', () => {
  const paths = routedPaths(ROUTES_FILE);

  test('reads the route table', () => {
    expect(paths.length).toBeGreaterThan(60);
    expect(paths).toContain('/project/x1/containers/x1/edit');
    expect(paths).toContain('/admin/users/x1');
  });

  test.each(paths)('%s', async (path) => {
    document.body.querySelectorAll('[data-v1]').forEach((node) => node.remove());
    serve(path);
    useAuthStore.setState({ user: USER, isAuthenticated: true });
    const { container, unmount } = render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={[path]}><App /></MemoryRouter>
      </QueryClientProvider>,
    );
    // The page is judged once a v2 layout is up and the lazy page and the flag switches have settled.
    await waitFor(() => expect(container.querySelector(SHELLS)).not.toBeNull(), SLOW);
    await new Promise((resolve) => { setTimeout(resolve, 150); });
    const seen = [...document.querySelectorAll('[data-v1]')].map((node) => node.getAttribute('data-v1'));
    unmount();
    expect(seen).toEqual([]);
  }, 30_000);
});
