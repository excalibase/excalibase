import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { DangerZone } from './SettingsPage';
import { api } from '../api/client';
import type { DatabaseInstance } from '../types';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const database = (id: string, name: string) => ({ kind: 'database', id, name, status: 'ACTIVE' });
const app = { kind: 'app', id: 'web', name: 'web', status: 'RUNNING' };
let services: ReturnType<typeof database>[];

beforeEach(() => {
  vi.clearAllMocks();
  services = [database('db-1', 'shop'), database('db-2', 'ledger')];
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config')
      return Promise.resolve({
        data: {
          deploymentMode: 'cloud',
          features: { projectcontainers: true, multidatabase: true },
        },
      } as never);
    if (url === '/projects')
      return Promise.resolve({
        data: [
          {
            id: 'prj-1',
            orgId: 'o',
            name: 'shop',
            status: 'ACTIVE',
            namespace: 'n',
            createdAt: 'x',
            services,
          },
        ],
      } as never);
    if (url === '/provision')
      return Promise.resolve({ data: [{ projectId: 'db-2', databaseName: 'ledger_db' }] } as never);
    return Promise.resolve({ data: [] } as never);
  });
});

function show() {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <DangerZone
          project={{ projectId: 'db-2', status: 'ACTIVE' } as DatabaseInstance}
          protectedFromDeletion={false}
          onDelete={() => undefined}
          deleting={false}
          deleteError={null}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('Danger Zone of a database among several', () => {
  test('names the database and says the project and its other databases stay', async () => {
    show();
    expect(await screen.findByRole('button', { name: /Delete database ledger/ })).toBeTruthy();
    expect(screen.getByTestId('deletion-grace-note').textContent).toContain(
      'The project shop and its other databases stay',
    );
  });

  test('with one database it is the Danger Zone it always was', async () => {
    services = [database('db-2', 'ledger'), app as never];
    show();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects'));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision'));
    expect(await screen.findByRole('button', { name: /Delete Project/ })).toBeTruthy();
    expect(screen.getByTestId('deletion-grace-note').textContent).toContain(
      'Deleting stops this project',
    );
  });
});
