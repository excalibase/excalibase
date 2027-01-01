import { afterEach, describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ServicesCanvas } from './ServicesCanvas';
import { serviceKey } from './panelState';
import type { ProjectServices } from './useProjectServices';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn().mockResolvedValue([]) } }));

const services: ProjectServices = {
  database: { projectId: 'p1', status: 'ACTIVE', tier: 'FREE', databaseType: 'POSTGRESQL', postgresVersion: '17' } as ProjectServices['database'],
  apps: [], sites: [], buckets: [{ id: 'b', name: 'avatars', public: false } as never], functions: [], appHosting: true, sitesOn: true,
  storageOffered: true, functionsOffered: false, canDevelop: true, canAdmin: true, loading: false, error: undefined,
};

function show(phone: boolean) {
  vi.stubGlobal('matchMedia', () => ({ matches: phone, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <ServicesCanvas projectId="p1" services={services} to={(service) => `/project/p1?service=${serviceKey(service)}`} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe('ServicesCanvas', () => {
  test('on a phone it is a list whose cards open the same panels', () => {
    show(true);
    expect(screen.getByRole('list', { name: 'Services' })).toBeInTheDocument();
    expect(screen.getByRole('link', { name: /Database/ })).toHaveAttribute('href', '/project/p1?service=database');
    expect(screen.getByRole('link', { name: /avatars/ })).toHaveAttribute('href', '/project/p1?service=storage:avatars');
    expect(screen.queryByRole('button', { name: 'Fit' })).toBeNull();
  });

  test('on a wider screen it is the canvas', () => {
    show(false);
    expect(screen.getByRole('region', { name: 'Services canvas' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Fit' })).toBeInTheDocument();
    expect(screen.queryByRole('region', { name: 'Services list' })).toBeNull();
  });
});

describe('ServicesCanvas, a MySQL database', () => {
  const mysql = { ...services, database: { ...services.database!, databaseType: 'MYSQL', postgresVersion: undefined, mysqlVersion: '8.4.10' } as ProjectServices['database'] };

  test.each([true, false])('its card is marked Alpha (phone: %s), and a Postgres card is not', (phone) => {
    vi.stubGlobal('matchMedia', () => ({ matches: phone, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
    const view = (shown: ProjectServices) => (
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter><ServicesCanvas projectId="p1" services={shown} to={() => '/project/p1'} /></MemoryRouter>
      </QueryClientProvider>
    );
    const { unmount } = render(view(mysql));
    expect(screen.getByRole('link', { name: /Database.*MySQL 8\.4\.10.*Alpha/ })).toBeInTheDocument();
    unmount();
    render(view(services));
    expect(screen.getByRole('link', { name: /Database.*Postgres 17/ })).not.toHaveTextContent(/Alpha|Beta/);
  });
});

describe('ServicesCanvas, apps and functions', () => {
  const app = { id: 'api', projectId: 'p1', name: 'api', image: 'ghcr.io/me/api:1', env: [], status: 'ACTIVE' } as never;
  const site = { id: 'web', projectId: 'p1', name: 'web', hostname: 'web.example.test' } as never;

  test.each([true, false])('apps are marked Alpha, functions Beta (phone: %s); a site, a bucket and Postgres are not', (phone) => {
    vi.stubGlobal('matchMedia', () => ({ matches: phone, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter><ServicesCanvas projectId="p1" services={{ ...services, apps: [app], sites: [site], functionsOffered: true }} to={(service) => `/project/p1?service=${serviceKey(service)}`} /></MemoryRouter>
      </QueryClientProvider>,
    );
    const card = (service: string) => screen.getAllByRole('link').find((link) => link.getAttribute('href') === `/project/p1?service=${service}`)!;
    expect(card('app:api')).toHaveTextContent('Alpha');
    expect(card('app:api')).not.toHaveTextContent('Beta');
    expect(card('functions')).toHaveTextContent('Beta');
    for (const other of ['database', 'site:web', 'storage:avatars']) expect(card(other)).not.toHaveTextContent(/Alpha|Beta/);
  });
});
