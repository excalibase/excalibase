import { describe, test, expect, vi, beforeEach } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DeployPolicyCard } from './DeployPolicyCard';
import { api } from '../../api/client';
import type { App } from '../../api/apps';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), patch: vi.fn() } }));

const app: App = {
  id: 'app-1',
  projectId: 'proj-1',
  name: 'web',
  image: 'ghcr.io/acme/web:main',
  env: [],
  port: 8080,
  replicas: 1,
  tier: 'STANDARD',
  status: 'ACTIVE',
  version: 4,
  createdAt: '2026-09-20T10:00:00Z',
  updatedAt: '2026-09-20T10:00:00Z',
};

function mount(overrides: Partial<App> = {}, canEdit = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <DeployPolicyCard app={{ ...app, ...overrides }} canEdit={canEdit} />
    </QueryClientProvider>,
  );
}

const command = () => screen.getByTestId('predeploy-command');

describe('DeployPolicyCard', () => {
  beforeEach(() => vi.clearAllMocks());

  test('shows what is set, one argument per line', () => {
    mount({ preDeployCommand: ['npm', 'run', 'migrate'], preDeployTimeoutSeconds: 120, deployTimeoutSeconds: 600 });
    expect(command()).toHaveValue('npm\nrun\nmigrate');
    expect(screen.getByTestId('predeploy-timeout')).toHaveValue(120);
    expect(screen.getByTestId('deploy-timeout')).toHaveValue(600);
  });

  test('saving sends the arguments and timeouts at the version the page loaded', async () => {
    vi.mocked(api.patch).mockResolvedValue({ data: { ...app, version: 5 } } as never);
    mount();
    fireEvent.change(command(), { target: { value: 'npm\n\n run \nmigrate\n' } });
    fireEvent.change(screen.getByTestId('predeploy-timeout'), { target: { value: '120' } });
    fireEvent.change(screen.getByTestId('deploy-timeout'), { target: { value: '600' } });
    fireEvent.click(screen.getByTestId('deploy-policy-save'));
    await waitFor(() =>
      expect(api.patch).toHaveBeenCalledWith(
        '/projects/proj-1/apps/app-1',
        { preDeployCommand: ['npm', 'run', 'migrate'], preDeployTimeoutSeconds: 120, deployTimeoutSeconds: 600 },
        { headers: { 'If-Match': '4' } },
      ),
    );
    expect(await screen.findByTestId('deploy-policy-saved')).toHaveTextContent(/next deploy/i);
  });

  test('an empty box and empty numbers clear the settings', async () => {
    vi.mocked(api.patch).mockResolvedValue({ data: app } as never);
    mount({ preDeployCommand: ['migrate'], deployTimeoutSeconds: 90 });
    fireEvent.change(command(), { target: { value: '' } });
    fireEvent.change(screen.getByTestId('deploy-timeout'), { target: { value: '' } });
    fireEvent.click(screen.getByTestId('deploy-policy-save'));
    await waitFor(() =>
      expect(api.patch).toHaveBeenCalledWith(
        '/projects/proj-1/apps/app-1',
        { preDeployCommand: [], preDeployTimeoutSeconds: 0, deployTimeoutSeconds: 0 },
        { headers: { 'If-Match': '4' } },
      ),
    );
  });

  test.each([
    ['deploy-timeout', '5', /between 30 and 1800/],
    ['deploy-timeout', '99999', /between 30 and 1800/],
    ['predeploy-timeout', '1', /between 10 and 1800/],
  ])('%s of %s is refused before anything is sent', (testId, value, message) => {
    mount();
    fireEvent.change(screen.getByTestId(testId), { target: { value } });
    fireEvent.click(screen.getByTestId('deploy-policy-save'));
    expect(screen.getByRole('alert')).toHaveTextContent(message);
    expect(api.patch).not.toHaveBeenCalled();
  });

  test('a server refusal shows its reason', async () => {
    vi.mocked(api.patch).mockRejectedValue({
      message: 'Request failed with status code 412',
      response: { status: 412, data: { error: 'the app was changed by someone else', status: 412 } },
    });
    mount();
    fireEvent.change(command(), { target: { value: 'migrate' } });
    fireEvent.click(screen.getByTestId('deploy-policy-save'));
    expect(await screen.findByRole('alert')).toHaveTextContent('the app was changed by someone else');
  });

  test('a viewer sees the settings and cannot change them', () => {
    mount({ preDeployCommand: ['migrate'] }, false);
    expect(command()).toBeDisabled();
    expect(screen.queryByTestId('deploy-policy-save')).not.toBeInTheDocument();
  });

  test('explains the command in plain words', () => {
    mount();
    expect(screen.getByTestId('predeploy-help')).toHaveTextContent(/before any traffic moves/i);
    expect(screen.getByTestId('predeploy-help')).toHaveTextContent(/previous deploy keeps serving/i);
  });
});
