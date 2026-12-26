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
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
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
    mount({
      preDeployCommand: ['npm', 'run', 'migrate'],
      preDeployTimeoutSeconds: 120,
      deployTimeoutSeconds: 600,
    });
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
        {
          preDeployCommand: ['npm', 'run', 'migrate'],
          preDeployTimeoutSeconds: 120,
          deployTimeoutSeconds: 600,
          deployStrategy: '',
          standbyMinutes: 0,
        },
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
        { preDeployCommand: [], preDeployTimeoutSeconds: 0, deployTimeoutSeconds: 0, deployStrategy: '', standbyMinutes: 0 },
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
      response: {
        status: 412,
        data: { error: 'the app was changed by someone else', status: 412 },
      },
    });
    mount();
    fireEvent.change(command(), { target: { value: 'migrate' } });
    fireEvent.click(screen.getByTestId('deploy-policy-save'));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'the app was changed by someone else',
    );
  });

  test('a viewer sees the settings and cannot change them', () => {
    mount({ preDeployCommand: ['migrate'] }, false);
    expect(command()).toBeDisabled();
    expect(screen.queryByTestId('deploy-policy-save')).not.toBeInTheDocument();
  });

  test('explains the command in plain words', () => {
    mount();
    expect(screen.getByTestId('predeploy-help')).toHaveTextContent(/before any traffic moves/i);
    expect(screen.getByTestId('predeploy-help')).toHaveTextContent(
      /previous deploy keeps serving/i,
    );
  });

  describe('deploy strategy (EXC-918)', () => {
    function withFeature(on: boolean, standbyMaxMinutes?: number) {
      vi.mocked(api.get).mockImplementation((url: string) =>
        url === '/config'
          ? Promise.resolve({
              data: {
                deploymentMode: 'cloud',
                appHosting: true,
                features: { app_blue_green: on },
                standbyMaxMinutes,
              },
            } as never)
          : Promise.reject(new Error(`unexpected GET ${url}`)),
      );
    }


    test('an admin picks blue-green and a standby, which are saved with the checks', async () => {
      withFeature(true);
      vi.mocked(api.patch).mockResolvedValue({ data: app } as never);
      mount();
      const select = await screen.findByTestId('deploy-strategy');
      fireEvent.change(select, { target: { value: 'blue-green' } });
      fireEvent.change(screen.getByTestId('standby-minutes'), { target: { value: '20' } });
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      await waitFor(() =>
        expect(api.patch).toHaveBeenCalledWith(
          '/projects/proj-1/apps/app-1',
          {
            preDeployCommand: [],
            preDeployTimeoutSeconds: 0,
            deployTimeoutSeconds: 0,
            deployStrategy: 'blue-green',
            standbyMinutes: 20,
          },
          { headers: { 'If-Match': '4' } },
        ),
      );
    });

    test('says the old copies are billed and a disk app cannot use it', async () => {
      withFeature(true);
      mount({ disk: { mountPath: '/data', size: '1Gi', generation: 1 } });
      expect(await screen.findByTestId('deploy-strategy')).toBeDisabled();
      expect(screen.getByTestId('strategy-help')).toHaveTextContent(/disk/i);
    });

    test('a saved blue-green stays visible when the install has switched it off', async () => {
      withFeature(false);
      mount({ deployStrategy: 'blue-green', standbyMinutes: 10 });
      expect(await screen.findByTestId('deploy-strategy')).toHaveValue('blue-green');
    });

    test("a standby past the install's maximum is refused before saving", async () => {
      withFeature(true, 30);
      mount();
      await screen.findByTestId('deploy-strategy');
      await waitFor(() =>
        expect(screen.getByTestId('standby-minutes')).toHaveAttribute('max', '30'),
      );
      fireEvent.change(screen.getByTestId('standby-minutes'), { target: { value: '31' } });
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      expect(await screen.findByRole('alert')).toHaveTextContent(/between 1 and 30 minutes/i);
      expect(api.patch).not.toHaveBeenCalled();
    });

    test('a server that names no maximum leaves the built-in 60', async () => {
      withFeature(true);
      mount();
      await screen.findByTestId('deploy-strategy');
      fireEvent.change(screen.getByTestId('standby-minutes'), { target: { value: '61' } });
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      expect(await screen.findByRole('alert')).toHaveTextContent(/between 1 and 60 minutes/i);
    });

    test.each([
      [true, true],
      [false, false],
    ])('with credit metering %s the help says the old copies are billed: %s', async (metered, billed) => {
      vi.mocked(api.get).mockImplementation((url: string) =>
        url === '/config'
          ? Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { app_blue_green: true, creditburn: metered } } } as never)
          : Promise.reject(new Error(`unexpected GET ${url}`)),
      );
      mount();
      await screen.findByTestId('deploy-strategy');
      const help = screen.getByTestId('strategy-help');
      if (billed) await waitFor(() => expect(help).toHaveTextContent(/billed to your credit/i));
      else expect(help).not.toHaveTextContent(/billed/i);
      expect(help).not.toHaveTextContent(/surge billing/i);
    });
  });

  describe('canary (EXC-919)', () => {
    function withFlags(features: Record<string, boolean>) {
      vi.mocked(api.get).mockImplementation((url: string) =>
        url === '/config'
          ? Promise.resolve({
              data: { deploymentMode: 'cloud', appHosting: true, features },
            } as never)
          : Promise.reject(new Error(`unexpected GET ${url}`)),
      );
    }


    test('a developer picks canary with a share and a hold, which are saved with the checks', async () => {
      withFlags({ app_blue_green: true, app_canary: true });
      vi.mocked(api.patch).mockResolvedValue({ data: app } as never);
      mount({ replicas: 3 });
      const select = await screen.findByTestId('deploy-strategy');
      await waitFor(() => expect(select.querySelector('option[value="canary"]')).not.toBeNull());
      fireEvent.change(select, { target: { value: 'canary' } });
      fireEvent.change(screen.getByTestId('canary-percent'), { target: { value: '25' } });
      fireEvent.change(screen.getByTestId('canary-hold'), { target: { value: '45' } });
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      await waitFor(() =>
        expect(api.patch).toHaveBeenCalledWith(
          '/projects/proj-1/apps/app-1',
          expect.objectContaining({
            deployStrategy: 'canary',
            canaryPercent: 25,
            canaryHoldMinutes: 45,
          }),
          { headers: { 'If-Match': '4' } },
        ),
      );
    });

    test('a share or hold out of range is refused before saving', async () => {
      withFlags({ app_blue_green: true, app_canary: true });
      mount();
      const select = await screen.findByTestId('deploy-strategy');
      await waitFor(() => expect(select.querySelector('option[value="canary"]')).not.toBeNull());
      fireEvent.change(select, { target: { value: 'canary' } });
      fireEvent.change(screen.getByTestId('canary-percent'), { target: { value: '60' } });
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      expect(await screen.findByRole('alert')).toHaveTextContent(/between 1 and 50/i);
      fireEvent.change(screen.getByTestId('canary-percent'), { target: { value: '20' } });
      fireEvent.change(screen.getByTestId('canary-hold'), { target: { value: '3' } });
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      expect(await screen.findByRole('alert')).toHaveTextContent(/between 5 and 120/i);
      expect(api.patch).not.toHaveBeenCalled();
    });

    test("the share the copies give is shown beside the input and follows the app's copies", async () => {
      withFlags({ app_blue_green: true, app_canary: true });
      const client = new QueryClient({
        defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
      });
      const card = (replicas: number) => (
        <QueryClientProvider client={client}>
          <DeployPolicyCard app={{ ...app, replicas }} canEdit />
        </QueryClientProvider>
      );
      const view = render(card(3));
      const select = await screen.findByTestId('deploy-strategy');
      await waitFor(() => expect(select.querySelector('option[value="canary"]')).not.toBeNull());
      fireEvent.change(select, { target: { value: 'canary' } });
      fireEvent.change(screen.getByTestId('canary-percent'), { target: { value: '25' } });
      expect(screen.getByTestId('canary-share')).toHaveTextContent(
        /about 25%.*1 new copy beside 3/i,
      );
      view.rerender(card(1));
      expect(screen.getByTestId('canary-share')).toHaveTextContent(/cannot be reached.*50%/i);
      fireEvent.click(screen.getByTestId('deploy-policy-save'));
      expect(await screen.findByRole('alert')).toHaveTextContent(/cannot be reached/i);
      expect(api.patch).not.toHaveBeenCalled();
    });

    test('the help says the share is rounded to whole copies', async () => {
      withFlags({ app_blue_green: true, app_canary: true });
      mount();
      const select = await screen.findByTestId('deploy-strategy');
      await waitFor(() => expect(select.querySelector('option[value="canary"]')).not.toBeNull());
      fireEvent.change(select, { target: { value: 'canary' } });
      expect(screen.getByTestId('canary-help')).toHaveTextContent(/copies/i);
    });
  });
});

// EXC-1305: the server drops the saved share and hold, so the card names neither.
describe('DeployPolicyCard leaving a saved canary', () => {
  beforeEach(() => vi.clearAllMocks());

  test.each(['', 'blue-green'])('saves the strategy %j without the canary values', async (chosen) => {
    vi.mocked(api.patch).mockResolvedValue({ data: app } as never);
    mount({ deployStrategy: 'canary', canaryPercent: 50, canaryHoldMinutes: 5 });
    fireEvent.change(screen.getByTestId('deploy-strategy'), { target: { value: chosen } });
    fireEvent.click(screen.getByTestId('deploy-policy-save'));
    await waitFor(() => expect(api.patch).toHaveBeenCalled());
    const sent = vi.mocked(api.patch).mock.calls[0][1] as Record<string, unknown>;
    expect(sent.deployStrategy).toBe(chosen);
    expect(sent).not.toHaveProperty('canaryPercent');
    expect(sent).not.toHaveProperty('canaryHoldMinutes');
  });
});
