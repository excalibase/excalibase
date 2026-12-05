import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { AppPreviewVariables } from './AppPreviewVariables';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({
  api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

const BASE = '/projects/proj-1/apps/app-1/previews';

const APP = {
  id: 'app-1',
  env: [
    { name: 'STRIPE_KEY', kind: 'secret' },
    { name: 'LOG_LEVEL', kind: 'literal', value: 'debug' },
  ],
};

function serve(features: Record<string, boolean>, variables: unknown[] = []) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/projects/proj-1/apps/app-1') return Promise.resolve({ data: APP } as never);
    if (url === '/config')
      return Promise.resolve({
        data: { deploymentMode: 'cloud', appHosting: true, features },
      } as never);
    if (url === BASE)
      return Promise.resolve({ data: { mode: 'pull-requests', variables } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderEditor(canAdmin = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <AppPreviewVariables projectId="proj-1" appId="app-1" canAdmin={canAdmin} />
    </QueryClientProvider>,
  );
}

beforeEach(() => vi.resetAllMocks());

describe('AppPreviewVariables', () => {
  test('shows nothing while the server has previews off', async () => {
    serve({ apppreviews: false });
    renderEditor();
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    await waitFor(() => expect(vi.mocked(api.get).mock.results.length).toBeGreaterThan(0));
    await Promise.all(vi.mocked(api.get).mock.results.map((result) => result.value));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByTestId('app-preview-variables')).toBeNull();
    expect(api.get).not.toHaveBeenCalledWith(BASE);
  });

  test('says a preview starts with none of the app variables and lists the shared ones', async () => {
    serve({ apppreviews: true }, [
      { name: 'LOG_LEVEL', from: 'app' },
      { name: 'KEY', from: 'own', kind: 'secret' },
    ]);
    renderEditor();
    expect(await screen.findByText(/gets none of this app/)).toBeTruthy();
    expect(screen.getByText('shared from the app')).toBeTruthy();
    expect(screen.getByText('own secret')).toBeTruthy();
  });

  test('an admin adds an own secret and the value is sent once, not shown again', async () => {
    serve({ apppreviews: true });
    vi.mocked(api.put).mockResolvedValue({
      data: { mode: 'pull-requests', variables: [{ name: 'KEY', from: 'own', kind: 'secret' }] },
    } as never);
    renderEditor();
    await screen.findByText('No preview variables.');
    const user = userEvent.setup();
    await user.type(screen.getByLabelText('Variable name'), 'KEY');
    await user.selectOptions(screen.getByLabelText('Where the value comes from'), 'own-secret');
    await user.type(screen.getByLabelText('Variable value'), 's3cret');
    await user.click(screen.getByRole('button', { name: 'Add' }));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${BASE}/variables`, {
        variables: [{ name: 'KEY', from: 'own', kind: 'secret', value: 's3cret' }],
      }),
    );
    expect(await screen.findByText('own secret')).toBeTruthy();
    expect(screen.queryByText('s3cret')).toBeNull();
  });

  test('a variable shared from the app sends no value', async () => {
    serve({ apppreviews: true });
    vi.mocked(api.put).mockResolvedValue({
      data: { mode: 'pull-requests', variables: [] },
    } as never);
    renderEditor();
    await screen.findByText('No preview variables.');
    const user = userEvent.setup();
    await user.type(screen.getByLabelText('Variable name'), 'LOG_LEVEL');
    await user.selectOptions(screen.getByLabelText('Where the value comes from'), 'app');
    await user.click(screen.getByRole('button', { name: 'Add' }));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${BASE}/variables`, {
        variables: [{ name: 'LOG_LEVEL', from: 'app' }],
      }),
    );
  });

  test('removing one sends the rest', async () => {
    serve({ apppreviews: true }, [
      { name: 'A', from: 'app' },
      { name: 'B', from: 'app' },
    ]);
    vi.mocked(api.put).mockResolvedValue({
      data: { mode: 'pull-requests', variables: [{ name: 'B', from: 'app' }] },
    } as never);
    renderEditor();
    await userEvent.setup().click(await screen.findByRole('button', { name: 'Remove A' }));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${BASE}/variables`, {
        variables: [{ name: 'B', from: 'app' }],
      }),
    );
  });

  test('a developer sees the list but no way to change it', async () => {
    serve({ apppreviews: true }, [{ name: 'A', from: 'app' }]);
    renderEditor(false);
    await screen.findByText('A');
    expect(screen.queryByRole('button', { name: 'Add' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Remove A' })).toBeNull();
  });

  test('a refused save says why', async () => {
    serve({ apppreviews: true });
    vi.mocked(api.put).mockRejectedValue({
      isAxiosError: true,
      response: { status: 400, data: { error: 'that variable cannot be shared' } },
    });
    renderEditor();
    await screen.findByText('No preview variables.');
    const user = userEvent.setup();
    await user.type(screen.getByLabelText('Variable name'), 'X');
    await user.selectOptions(screen.getByLabelText('Where the value comes from'), 'app');
    await user.click(screen.getByRole('button', { name: 'Add' }));
    expect((await screen.findByRole('alert')).textContent).toContain('cannot be shared');
  });

  test('sharing a production secret warns that pull request code can read it, a literal does not', async () => {
    serve({ apppreviews: true });
    renderEditor();
    await screen.findByText('No preview variables.');
    const user = userEvent.setup();
    await user.selectOptions(screen.getByLabelText('Where the value comes from'), 'app');
    await user.type(screen.getByLabelText('Variable name'), 'STRIPE_KEY');
    expect((await screen.findByTestId('app-preview-secret-warning')).textContent).toContain(
      'readable by pull request code',
    );
    await user.clear(screen.getByLabelText('Variable name'));
    await user.type(screen.getByLabelText('Variable name'), 'LOG_LEVEL');
    expect(screen.queryByTestId('app-preview-secret-warning')).toBeNull();
  });
});
