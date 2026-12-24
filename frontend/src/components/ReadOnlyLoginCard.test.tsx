import { useHeldSecret } from '../stores/held-secret';
import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ReadOnlyLoginCard } from './ReadOnlyLoginCard';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const settings = { projectId: 'p-1', canChange: true, maxCopies: 3, readLoginOffered: true, instances: 1 };

function card(client: QueryClient, options: { readerUsername?: string; engine?: string }) {
  return (
    <QueryClientProvider client={client}>
      <ReadOnlyLoginCard projectId="p-1" readerUsername={options.readerUsername} engine={options.engine} />
    </QueryClientProvider>
  );
}

function renderCard(options: { readerUsername?: string; settings?: object; engine?: string } = {}) {
  vi.mocked(api.get).mockResolvedValue({ data: options.settings ?? settings } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  const view = render(card(client, options));
  return Object.assign(client, { rerenderWith: (next: { readerUsername?: string }) => view.rerender(card(client, { ...options, ...next })) });
}

// The settings must have loaded, or an absent button proves nothing.
async function settingsLoaded(client: QueryClient) {
  await waitFor(() => expect(client.getQueryData(['cluster-settings', 'p-1'])).toBeDefined());
}

describe('read-only login card', () => {
  beforeEach(() => vi.clearAllMocks());

  test('names the login and says where it signs in when the project has one', () => {
    renderCard({ readerUsername: 'excalibase_reader' });
    expect(screen.getByTestId('conn-reader-username')).toHaveTextContent('excalibase_reader');
    expect(screen.getByText(/read every table and change nothing/i)).toBeInTheDocument();
    expect(screen.queryByTestId('read-login-create-btn')).not.toBeInTheDocument();
  });

  test('offers to create the login for an Admin when the project has none', async () => {
    renderCard();
    expect(await screen.findByTestId('read-login-create-btn')).toBeInTheDocument();
  });

  test('offers nothing while the server does not offer the login', async () => {
    await settingsLoaded(renderCard({ settings: { ...settings, readLoginOffered: false } }));
    expect(screen.queryByTestId('read-login-create-btn')).not.toBeInTheDocument();
  });

  test('offers nothing to a caller who cannot change the database', async () => {
    await settingsLoaded(renderCard({ settings: { ...settings, canChange: false } }));
    expect(screen.queryByTestId('read-login-create-btn')).not.toBeInTheDocument();
  });

  test('creates the login and shows its password once', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { username: 'excalibase_reader', password: 'pw-once-123' } } as never);
    renderCard();
    await userEvent.click(await screen.findByTestId('read-login-create-btn'));
    expect(await screen.findByTestId('read-login-password')).toHaveTextContent('pw-once-123');
    expect(useHeldSecret.getState().holders).toContain('read-login-password');
    expect(api.post).toHaveBeenCalledWith('/provision/p-1/read-login');
    expect(screen.getByText(/shown once/i)).toBeInTheDocument();
  });

  test('keeps the password on screen when the credentials refresh brings the login name', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { username: 'excalibase_reader', password: 'pw-once-123' } } as never);
    const client = renderCard();
    await userEvent.click(await screen.findByTestId('read-login-create-btn'));
    expect(await screen.findByTestId('read-login-password')).toBeInTheDocument();
    client.rerenderWith({ readerUsername: 'excalibase_reader' });
    expect(screen.getByTestId('read-login-password')).toHaveTextContent('pw-once-123');
  });

  test('asks nothing of the cluster for a MySQL project without the login', () => {
    renderCard({ engine: 'mysql' });
    expect(api.get).not.toHaveBeenCalled();
    expect(screen.queryByTestId('read-login-create-btn')).not.toBeInTheDocument();
  });

  test('says why when the login cannot be created', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'the project already has a read-only login' } } });
    renderCard();
    await userEvent.click(await screen.findByTestId('read-login-create-btn'));
    expect(await screen.findByText(/already has a read-only login/i)).toBeInTheDocument();
    expect(screen.queryByTestId('read-login-password')).not.toBeInTheDocument();
  });
});
