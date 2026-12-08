import { describe, test, expect, vi, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { DeployReportPanel } from './DeployReportPanel';
import { restartableDeployId, warmDeployId } from './SwitchBackButton';
import { api } from '../../api/client';
import type { Deploy, StrategyReport } from '../../api/apps';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const role = vi.hoisted(() => ({ canDevelop: true }));
vi.mock('../../hooks/useProjectRole', () => ({
  useProjectRole: () => ({ role: 'developer', canDevelop: role.canDevelop, canAdmin: false, isLoading: false, failed: false }),
}));

const autoDeploy = vi.hoisted(() => ({ on: false }));

const FUTURE = '2099-01-01T10:15:00Z';

function servingDeploy(strategy: Partial<StrategyReport> = {}): Deploy {
  return {
    id: 'd2',
    appId: 'a1',
    projectId: 'p1',
    revision: 6,
    image: 'ghcr.io/acme/web:3',
    status: 'succeeded',
    createdBy: 'dev',
    createdAt: '2026-12-06T10:00:00Z',
    spec: {
      report: {
        strategy: { kind: 'blue-green', phase: 'standby', standbyUntil: FUTURE, standbyDeployId: 'd1', ...strategy },
      },
    },
  };
}

function config(on: boolean) {
  vi.mocked(api.get).mockImplementation((url: string) =>
    url === '/config'
      ? Promise.resolve({ data: { deploymentMode: 'cloud', appHosting: true, features: { app_blue_green: on } } } as never)
      : url === '/projects/p1/apps/a1'
        ? Promise.resolve({ data: { id: 'a1', version: 7, autoDeploy: autoDeploy.on } } as never)
        : Promise.reject(new Error(`unexpected GET ${url}`)),
  );
}

function mount(deploy: Deploy) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <DeployReportPanel deploy={deploy} />
    </QueryClientProvider>,
  );
}

// The flag arrives with /config: absence is only meaningful once that has been read.
async function configLoaded() {
  await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
  await new Promise((resolve) => setTimeout(resolve, 0));
}

