import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { DeleteDatabaseModal } from './DeleteDatabaseModal';
import { api } from '../../api/client';
import type { DatabaseInstance } from '../../types';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const LEGACY_MESSAGE = 'legacy message';
const database = (id: string, name: string, databaseName: string) => ({
  kind: 'database',
  id,
  name,
  status: 'ACTIVE',
  databaseName,
});
const instance = (id: string, databaseName: string) => ({
  projectId: id,
  projectName: id,
  databaseName,
  status: 'ACTIVE',
});

interface World {
  multi: boolean;
  services: { kind: string; id: string; name: string; status: string }[];
  apps: Record<string, unknown>[];
}
let world: World;

function install() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config') {
      return Promise.resolve({
        data: {
          deploymentMode: 'cloud',
          features: { projectcontainers: true, multidatabase: world.multi },
        },
      } as never);
    }
    if (url === '/projects') {
      return Promise.resolve({
        data: [
          {
            id: 'prj-1',
            orgId: 'o1',
            name: 'shop',
            status: 'ACTIVE',
            namespace: 'n',
            createdAt: 'x',
            services: world.services,
          },
        ],
      } as never);
    }
    if (url === '/provision')
      return Promise.resolve({
        data: [instance('db-1', 'shop_db'), instance('db-2', 'ledger_db')],
      } as never);
    if (url.endsWith('/apps/')) return Promise.resolve({ data: world.apps } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function open(projectId: string, onConfirm = vi.fn()) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <DeleteDatabaseModal
          open
          project={{ projectId, projectName: projectId } as DatabaseInstance}
          legacyMessage={LEGACY_MESSAGE}
          onClose={() => undefined}
          onConfirm={onConfirm}
          loading={false}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return onConfirm;
}

const two = [
  database('db-1', 'shop', 'shop_db'),
  database('db-2', 'ledger', 'ledger_db'),
  { kind: 'app', id: 'web', name: 'web', status: 'RUNNING' },
];

describe('DeleteDatabaseModal', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    world = { multi: true, services: two, apps: [] };
    install();
  });

  test('one database: the modal is what it was, typing the project id', async () => {
    world.services = [two[0]];
    open('db-1');
    expect(await screen.findByText(LEGACY_MESSAGE)).toBeTruthy();
    expect(screen.getByPlaceholderText('db-1')).toBeTruthy();
  });

  test('the flag off: the modal is what it was', async () => {
    world.multi = false;
    open('db-2');
    expect(await screen.findByText(LEGACY_MESSAGE)).toBeTruthy();
    expect(screen.getByPlaceholderText('db-2')).toBeTruthy();
  });

  test('several databases: names which database goes and what stays, and asks for the database name', async () => {
    open('db-2');
    await waitFor(() => expect(screen.queryByText(LEGACY_MESSAGE)).toBeNull());
    const text = document.body.textContent ?? '';
    expect(text).toContain('Delete database ledger');
    expect(text).toContain('ledger_db');
    expect(text).toContain('shop');
    expect(text).toMatch(/stays/);
    expect(text).toMatch(/apps, files and members/);
    expect(screen.getByPlaceholderText('ledger')).toBeTruthy();
    expect(screen.queryByPlaceholderText('db-2')).toBeNull();
  });

  test('several databases: the project id does not confirm, the database name does', async () => {
    const onConfirm = open('db-2');
    const input = await screen.findByPlaceholderText('ledger');
    fireEvent.change(input, { target: { value: 'db-2' } });
    const button = screen.getByRole('button', { name: /Delete database/ });
    expect((button as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(input, { target: { value: 'ledger' } });
    expect((button as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(button);
    expect(onConfirm).toHaveBeenCalled();
  });

  test('several databases: says which apps read the database that goes', async () => {
    world.apps = [
      {
        id: 'web',
        name: 'web',
        env: [
          {
            name: 'LEDGER_URL',
            kind: 'reference',
            reference: {
              sourceKind: 'database',
              sourceName: 'ledger_db',
              variable: 'DATABASE_URL',
            },
          },
        ],
      },
    ];
    open('db-2');
    expect(await screen.findByText(/read it: web/)).toBeTruthy();
  });

  test('the last database of a project says the apps, files and members go too', async () => {
    world.services = [two[1], two[2]];
    open('db-2');
    expect(await screen.findByText(/last database/)).toBeTruthy();
    expect(document.body.textContent).toMatch(/apps, files and members go with it/);
    expect(screen.getByPlaceholderText('db-2')).toBeTruthy();
  });
});
