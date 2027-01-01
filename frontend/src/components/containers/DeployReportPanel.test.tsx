import { describe, test, expect, vi } from 'vitest';
import { render as mount, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactElement } from 'react';
import { api } from '../../api/client';
import { DeployReportPanel } from './DeployReportPanel';
import type { Deploy, DeployReport } from '../../api/apps';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(async () => ({ data: {} })), post: vi.fn() } }));

const render = (ui: ReactElement) => mount(ui, { wrapper: ({ children }) => <QueryClientProvider client={new QueryClient()}>{children}</QueryClientProvider> });

function deploy(status: Deploy['status'], report?: DeployReport): Deploy {
  return {
    id: 'd1',
    appId: 'a1',
    projectId: 'p1',
    revision: 5,
    image: 'ghcr.io/acme/web:2',
    status,
    createdBy: 'dev',
    createdAt: '2026-11-29T10:00:00Z',
    spec: report ? { report } : undefined,
  };
}

describe('DeployReportPanel', () => {
  test('shows nothing for a deploy with no report', () => {
    const { container } = render(<DeployReportPanel deploy={deploy('succeeded')} />);
    expect(container).toBeEmptyDOMElement();
  });

  test('says that the image is being fetched again, only while the deploy runs', () => {
    const { rerender } = render(<DeployReportPanel deploy={deploy('rolling', { stage: 'rollout', imageRetry: true })} />);
    expect(screen.getByTestId('image-retry')).toHaveTextContent('It is being fetched again.');
    expect(screen.queryByText(/failed/i)).toBeNull();
    rerender(<DeployReportPanel deploy={deploy('failed', { stage: 'rollout', imageRetry: true })} />);
    expect(screen.queryByTestId('image-retry')).toBeNull();
  });

  test('says that nothing answers on the port, only while the deploy runs', () => {
    const report: DeployReport = { portNotice: { port: 8080, imagePorts: [80], message: 'Your app runs, but nothing answers on port 8080 yet. Its image names port 80.' } };
    const { rerender } = render(<DeployReportPanel deploy={deploy('rolling', report)} />);
    expect(screen.getByRole('status')).toHaveTextContent('nothing answers on port 8080 yet. Its image names port 80.');
    rerender(<DeployReportPanel deploy={deploy('superseded', report)} />);
    expect(screen.queryByTestId('port-notice')).toBeNull();
  });

  test('says the pre-deploy command is running while the deploy waits on it', () => {
    render(
      <DeployReportPanel
        deploy={deploy('pending', {
          stage: 'pre-deploy',
          preDeploy: { status: 'running', startedAt: '2026-11-29T10:00:00Z', timeoutSeconds: 300 },
        })}
      />,
    );
    expect(screen.getByTestId('predeploy-running')).toHaveTextContent(
      /running your pre-deploy command/i,
    );
    expect(screen.getByTestId('predeploy-running')).toHaveTextContent('5 minutes');
  });

  test('a failed pre-deploy command says nothing was switched and shows its exit code and output', () => {
    render(
      <DeployReportPanel
        deploy={deploy('failed', {
          stage: 'pre-deploy',
          preDeploy: {
            status: 'failed',
            startedAt: '2026-11-29T10:00:00Z',
            timeoutSeconds: 300,
            exitCode: 3,
            output: 'ERROR: relation "users" already exists',
          },
          rollback: {
            outcome: 'nothing-switched',
            detail: 'The pre-deploy command did not pass, so nothing was switched.',
          },
        })}
      />,
    );
    expect(screen.getByTestId('predeploy-result')).toHaveTextContent(/failed with exit code 3/i);
    expect(screen.getByTestId('predeploy-output')).toHaveTextContent(
      'relation "users" already exists',
    );
    expect(screen.getByTestId('rollback-outcome')).toHaveTextContent(/nothing was switched/i);
  });

  test('a timed out command names its limit', () => {
    render(
      <DeployReportPanel
        deploy={deploy('failed', {
          stage: 'pre-deploy',
          preDeploy: { status: 'timed-out', startedAt: '2026-11-29T10:00:00Z', timeoutSeconds: 90 },
        })}
      />,
    );
    expect(screen.getByTestId('predeploy-result')).toHaveTextContent(
      /did not finish within 90 seconds/i,
    );
    expect(screen.queryByTestId('predeploy-output')).not.toBeInTheDocument();
  });

  test('a command that passed is reported on a live deploy', () => {
    render(
      <DeployReportPanel
        deploy={deploy('succeeded', {
          preDeploy: {
            status: 'succeeded',
            startedAt: '2026-11-29T10:00:00Z',
            timeoutSeconds: 300,
            exitCode: 0,
            output: 'migrated',
          },
        })}
      />,
    );
    expect(screen.getByTestId('predeploy-result')).toHaveTextContent(/passed/i);
  });

  test.each([
    ['previous-kept', 'Revision 4 kept serving.', /still serving/i],
    ['restored', 'Revision 4 is running again.', /running again/i],
    ['restore-failed', 'Revision 4 could not be put back: refused', /could not be put back/i],
    [
      'nothing-to-restore',
      'There was no earlier deploy to go back to. The new copies were stopped.',
      /nothing was serving before.*stopped/i,
    ],
  ] as const)(
    'an unhealthy rollout with outcome %s says so in plain words',
    (outcome, detail, expected) => {
      render(
        <DeployReportPanel
          deploy={deploy('failed', {
            stage: 'rollout',
            logTail: 'pod-1: panic: no database',
            rollback: { outcome, detail },
          })}
        />,
      );
      expect(screen.getByTestId('rollback-outcome')).toHaveTextContent(expected);
      expect(screen.getByTestId('rollback-outcome')).toHaveTextContent(detail);
      expect(screen.getByTestId('deploy-log-tail')).toHaveTextContent('panic: no database');
    },
  );

  test('the output is plain text, never markup', () => {
    render(
      <DeployReportPanel
        deploy={deploy('failed', {
          stage: 'pre-deploy',
          preDeploy: {
            status: 'failed',
            startedAt: 'x',
            timeoutSeconds: 1,
            exitCode: 1,
            output: '<img src=x onerror=alert(1)>',
          },
        })}
      />,
    );
    expect(screen.getByTestId('predeploy-output').querySelector('img')).toBeNull();
  });

  test('a disk app says how long it served nothing while its one writer was swapped', () => {
    render(<DeployReportPanel deploy={deploy('succeeded', { switch: { gapMillis: 4200 } })} />);
    expect(screen.getByTestId('switch-gap')).toHaveTextContent('4.2 seconds');
  });

  test('a switch under a tenth of a second is not worth a line', () => {
    render(<DeployReportPanel deploy={deploy('succeeded', { switch: { gapMillis: 40 } })} />);
    expect(screen.queryByTestId('switch-gap')).not.toBeInTheDocument();
  });
});