describe('Switch back (EXC-918)', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    role.canDevelop = true;
    autoDeploy.on = false;
    config(true);
  });

  test('a deploy with warm old copies offers the switch, asks first, then sends the standby deploy id', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: servingDeploy() } as never);
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByText(/Send all traffic back to the previous version now/)).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('switch-back-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith(
        '/projects/p1/apps/a1/switch-back',
        { deployId: 'd1' },
        { headers: { 'If-Match': '7' } },
      ),
    );
  });

  test('the question names the migration risk and the group has a label', async () => {
    mount(servingDeploy());
    expect(await screen.findByRole('group', { name: /switch back to the previous version/i })).toBeInTheDocument();
    fireEvent.click(screen.getByTestId('switch-back-ask'));
    expect(screen.getByText(/database changes this version made are not undone/i)).toBeInTheDocument();
  });

  test('the question says auto-deploy stays off, only for an app that has it on', async () => {
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/projects/p1/apps/a1'));
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(screen.queryByText(/auto-deploy stays off/i)).toBeNull();
    fireEvent.click(screen.getByTestId('switch-back-cancel'));
    autoDeploy.on = true;
    cleanup();
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    expect(await screen.findByText(/auto-deploy stays off until you set the image again/i)).toBeInTheDocument();
  });

  test('focus moves to Cancel when the question opens and back to the button when it closes', async () => {
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    expect(screen.getByTestId('switch-back-cancel')).toHaveFocus();
    fireEvent.click(screen.getByTestId('switch-back-cancel'));
    expect(screen.getByTestId('switch-back-ask')).toHaveFocus();
  });

  test('the button is disabled while a switch is on its way, so it cannot be sent twice', async () => {
    vi.mocked(api.post).mockReturnValue(new Promise(() => {}) as never);
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    fireEvent.click(screen.getByTestId('switch-back-confirm'));
    await waitFor(() => expect(api.post).toHaveBeenCalledTimes(1));
    expect(screen.getByTestId('switch-back-ask')).toBeDisabled();
  });

  test('cancelling the question sends nothing and brings the button back', async () => {
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    fireEvent.click(screen.getByTestId('switch-back-cancel'));
    expect(screen.getByTestId('switch-back-ask')).toBeInTheDocument();
    expect(api.post).not.toHaveBeenCalled();
  });

  test('a refusal is shown in the words the server gave', async () => {
    vi.mocked(api.post).mockRejectedValue({
      response: { status: 409, data: { error: 'the standby window has ended: deploy that version again to run it' } },
    });
    mount(servingDeploy());
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    fireEvent.click(screen.getByTestId('switch-back-confirm'));
    expect(await screen.findByTestId('switch-back-error')).toHaveTextContent(/standby window has ended/);
  });

  test('no button while the install has the feature off', async () => {
    config(false);
    mount(servingDeploy());
    await configLoaded();
    expect(screen.queryByTestId('switch-back')).toBeNull();
  });

  test('no button for a viewer', async () => {
    role.canDevelop = false;
    mount(servingDeploy());
    await configLoaded();
    expect(screen.queryByTestId('switch-back')).toBeNull();
  });

  // The report alone decides these, with nothing to load: the button is never rendered, so there is no
  // flag to wait for before looking.
  test.each([
    ['the window has passed', { standbyUntil: '2020-01-01T00:00:00Z' }],
    ['the old copies are retired', { phase: 'retired' as const }],
    ['no deploy is named as warm', { standbyDeployId: undefined }],
    ['no end time is given', { standbyUntil: undefined }],
  ])('no button when %s', (_name, strategy) => {
    const deploy = servingDeploy(strategy);
    expect(warmDeployId(deploy)).toBeNull();
    mount(deploy);
    expect(screen.queryByTestId('switch-back')).toBeNull();
  });

  test('no button for a deploy that is not serving', () => {
    const deploy: Deploy = { ...servingDeploy(), status: 'failed' };
    expect(warmDeployId(deploy)).toBeNull();
    mount(deploy);
    expect(screen.queryByTestId('switch-back')).toBeNull();
  });

  test('the warm deploy is named while the window is open and not after it', () => {
    expect(warmDeployId(servingDeploy())).toBe('d1');
    expect(warmDeployId(servingDeploy(), Date.parse(FUTURE) + 1)).toBeNull();
  });

  test('after a switch the entry that now serves offers the way forward, to the deploy that just stopped serving', async () => {
    const switched = servingDeploy({ switchedBackAt: '2026-12-06T10:20:00Z', standbyDeployId: 'd2' });
    expect(warmDeployId(switched)).toBe('d2');
    mount(switched);
    fireEvent.click(await screen.findByTestId('switch-back-ask'));
    fireEvent.click(screen.getByTestId('switch-back-confirm'));
    await waitFor(() =>
      expect(api.post).toHaveBeenCalledWith('/projects/p1/apps/a1/switch-back', { deployId: 'd2' }, expect.anything()),
    );
  });

  test('a deploy that was switched back to says so', async () => {
    mount(servingDeploy({ switchedBackAt: '2026-12-06T10:20:00Z' }));
    expect(await screen.findByTestId('strategy-line')).toHaveTextContent(/switched back to this version/i);
  });

  // EXC-918: after the window the copies are gone; the way back is a redeploy, said plainly and asked first.
  describe('after the window', () => {
    const ENDED = { standbyUntil: '2020-01-01T00:00:00Z' };

    test('the version to run again is named only once the window has passed', () => {
      expect(restartableDeployId(servingDeploy(ENDED))).toBe('d1');
      expect(restartableDeployId(servingDeploy())).toBeNull();
      expect(restartableDeployId(servingDeploy({ ...ENDED, phase: 'retired' }))).toBeNull();
      expect(restartableDeployId({ ...servingDeploy(ENDED), status: 'failed' })).toBeNull();
      expect(restartableDeployId(servingDeploy({ ...ENDED, standbyDeployId: undefined }))).toBeNull();
    });

    test('the offer says it redeploys and is slower, asks first, then sends allowRestart', async () => {
      vi.mocked(api.post).mockResolvedValue({ data: { ...servingDeploy(), id: 'd3', status: 'pending' } } as never);
      mount(servingDeploy(ENDED));
      fireEvent.click(await screen.findByTestId('restart-previous-ask'));
      expect(api.post).not.toHaveBeenCalled();
      expect(screen.getByText(/the previous version is no longer running/i)).toBeInTheDocument();
      expect(screen.getByText(/redeploys it/i)).toBeInTheDocument();
      expect(screen.getByText(/slower than a switch back/i)).toBeInTheDocument();
      fireEvent.click(screen.getByTestId('restart-previous-confirm'));
      await waitFor(() =>
        expect(api.post).toHaveBeenCalledWith(
          '/projects/p1/apps/a1/switch-back',
          { deployId: 'd1', allowRestart: true },
          { headers: { 'If-Match': '7' } },
        ),
      );
    });

    test('cancelling sends nothing, and the plain switch back is not offered', async () => {
      mount(servingDeploy(ENDED));
      fireEvent.click(await screen.findByTestId('restart-previous-ask'));
      fireEvent.click(screen.getByTestId('restart-previous-cancel'));
      expect(api.post).not.toHaveBeenCalled();
      expect(screen.queryByTestId('switch-back')).toBeNull();
    });

    test('an install with the feature off, or a viewer, is offered nothing', async () => {
      config(false);
      mount(servingDeploy(ENDED));
      await configLoaded();
      expect(screen.queryByTestId('restart-previous')).toBeNull();
      cleanup();
      config(true);
      role.canDevelop = false;
      mount(servingDeploy(ENDED));
      await configLoaded();
      expect(screen.queryByTestId('restart-previous')).toBeNull();
    });

    test('a refusal is shown in the server words', async () => {
      vi.mocked(api.post).mockRejectedValue({ response: { status: 422, data: { error: 'that deploy\'s image was removed to keep this project within its registry space' } } });
      mount(servingDeploy(ENDED));
      fireEvent.click(await screen.findByTestId('restart-previous-ask'));
      fireEvent.click(screen.getByTestId('restart-previous-confirm'));
      expect(await screen.findByTestId('restart-previous-error')).toHaveTextContent(/image was removed/);
    });
  });
});
