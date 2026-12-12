import { describe, test, expect, vi, beforeEach } from 'vitest';
import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { ProjectVariablesPage } from './ProjectVariablesPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const answers: Promise<unknown>[] = [];
// Per-test switches for the site calls: ids whose env read fails, a failing list, a list that never answers.
const siteFaults = { envFails: new Set<string>(), listFails: false, listHangs: false, envHangs: false, orgsHang: false, orgsFail: false };

// Waits for every answer the mocked API has given and for the screen to take them in, so an
// assertion that something is absent cannot pass just because nothing has loaded yet.
async function settle() {
  await act(async () => {
    await Promise.allSettled(answers);
    await new Promise((resolve) => setTimeout(resolve, 20));
  });
}

const app = (over: Record<string, unknown>) => ({
  id: 'a1', projectId: 'p1', name: 'api', image: 'x', port: 80, replicas: 1, tier: 'FREE', status: 'ACTIVE', version: 1, createdAt: '', updatedAt: '', env: [], ...over,
});

const API_APP = app({
  env: [
    { name: 'API_BASE_URL', kind: 'literal', value: 'https://api.example.test' },
    { name: 'STRIPE_SECRET', kind: 'secret', secret: { path: 'p1/api', key: 'STRIPE_SECRET' } },
    { name: 'LEGACY_TOKEN', kind: 'literal', value: 'plain-but-credential-shaped' },
    { name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'main', variable: 'DATABASE_URL' } },
  ],
});
const WORKER = app({ id: 'a2', name: 'worker', env: [] });

const site = (over: Record<string, unknown>) => ({
  id: 's1', projectId: 'p1', name: 'storefront', hostname: 'storefront.example.app', spaFallback: true, kind: 'server', createdBy: 'u', createdAt: '', updatedAt: '', url: 'https://storefront.example.app', ...over,
});
const SERVER_SITE = site({});
const STATIC_SITE = site({ id: 's2', name: 'docs', kind: 'static' });
const EMPTY_SERVER_SITE = site({ id: 's3', name: 'blank' });
const SITE_VARS: Record<string, Record<string, string>> = {
  s2: { STATIC_ONLY: 'x' },
  s1: { MODE: 'edge', PAYMENTS: '${{ shared.STRIPE }}' },
  s3: {},
};

function renderPage(apps: unknown[] | Error = [API_APP, WORKER], orgRole = 'developer', appHosting = true, sites: unknown[] = [], sitesOn = true, serverSitesFeature = sitesOn) {
  answers.length = 0;
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') return Promise.resolve({ data: { deploymentMode: 'cloud', appHosting, sites: sitesOn, features: { sitesserver: serverSitesFeature } } }) as never;
    if (url === '/projects/p1/sites/') {
      if (siteFaults.listHangs) return new Promise(() => undefined) as never;
      return (siteFaults.listFails ? Promise.reject(new Error('sites down')) : Promise.resolve({ data: sites })) as never;
    }
    const siteEnv = /^\/projects\/p1\/sites\/([^/]+)\/env$/.exec(url);
    if (siteEnv) {
      if (siteFaults.envHangs) return new Promise(() => undefined) as never;
      const answer = siteFaults.envFails.has(siteEnv[1])
        ? Promise.reject(new Error('env down'))
        : Promise.resolve({ data: { vars: SITE_VARS[siteEnv[1]] ?? {} } });
      answers.push(answer);
      return answer as never;
    }
    if (url === '/provision/p1') return Promise.resolve({ data: { projectId: 'p1', orgId: 'org-1' } }) as never;
    if (url === '/orgs' && siteFaults.orgsHang) return new Promise(() => undefined) as never;
    if (url === '/orgs' && siteFaults.orgsFail) return Promise.reject(new Error('orgs down')) as never;
    if (url === '/orgs') return Promise.resolve({ data: [{ id: 'org-1', name: 'Acme', slug: 'a', tier: 'FREE', ownerId: 'x', role: orgRole }] }) as never;
    if (url !== '/projects/p1/apps/') return Promise.reject(new Error(`unexpected GET ${url}`));
    const answer = apps instanceof Error ? Promise.reject(apps) : Promise.resolve({ data: apps });
    answers.push(answer);
    return answer as never;
  });
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter initialEntries={['/project/p1/variables']}>
        <Routes><Route path="/project/:projectId/variables" element={<ProjectVariablesPage />} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const rowOf = (name: string) => screen.getByTestId(`variable-${name}`);