describe('DeployReportPanel strategy (EXC-918)', () => {
  test('a blue-green deploy says until when the old copies stay warm', () => {
    render(
      <DeployReportPanel
        deploy={deploy('succeeded', {
          strategy: { kind: 'blue-green', phase: 'standby', standbyUntil: '2026-12-06T10:15:00Z' },
        })}
      />,
    );
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/blue-green/i);
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/old version.*warm until/i);
  });

  test.each([
    [true, true],
    [false, false],
  ])('with credit metering %s the warm version is said to be billed: %s', async (metered, billed) => {
    vi.mocked(api.get).mockResolvedValue({ data: { features: { creditburn: metered } } } as never);
    render(<DeployReportPanel deploy={deploy('succeeded', { strategy: { kind: 'blue-green', phase: 'standby' } })} />);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/config'));
    const line = screen.getByTestId('strategy-line');
    if (billed) await waitFor(() => expect(line).toHaveTextContent(/billed to your credit/));
    else expect(line).not.toHaveTextContent(/billed/);
  });

  test('a strategy that could not be used says why the deploy rolled', () => {
    render(
      <DeployReportPanel
        deploy={deploy('succeeded', {
          strategy: { kind: 'rolling', unavailable: 'strategy-unavailable: shape-differs' },
        })}
      />,
    );
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/rolling update/i);
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/port|ports|database/i);
  });

  test('a canary refused because its copies cannot be billed says so', () => {
    render(
      <DeployReportPanel
        deploy={deploy('succeeded', {
          strategy: { kind: 'rolling', unavailable: 'strategy-unavailable: canary-unbilled' },
        })}
      />,
    );
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/billing for a canary's extra copies is off/i);
  });

  test('an aborted blue-green deploy says the old version never stopped serving', () => {
    render(
      <DeployReportPanel
        deploy={deploy('failed', {
          stage: 'rollout',
          strategy: { kind: 'blue-green', phase: 'aborted' },
          rollback: { outcome: 'previous-kept' },
        })}
      />,
    );
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(/never served/i);
  });
  test('a blue-green deploy that is still starting says the old version keeps serving', () => {
    render(
      <DeployReportPanel
        deploy={deploy('rolling', {
          stage: 'rollout',
          strategy: { kind: 'blue-green', phase: 'preparing' },
        })}
      />,
    );
    expect(screen.getByTestId('strategy-line')).toHaveTextContent(
      /starting beside the old one, which keeps serving/i,
    );
  });

  test('a blue-green deploy that has switched says traffic moved at once and keeps no warm copies', () => {
    render(
      <DeployReportPanel
        deploy={deploy('succeeded', {
          stage: 'rollout',
          strategy: { kind: 'blue-green', phase: 'switched' },
        })}
      />,
    );
    const line = screen.getByTestId('strategy-line');
    expect(line).toHaveTextContent(/all traffic moved to the new version at once/i);
    expect(line).not.toHaveTextContent(/warm/i);
  });
});
