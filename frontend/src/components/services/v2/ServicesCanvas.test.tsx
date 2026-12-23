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