beforeEach(() => {
  vi.clearAllMocks();
  siteFaults.envFails.clear();
  siteFaults.listFails = false;
  siteFaults.listHangs = false;
  siteFaults.envHangs = false;
  siteFaults.orgsHang = false;
  siteFaults.orgsFail = false;
  Object.assign(navigator, { clipboard: { writeText: vi.fn().mockResolvedValue(undefined) } });
});

describe('ProjectVariablesPage', () => {
  test('lists the variables of each service', async () => {
    renderPage();
    expect(await screen.findByRole('heading', { name: 'Variables' })).toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'api' })).toBeInTheDocument();
    expect(rowOf('API_BASE_URL')).toHaveTextContent('https://api.example.test');
    expect(rowOf('DATABASE_URL')).toHaveTextContent('database main');
  });

  test('a service with no variables is left out', async () => {
    renderPage();
    await screen.findByRole('heading', { name: 'api' });
    await settle();
    expect(screen.queryByRole('heading', { name: 'worker' })).not.toBeInTheDocument();
  });

  test('a secret stays masked and offers neither reveal nor copy', async () => {
    renderPage();
    await screen.findByTestId('variable-STRIPE_SECRET');
    await settle();
    const row = rowOf('STRIPE_SECRET');
    expect(row).toHaveTextContent('Set');
    expect(within(row).queryByRole('button')).not.toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/p1\/api/);
    expect(document.body.innerHTML).not.toContain('p1/api');
  });

  test('a credential-shaped plain value is masked until Reveal is clicked', async () => {
    renderPage();
    await screen.findByTestId('variable-LEGACY_TOKEN');
    await settle();
    const VALUE = 'plain-but-credential-shaped';
    // Text, title, aria-label: the value is nowhere in the markup while masked.
    expect(rowOf('LEGACY_TOKEN')).not.toHaveTextContent(VALUE);
    expect(document.body.innerHTML).not.toContain(VALUE);
    await userEvent.click(within(rowOf('LEGACY_TOKEN')).getByRole('button', { name: /reveal legacy_token/i }));
    expect(rowOf('LEGACY_TOKEN')).toHaveTextContent(VALUE);
    await userEvent.click(within(rowOf('LEGACY_TOKEN')).getByRole('button', { name: /hide legacy_token/i }));
    expect(rowOf('LEGACY_TOKEN')).not.toHaveTextContent(VALUE);
    expect(document.body.innerHTML).not.toContain(VALUE);
  });

  test('nothing is copied until Copy is clicked, and then only that value', async () => {
    renderPage();
    await screen.findByTestId('variable-API_BASE_URL');
    await settle();
    expect(navigator.clipboard.writeText).not.toHaveBeenCalled();
    await userEvent.click(within(rowOf('API_BASE_URL')).getByRole('button', { name: /copy api_base_url/i }));
    expect(navigator.clipboard.writeText).toHaveBeenCalledExactlyOnceWith('https://api.example.test');
    expect(await within(rowOf('API_BASE_URL')).findByText('Copied')).toBeInTheDocument();
  });

  test('a masked value is not copyable before it is revealed', async () => {
    renderPage();
    await screen.findByTestId('variable-LEGACY_TOKEN');
    expect(within(rowOf('LEGACY_TOKEN')).queryByRole('button', { name: /^copy/i })).not.toBeInTheDocument();
  });

  test('a role that may not read plain values sees the names and a notice', async () => {
    renderPage([app({ env: [{ name: 'API_BASE_URL', kind: 'literal' }] })]);
    await screen.findByTestId('variable-API_BASE_URL');
    await settle();
    const row = rowOf('API_BASE_URL');
    expect(row).toHaveTextContent('Hidden for your role');
    expect(within(row).queryByRole('button')).not.toBeInTheDocument();
  });

  test('a Viewer gets no edit link once the data is in', async () => {
    renderPage([API_APP], 'viewer');
    await screen.findByRole('heading', { name: 'api' });
    await settle();
    expect(screen.queryByRole('link', { name: /edit variables/i })).not.toBeInTheDocument();
  });

  test('each service links to its own variables editor', async () => {
    renderPage();
    const link = await screen.findByRole('link', { name: /edit variables of api/i });
    expect(link).toHaveAttribute('href', '/project/p1?service=app%3Aa1&tab=variables');
  });

  test('values never reach the address bar or the console', async () => {
    const log = vi.spyOn(console, 'log');
    const error = vi.spyOn(console, 'error');
    renderPage();
    await screen.findByTestId('variable-LEGACY_TOKEN');
    await userEvent.click(within(rowOf('LEGACY_TOKEN')).getByRole('button', { name: /reveal/i }));
    expect(globalThis.location.href).not.toContain('plain-but-credential-shaped');
    for (const spy of [log, error]) expect(JSON.stringify(spy.mock.calls)).not.toContain('plain-but-credential-shaped');
  });

  test('a project with no services says so', async () => {
    renderPage([]);
    expect(await screen.findByText(/no services with variables yet/i)).toBeInTheDocument();
  });

  test('a failed load says so', async () => {
    renderPage(new Error('down'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not load/i);
  });

  test('an install without app hosting says it is not offered, and never asks for the apps', async () => {
    renderPage([], 'developer', false, [], false);
    expect(await screen.findByTestId('variables-not-offered')).toHaveTextContent(/app hosting is not offered/i);
    await settle();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/projects/p1/apps/')).toBe(false);
  });

  test('server sites with variables are listed read-only, with a link to the site panel', async () => {
    renderPage([], 'developer', true, [SERVER_SITE, STATIC_SITE, EMPTY_SERVER_SITE]);
    expect(await screen.findByRole('heading', { name: 'storefront' })).toBeInTheDocument();
    expect(await screen.findByTestId('variable-MODE')).toHaveTextContent('edge');
    expect(rowOf('PAYMENTS')).toHaveTextContent('${{ shared.STRIPE }}');
    expect(screen.getByRole('link', { name: /edit variables of storefront/i })).toHaveAttribute('href', '/project/p1?service=site%3As1&tab=variables');
    await settle();
    expect(screen.queryByRole('heading', { name: 'docs' })).not.toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'blank' })).not.toBeInTheDocument();
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
  });

  test('a Viewer never asks for a site variables, the route being Developer only', async () => {
    renderPage([], 'viewer', true, [SERVER_SITE]);
    expect(await screen.findByText(/no services with variables yet/i)).toBeInTheDocument();
    await settle();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).includes('/env'))).toBe(false);
    expect(screen.queryByRole('heading', { name: 'storefront' })).not.toBeInTheDocument();
  });

  test('sites offered but server sites switched off never ask for them either', async () => {
    renderPage([API_APP], 'developer', true, [SERVER_SITE], true, false);
    await screen.findByRole('heading', { name: 'api' });
    await settle();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).startsWith('/projects/p1/sites'))).toBe(false);
  });

  test('an install without sites never asks for them', async () => {
    renderPage([API_APP], 'developer', true, [SERVER_SITE], false, true);
    await screen.findByRole('heading', { name: 'api' });
    await settle();
    expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).startsWith('/projects/p1/sites'))).toBe(false);
  });

  test('a site whose variables fail to load stays listed with an error and a retry', async () => {
    siteFaults.envFails.add('s1');
    renderPage([], 'developer', false, [SERVER_SITE]);
    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent(/storefront/);
    expect(alert).toHaveTextContent(/could not load/i);
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
    siteFaults.envFails.clear();
    await userEvent.click(screen.getByRole('button', { name: /retry/i }));
    expect(await screen.findByTestId('variable-MODE')).toHaveTextContent('edge');
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  test('a failed sites list is shown as an error, not as an empty project', async () => {
    siteFaults.listFails = true;
    renderPage([], 'developer', false, [SERVER_SITE]);
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not load/i);
    await settle();
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
  });

  test('while the sites are still loading it shows a loading state, not that there are no variables', async () => {
    siteFaults.listHangs = true;
    renderPage([], 'developer', false, [SERVER_SITE]);
    await screen.findByLabelText('Loading');
    await settle();
    expect(screen.getByLabelText('Loading')).toBeInTheDocument();
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
  });

  test('while a site variables are still loading it shows a loading state, not that there are none', async () => {
    siteFaults.envHangs = true;
    renderPage([], 'developer', false, [SERVER_SITE]);
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => String(url).endsWith('/s1/env'))).toBe(true));
    await settle();
    expect(screen.getByLabelText('Loading')).toBeInTheDocument();
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
  });
  test('while the role is still loading it shows a loading state, not that there are no variables', async () => {
    siteFaults.orgsHang = true;
    renderPage([], 'developer', false, [SERVER_SITE]);
    await waitFor(() => expect(vi.mocked(api.get).mock.calls.some(([url]) => url === '/orgs')).toBe(true));
    await settle();
    expect(screen.getByLabelText('Loading')).toBeInTheDocument();
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
  });

  test('a failed role lookup is shown as an error, not as an empty project', async () => {
    siteFaults.orgsFail = true;
    renderPage([], 'developer', false, [SERVER_SITE]);
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not check your role/i);
    expect(screen.queryByText(/no services with variables yet/i)).not.toBeInTheDocument();
  });
});
