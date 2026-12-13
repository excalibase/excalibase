import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { SiteServerEnv } from './SiteServerEnv';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({
  api: { get: vi.fn(), put: vi.fn(), delete: vi.fn() },
}));

const ENV_URL = '/projects/proj-1/sites/site-1/env';
const SECRETS_URL = '/projects/proj-1/sites/server-secrets';
const SHARED_URL = '/projects/proj-1/shared-variables/';

function renderEnv(
  vars: Record<string, string>,
  secrets: { name: string; serverVisible: boolean }[] = [],
  shared: string[] = [],
) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === ENV_URL) return Promise.resolve({ data: { vars } } as never);
    if (url === SHARED_URL)
      return Promise.resolve({ data: { variables: shared.map((name) => ({ name })) } } as never);
    return Promise.resolve({ data: secrets } as never);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <SiteServerEnv projectId="proj-1" siteId="site-1" />
    </QueryClientProvider>,
  );
}

beforeEach(() => vi.resetAllMocks());

describe('SiteServerEnv', () => {
  test('shows the variables and says what the platform sets itself', async () => {
    renderEnv({ MODE: 'a' });
    expect(await screen.findByTestId('env-value-MODE')).toHaveValue('a');
    expect(screen.getByTestId('env-platform-note')).toHaveTextContent(/EXCALIBASE_URL/);
    expect(screen.getByTestId('env-platform-note')).toHaveTextContent(/EXCALIBASE_PUBLISHABLE_KEY/);
  });

  test('adding a variable sets that one name and says it applies on the next deploy', async () => {
    renderEnv({ MODE: 'a' });
    vi.mocked(api.put).mockResolvedValue({ data: { name: 'FEATURE_X' } } as never);
    await userEvent.type(await screen.findByTestId('env-new-name'), 'FEATURE_X');
    await userEvent.type(screen.getByTestId('env-new-value'), 'on');
    await userEvent.click(screen.getByTestId('env-add'));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(`${ENV_URL}/FEATURE_X`, { value: 'on' }));
    expect(await screen.findByTestId('env-saved')).toHaveTextContent(/next deploy/i);
  });

  test('removing a variable deletes that one name and sends no other', async () => {
    renderEnv({ A: '1', B: '2' });
    vi.mocked(api.delete).mockResolvedValue({ data: undefined } as never);
    await userEvent.click(await screen.findByTestId('env-remove-A'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith(`${ENV_URL}/A`));
    expect(api.put).not.toHaveBeenCalled();
  });

  test('the shared picker puts a reference in the value and the secret warning shows', async () => {
    renderEnv({}, [], ['STRIPE_KEY', 'API_URL']);
    vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
    await userEvent.selectOptions(await screen.findByTestId('env-shared-picker'), 'STRIPE_KEY');
    expect(screen.getByTestId('env-new-value')).toHaveValue('${{ shared.STRIPE_KEY }}');
    expect(screen.getByTestId('env-shared-warning')).toHaveTextContent(/runs in that Worker/i);
    await userEvent.type(screen.getByTestId('env-new-name'), 'STRIPE');
    await userEvent.click(screen.getByTestId('env-add'));
    await waitFor(() =>
      expect(api.put).toHaveBeenCalledWith(`${ENV_URL}/STRIPE`, { value: '${{ shared.STRIPE_KEY }}' }),
    );
  });

  test('with no shared variables there is no picker', async () => {
    renderEnv({ MODE: 'a' });
    await screen.findByTestId('env-value-MODE');
    await waitFor(() => expect(api.get).toHaveBeenCalledWith(SHARED_URL));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByTestId('env-shared-picker')).not.toBeInTheDocument();
  });

  test('a refused name shows the server reason', async () => {
    renderEnv({});
    vi.mocked(api.put).mockRejectedValue({
      response: { data: { error: 'EXCALIBASE_URL is reserved by the platform' } },
    });
    await userEvent.type(await screen.findByTestId('env-new-name'), 'EXCALIBASE_URL');
    await userEvent.click(screen.getByTestId('env-add'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/reserved by the platform/);
  });

  test('secrets are marked server-visible with a warning, and unmarking sends the rest', async () => {
    renderEnv({}, [
      { name: 'STRIPE_KEY', serverVisible: true },
      { name: 'DB_PASSWORD', serverVisible: false },
    ]);
    vi.mocked(api.put).mockResolvedValue({ data: [] } as never);
    expect(await screen.findByTestId('server-secrets-warning')).toHaveTextContent(
      /runs in that Worker/i,
    );
    expect(screen.getByTestId('server-secret-DB_PASSWORD')).not.toBeChecked();
    await userEvent.click(screen.getByTestId('server-secret-STRIPE_KEY'));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith(SECRETS_URL, { serverVisible: [] }));
  });

  test('an old error goes away once a later change is saved', async () => {
    renderEnv({ MODE: 'edge' });
    vi.mocked(api.put).mockRejectedValue({ response: { data: { error: 'EXCALIBASE_URL is reserved by the platform' } } });
    vi.mocked(api.delete).mockResolvedValue({ data: undefined } as never);
    await userEvent.type(await screen.findByTestId('env-new-name'), 'EXCALIBASE_URL');
    await userEvent.click(screen.getByTestId('env-add'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/reserved by the platform/);
    await userEvent.click(screen.getByTestId('env-remove-MODE'));
    await waitFor(() => expect(api.delete).toHaveBeenCalled());
    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument());
  });

  test('an old remove error goes away once a later add is saved', async () => {
    renderEnv({ MODE: 'edge' });
    vi.mocked(api.delete).mockRejectedValue({ response: { data: { error: 'could not remove' } } });
    vi.mocked(api.put).mockResolvedValue({ data: undefined } as never);
    await userEvent.click(await screen.findByTestId('env-remove-MODE'));
    expect(await screen.findByRole('alert')).toHaveTextContent(/could not remove/);
    await userEvent.type(screen.getByTestId('env-new-name'), 'OK_NAME');
    await userEvent.click(screen.getByTestId('env-add'));
    await waitFor(() => expect(api.put).toHaveBeenCalled());
    await waitFor(() => expect(screen.queryByRole('alert')).not.toBeInTheDocument());
  });
});
