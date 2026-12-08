import { describe, test, expect, beforeEach, vi, afterEach } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { useDatabaseDeletion } from './useDatabaseDeletion';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), delete: vi.fn() } }));

let multi: boolean;

function Page({ onDeleted }: { readonly onDeleted?: () => void }) {
  const { requestDelete, modal } = useDatabaseDeletion(onDeleted);
  return (
    <div>
      {modal}
      <button onClick={() => void requestDelete('db-2')}>delete</button>
    </div>
  );
}

function mount(onDeleted?: () => void) {
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <Page onDeleted={onDeleted} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe('the delete the instance pages offer', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockImplementation((url: string) => {
      if (url === '/config')
        return Promise.resolve({
          data: {
            deploymentMode: 'cloud',
            appHosting: true,
            features: { projectcontainers: true, multidatabase: multi },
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
              services: [
                { kind: 'database', id: 'db-1', name: 'shop', status: 'ACTIVE' },
                { kind: 'database', id: 'db-2', name: 'ledger', status: 'ACTIVE' },
              ],
            },
          ],
        } as never);
      if (url === '/provision')
        return Promise.resolve({
          data: [
            { projectId: 'db-1', databaseName: 'shop_db' },
            { projectId: 'db-2', databaseName: 'ledger_db' },
          ],
        } as never);
      return Promise.resolve({ data: [] } as never);
    });
    vi.mocked(api.delete).mockResolvedValue({ data: { status: 'PENDING_DELETION' } } as never);
  });
  afterEach(() => vi.restoreAllMocks());

  test('flag off: the confirm box it always was, with nothing said of other databases', async () => {
    multi = false;
    const confirmBox = vi.spyOn(window, 'confirm').mockReturnValue(true);
    mount();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    fireEvent.click(screen.getByText('delete'));
    expect(confirmBox).toHaveBeenCalledWith(expect.stringContaining('Delete db-2?'));
    await vi.waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(vi.mocked(api.delete).mock.calls[0][1]).not.toHaveProperty('data');
  });

  test('flag on: the modal names the database, and the window confirm is never used', async () => {
    multi = true;
    const confirmBox = vi.spyOn(window, 'confirm').mockReturnValue(true);
    mount();
    await vi.waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await new Promise((resolve) => setTimeout(resolve, 80));
    fireEvent.click(screen.getByText('delete'));
    fireEvent.change(await screen.findByPlaceholderText('ledger'), { target: { value: 'ledger' } });
    fireEvent.click(screen.getByRole('button', { name: /Delete database/ }));
    await vi.waitFor(() => expect(api.delete).toHaveBeenCalled());
    expect(confirmBox).not.toHaveBeenCalled();
    expect(vi.mocked(api.delete).mock.calls[0][1]).toMatchObject({ data: { lastDatabase: false } });
  });
});
