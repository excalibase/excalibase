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

  test.each([true, false])('its card is marked Beta (phone: %s), and a Postgres card is not', (phone) => {
    vi.stubGlobal('matchMedia', () => ({ matches: phone, addEventListener: vi.fn(), removeEventListener: vi.fn() }));
    const view = (shown: ProjectServices) => (
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter><ServicesCanvas projectId="p1" services={shown} to={() => '/project/p1'} /></MemoryRouter>
      </QueryClientProvider>
    );
    const { unmount } = render(view(mysql));
    expect(screen.getByRole('link', { name: /Database.*MySQL 8\.4\.10.*Beta/ })).toBeInTheDocument();
    unmount();
    render(view(services));
    expect(screen.getByRole('link', { name: /Database.*Postgres 17/ })).not.toHaveTextContent('Beta');
  });
});
