import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AppStep } from './AppStep';
import { api } from '../../../../api/client';

vi.mock('../../../trust/VerifyAccountCard', () => ({ VerifyAccountCard: () => <div data-testid="verify-account-card" /> }));
vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const created = { id: 'api', projectId: 'p1', name: 'api', image: 'x', env: [], port: 8080, replicas: 1, tier: 'FREE', status: 'PROVISIONING', version: 1 };

function setup(over: { registries?: string[]; databaseName?: string; createError?: unknown; deployError?: unknown; fit?: unknown } = {}) {
  vi.clearAllMocks();
  vi.mocked(api.get).mockImplementation((async (url: string) => {
    if (url.includes('registry-credentials')) return { data: (over.registries ?? []).map((registry) => ({ registry })) };
    if (url.includes('app-templates')) return { data: over.fit ? [{ fit: over.fit }] : [] };
    return { data: [] };
  }) as never);
  vi.mocked(api.post).mockImplementation((async (url: string) => {
    if (over.createError && url.endsWith('/apps/')) throw over.createError;
    if (over.deployError && url.endsWith('/deploy')) throw over.deployError;
    return { data: created };
  }) as never);
  vi.mocked(api.put).mockResolvedValue({ data: {} } as never);
  const props = { onBack: vi.fn(), onCancel: vi.fn(), onCreated: vi.fn(), onPartial: vi.fn(), onDeployFailed: vi.fn() };
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <MemoryRouter>
        <AppStep projectId="p1" name="api" databaseName={'databaseName' in over ? over.databaseName : 'appdb'} {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return { ...props, user: userEvent.setup() };
}

const posted = () => vi.mocked(api.post).mock.calls.find(([url]) => String(url).endsWith('/apps/'));

describe('AppStep', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows the image, port, health check and start command fields', () => {
    setup();
    expect(screen.getByLabelText('Image')).toBeInTheDocument();
    expect(screen.getByLabelText('Port')).toHaveValue('8080');
    expect(screen.getByLabelText('Health check path')).toBeInTheDocument();
    expect(screen.getByLabelText(/Start command/)).toHaveAttribute('placeholder', 'Use the image default');
    expect(screen.getByRole('button', { name: 'Deploy app' })).toBeInTheDocument();
  });

  test('states the size an app really gets on the plan, not the database size', async () => {
    setup({ fit: { plan: 'FREE', appCpu: '250m', appMemory: '256Mi' } });
    expect(await screen.findByText(/each app gets 0\.25 vCPU · 256 MiB/)).toBeInTheDocument();
    expect(screen.queryByText(/0\.5 vCPU/)).toBeNull();
  });

  test('deploys the image with its port, health check path and start command', async () => {
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1.4');
    await user.clear(screen.getByLabelText('Port'));
    await user.type(screen.getByLabelText('Port'), '3000');
    await user.type(screen.getByLabelText('Health check path'), '/healthz');
    await user.type(screen.getByLabelText(/Start command/), 'node server.js --port 3000');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalledWith(created));
    expect(posted()?.[1]).toMatchObject({ name: 'api', image: 'ghcr.io/me/api:1.4', port: 3000, healthCheckPath: '/healthz', args: ['node', 'server.js', '--port', '3000'] });
  });

  test('sends no args when the start command is empty', async () => {
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(posted()?.[1]).not.toHaveProperty('args');
  });

  test('an image without a tag is refused before anything is sent', async () => {
    const { user } = setup();
    await user.type(screen.getByLabelText('Image'), 'nginx');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByText(/Add a tag or digest/)).toBeInTheDocument();
    expect(posted()).toBeUndefined();
  });

  test('an unclosed quote in the start command is refused', async () => {
    const { user } = setup();
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.type(screen.getByLabelText(/Start command/), 'sh -c "echo');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByText('Close the quote in the start command.')).toBeInTheDocument();
    expect(posted()).toBeUndefined();
  });

  test('lists the project saved logins beside Public image and Add a login', async () => {
    setup({ registries: ['ghcr.io'] });
    const select = screen.getByLabelText('Registry login');
    await waitFor(() => expect(within(select).getByRole('option', { name: 'ghcr.io · saved login' })).toBeInTheDocument());
    expect(within(select).getByRole('option', { name: 'Public image' })).toBeInTheDocument();
    expect(within(select).getByRole('option', { name: '+ Add a login' })).toBeInTheDocument();
  });

  test('a saved login for another registry blocks the deploy', async () => {
    const { user } = setup({ registries: ['ghcr.io'] });
    await user.type(screen.getByLabelText('Image'), 'docker.io/me/api:1');
    await waitFor(() => expect(screen.getByRole('option', { name: 'ghcr.io · saved login' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Registry login'), 'ghcr.io');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByText('This login is for ghcr.io, but the image is on docker.io.')).toBeInTheDocument();
    expect(posted()).toBeUndefined();
  });

  test('a saved login for the image registry deploys', async () => {
    const { user, onCreated } = setup({ registries: ['ghcr.io'] });
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1');
    await waitFor(() => expect(screen.getByRole('option', { name: 'ghcr.io · saved login' })).toBeInTheDocument());
    await user.selectOptions(screen.getByLabelText('Registry login'), 'ghcr.io');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(api.put).not.toHaveBeenCalled();
  });

  test('a new login is saved for the image registry before the app is created', async () => {
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1');
    await user.selectOptions(screen.getByLabelText('Registry login'), 'add');
    expect(screen.getByLabelText('Registry')).toHaveValue('ghcr.io');
    await user.type(screen.getByLabelText('Username'), 'me');
    await user.type(screen.getByLabelText('Password or token'), 'tok-123');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(api.put).toHaveBeenCalledWith('/projects/p1/registry-credentials/ghcr.io', { username: 'me', password: 'tok-123' });
    const put = vi.mocked(api.put).mock.invocationCallOrder[0];
    expect(put).toBeLessThan(vi.mocked(api.post).mock.invocationCallOrder[0]);
  });

  test('a new login with no username is refused and nothing is saved', async () => {
    const { user } = setup();
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1');
    await user.selectOptions(screen.getByLabelText('Registry login'), 'add');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByText('Enter the username and the password or token for this login.')).toBeInTheDocument();
    expect(api.put).not.toHaveBeenCalled();
    expect(posted()).toBeUndefined();
  });

  test('a variable can reference the database and is sent as a reference', async () => {
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.type(screen.getByLabelText('New variable name'), 'DATABASE_URL');
    await user.selectOptions(screen.getByLabelText('Reference'), 'DATABASE_URL');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(posted()?.[1]).toMatchObject({ env: [{ name: 'DATABASE_URL', kind: 'reference', reference: { sourceKind: 'database', sourceName: 'appdb', variable: 'DATABASE_URL' } }] });
    expect(screen.getByLabelText('Reference')).toBeInTheDocument();
  });

  test('a project with no database offers no reference', () => {
    setup({ databaseName: undefined });
    expect(screen.getByLabelText('Reference')).toBeDisabled();
  });

  test('a credential-like name is stored as a secret, never as a plain value', async () => {
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.type(screen.getByLabelText('New variable name'), 'API_KEY');
    await user.type(screen.getByLabelText('New variable value'), 'sk-123');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(JSON.stringify(posted()?.[1])).not.toContain('sk-123');
    expect(vi.mocked(api.put).mock.calls.some(([url, body]) => String(url).includes('secret') && JSON.stringify(body).includes('sk-123'))).toBe(true);
  });

  test('a plain variable is sent as a plain value', async () => {
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.type(screen.getByLabelText('New variable name'), 'LOG_LEVEL');
    await user.type(screen.getByLabelText('New variable value'), 'debug');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(posted()?.[1]).toMatchObject({ env: [{ name: 'LOG_LEVEL', kind: 'literal', value: 'debug' }] });
  });

  test('a row can be removed', async () => {
    const { user } = setup();
    await user.type(screen.getByLabelText('New variable name'), 'LOG_LEVEL');
    await user.type(screen.getByLabelText('New variable value'), 'debug');
    await user.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(screen.getByText('LOG_LEVEL')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Remove LOG_LEVEL' }));
    expect(screen.queryByText('LOG_LEVEL')).not.toBeInTheDocument();
  });

  test('a refused create says why and keeps what was typed', async () => {
    const error = Object.assign(new Error('x'), { response: { status: 409, data: { error: 'An app named api already exists' } } });
    const { user, onCreated } = setup({ createError: error });
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('An app named api already exists');
    expect(onCreated).not.toHaveBeenCalled();
    expect(screen.getByLabelText('Image')).toHaveValue('nginx:1.27');
  });

  test('an unverified account is pointed at verification', async () => {
    const error = Object.assign(new Error('x'), { response: { status: 403, data: { code: 'trust_required', error: 'verify' } } });
    const { user } = setup({ createError: error });
    await user.type(screen.getByLabelText('Image'), 'nginx:1.27');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    expect(await screen.findByTestId('verify-account-card')).toBeInTheDocument();
  });

  test('Back and Cancel report to the dialog', async () => {
    const { user, onBack, onCancel } = setup();
    await user.click(screen.getByRole('button', { name: 'Back' }));
    await user.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onBack).toHaveBeenCalledTimes(1);
    expect(onCancel).toHaveBeenCalledTimes(1);
  });
});

describe('"Deploy app" deploys the app (EXC-1035 U19)', () => {
  const deploys = () => vi.mocked(api.post).mock.calls.filter(([url]) => String(url).endsWith('/deploy'));
  const fill = async (user: ReturnType<typeof userEvent.setup>) => {
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1.4');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
  };

  test('creates the app and then starts its first deploy', async () => {
    const { user, onCreated } = setup();
    await fill(user);
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(deploys().map(([url]) => url)).toEqual(['/projects/p1/apps/api/deploy']);
  });

  test('a create that is refused deploys nothing', async () => {
    const { user } = setup({ createError: new Error('no room') });
    await fill(user);
    expect(await screen.findByRole('alert')).toBeInTheDocument();
    expect(deploys()).toHaveLength(0);
  });

  test('a deploy that is refused still opens the app that now exists, and says why', async () => {
    const { user, onCreated, onPartial, onDeployFailed } = setup({ deployError: { response: { status: 409, data: { error: 'no capacity right now' } } } });
    await fill(user);
    await waitFor(() => expect(onDeployFailed).toHaveBeenCalledWith(expect.objectContaining({ id: 'api' }), 'The app was created, but the deploy did not start: no capacity right now'));
    expect(onCreated).not.toHaveBeenCalled();
    expect(onPartial).not.toHaveBeenCalled();
  });
});

describe('the deploy list after "Deploy app" (EXC-1035 U19)', () => {
  test('is read again, so the new app does not keep saying it was never deployed', async () => {
    const stale = vi.spyOn(QueryClient.prototype, 'invalidateQueries');
    const { user, onCreated } = setup();
    await user.type(screen.getByLabelText('Image'), 'ghcr.io/me/api:1.4');
    await user.click(screen.getByRole('button', { name: 'Deploy app' }));
    await waitFor(() => expect(onCreated).toHaveBeenCalled());
    expect(stale).toHaveBeenCalledWith({ queryKey: ['apps', 'p1', 'api', 'deploys'] });
    stale.mockRestore();
  });
});
