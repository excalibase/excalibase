import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AppPreviewDatabase } from './AppPreviewDatabase';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

const BASE = '/projects/proj-1/apps/app-1/previews';

function serve(features: Record<string, boolean>, databaseRead = false) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/config')
      return Promise.resolve({
        data: { deploymentMode: 'cloud', appHosting: true, features },
      } as never);
    if (url === BASE)
      return Promise.resolve({ data: { mode: 'pull-requests', databaseRead } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderCard(canAdmin = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <AppPreviewDatabase projectId="proj-1" appId="app-1" canAdmin={canAdmin} />
    </QueryClientProvider>,
  );
}

beforeEach(() => vi.resetAllMocks());

describe('AppPreviewDatabase', () => {
  test('shows nothing while the server has previews off', async () => {
    serve({ apppreviews: false });
    renderCard();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await Promise.all(vi.mocked(api.get).mock.results.map((result) => result.value));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByTestId('app-preview-database')).toBeNull();
    expect(api.get).not.toHaveBeenCalledWith(BASE);
  });

  test('is off by default and says what turning it on means, in plain words', async () => {
    serve({ apppreviews: true });
    renderCard();
    expect(await screen.findByText('Database access is off.')).toBeTruthy();
    expect(screen.queryByText(/could read all data/)).toBeNull();
    await userEvent.setup().click(screen.getByRole('button', { name: 'Turn on' }));
    const warning = await screen.findByTestId('app-preview-database-warning');
    expect(warning.textContent).toContain('run code from pull requests');
    expect(warning.textContent).toContain('could read all data the read-only login can read');
    expect(warning.textContent).toContain('cannot write to tables');
    expect(warning.textContent).toContain('SECURITY DEFINER');
    expect(warning.textContent).toContain('runs with its owner');
    expect(warning.textContent).toContain('replica');
    expect(api.put).not.toHaveBeenCalled();
  });

  test('cancelling the warning sends nothing', async () => {
    serve({ apppreviews: true });
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Turn on' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByTestId('app-preview-database-warning')).toBeNull();
    expect(api.put).not.toHaveBeenCalled();
  });

  test('an admin who confirms turns it on, and it then reads as on', async () => {
    serve({ apppreviews: true });
    vi.mocked(api.put).mockResolvedValue({
      data: { mode: 'pull-requests', databaseRead: true },
    } as never);
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Turn on' }));
    await user.click(screen.getByRole('button', { name: 'Turn on database access' }));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${BASE}/database`, { enabled: true }),
    );
    expect(await screen.findByText('Database access is on.')).toBeTruthy();
    expect(screen.queryByTestId('app-preview-database-warning')).toBeNull();
  });

  test('turning it off needs no warning and says the logins are taken back', async () => {
    serve({ apppreviews: true }, true);
    vi.mocked(api.put).mockResolvedValue({
      data: { mode: 'pull-requests', databaseRead: false },
    } as never);
    renderCard();
    const user = userEvent.setup();
    expect(await screen.findByText('Database access is on.')).toBeTruthy();
    await user.click(screen.getByRole('button', { name: 'Turn off' }));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${BASE}/database`, { enabled: false }),
    );
    expect(await screen.findByText('Database access is off.')).toBeTruthy();
  });

  test('a refusal from the server is shown and the setting stays off', async () => {
    serve({ apppreviews: true });
    vi.mocked(api.put).mockRejectedValue({
      response: { data: { error: 'previews can read a Postgres database only for now' } },
    });
    renderCard();
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Turn on' }));
    await user.click(screen.getByRole('button', { name: 'Turn on database access' }));
    expect((await screen.findByRole('alert')).textContent).toContain(
      'Postgres database only for now',
    );
    expect(screen.getByText('Database access is off.')).toBeTruthy();
  });

  test('a member below Admin sees the state and has no button', async () => {
    serve({ apppreviews: true }, true);
    renderCard(false);
    expect(await screen.findByText('Database access is on.')).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();
  });
});
