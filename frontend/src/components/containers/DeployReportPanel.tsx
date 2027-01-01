import { isDeployInProgress } from '../../api/apps';
import type { Deploy, PreDeployRun, RollbackOutcome, StrategyReport } from '../../api/apps';
import { restartableDeployId, SwitchBackButton, warmDeployId } from './SwitchBackButton';
import { CanaryBanner } from './CanaryBanner';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { countOf } from '../../utils/plural';

const ROLLBACK_HEADLINE: Record<RollbackOutcome, string> = {
  'previous-kept': 'Your previous deploy is still serving. The new copies were removed.',
  restored: 'Your previous deploy was stopped for the switch and is running again.',
  'restore-failed':
    'Your previous deploy could not be put back. Deploy again, or redeploy an earlier deploy.',
  'nothing-to-restore':
    'Nothing was serving before this deploy, so there was nothing to go back to. The new copies were stopped.',
  'nothing-switched': 'Nothing was switched: the previous deploy was never touched.',
};

// Why a deploy that asked for blue-green rolled instead; the server's reasons, in words.
const UNAVAILABLE: Record<string, string> = {
  'strategy-unavailable: feature-off': 'blue-green is not switched on for this install',
  'strategy-unavailable: this install runs apps on a single host':
    'this install runs apps on a single host',
  'strategy-unavailable: the app has a disk': 'an app with a disk has one writer',
  'strategy-unavailable: the app runs no copies': 'the app runs no copies',
  'strategy-unavailable: pre-deploy-command': 'the app has a pre-deploy command',
  'strategy-unavailable: shape-differs':
    'the port, internal ports, egress or database variables differ from the version that serves',
  'strategy-unavailable: first-deploy': 'nothing was serving yet to switch from',
  'strategy-unavailable: canary-percent-unreachable':
    "the canary share cannot be reached with the app's copies",
  'strategy-unavailable: canary-unbilled':
    "this install bills credit, and billing for a canary's extra copies is off",
};

// Why a canary ended without a promote (EXC-919).
const CANARY_ABORT: Record<string, string> = {
  asked: 'it was aborted',
  'hold-ended': 'its hold ended before a promote',
  unhealthy: 'its copies were unhealthy',
  'new-deploy': 'a newer deploy replaced it',
  stopped: 'the app was stopped',
  'never-ready': 'its copies never got ready',
};

function canaryLine(strategy: StrategyReport): string {
  if (strategy.phase === 'aborted') {
    const why = strategy.abortReason
      ? (CANARY_ABORT[strategy.abortReason] ?? strategy.abortReason)
      : 'it was aborted';
    return `Canary ended unpromoted: ${why}. The previous version kept serving.`;
  }
  if (strategy.phase === 'standby') {
    const until = strategy.standbyUntil
      ? ` until ${new Date(strategy.standbyUntil).toLocaleTimeString()}`
      : '';
    const route = strategy.promoteError ? ` ${strategy.promoteError}` : '';
    return `Canary promoted: all traffic moved to this version. The old version stays warm${until}.${route}`;
  }
  if (strategy.phase === 'switched') return 'Canary promoted: all traffic moved to this version.';
  return '';
}

function strategyLine(strategy: StrategyReport): string {
  if (strategy.kind === 'canary') return canaryLine(strategy);
  if (strategy.kind === 'rolling') {
    const why = strategy.unavailable
      ? (UNAVAILABLE[strategy.unavailable] ?? strategy.unavailable)
      : '';
    return why ? `Ran as a rolling update instead of blue-green: ${why}.` : '';
  }
  switch (strategy.phase) {
    case 'aborted':
      return 'Blue-green: the new version never served; the old version kept serving.';
    case 'standby': {
      const until = strategy.standbyUntil
        ? ` until ${new Date(strategy.standbyUntil).toLocaleTimeString()}`
        : '';
      if (strategy.switchedBackAt) {
        return `Blue-green: traffic was switched back to this version. The version before it stays warm${until}, so you can switch again.`;
      }
      return `Blue-green: all traffic moved to the new version at once. The old version stays warm${until}.`;
    }
    case 'preparing':
      return 'Blue-green: the new version is starting beside the old one, which keeps serving.';
    default:
      return 'Blue-green: all traffic moved to the new version at once.';
  }
}

const keepsWarmVersion = (strategy: StrategyReport | undefined): boolean =>
  strategy?.kind === 'blue-green' && strategy.phase === 'standby' && !strategy.switchedBackAt;

// Said only where usage is metered: there the warm copies are billed like any other.
function WarmBilled() {
  const { enabled: metered } = useFeatureEnabled('creditburn');
  return metered ? <> Its CPU and memory are billed to your credit while it runs.</> : null;
}

function minutesOrSeconds(seconds: number): string {
  if (seconds % 60 === 0) {
    const minutes = seconds / 60;
    return `${minutes} ${minutes === 1 ? 'minute' : 'minutes'}`;
  }
  return countOf(seconds, 'second');
}

function preDeployLine(run: PreDeployRun): string {
  switch (run.status) {
    case 'succeeded':
      return 'The pre-deploy command passed.';
    case 'timed-out':
      return `The pre-deploy command did not finish within ${countOf(run.timeoutSeconds, 'second')}.`;
    case 'running':
      return 'The pre-deploy command is running.';
    default:
      return run.exitCode === undefined
        ? 'The pre-deploy command failed.'
        : `The pre-deploy command failed with exit code ${run.exitCode}.`;
  }
}

const MIN_REPORTED_GAP_MILLIS = 100;

function gapLine(gapMillis: number): string {
  const seconds = (gapMillis / 1000).toFixed(1);
  return `Your app's disk admits one writer, so the old copy stopped before the new one started: nothing was served for ${seconds} seconds.`;
}

function OutputBlock({
  testId,
  title,
  text,
}: {
  readonly testId: string;
  readonly title: string;
  readonly text: string;
}) {
  return (
    <div className="space-y-1">
      <p className="text-xs text-text-tertiary">{title}</p>
      <pre
        className="max-h-60 overflow-auto rounded bg-bg-tertiary p-2 text-xs font-mono text-text-secondary whitespace-pre-wrap break-all"
        data-testid={testId}
      >
        {text}
      </pre>
    </div>
  );
}

// What a deploy's pre-deploy command did, why the new copies never became
// healthy, and what became of the previous deploy.
export function DeployReportPanel({ deploy }: { readonly deploy: Deploy }) {
  const report = deploy.spec?.report;
  if (!report) return null;
  if (report.imageRetry && isDeployInProgress(deploy.status)) {
    return (
      <p className="mt-3 text-sm text-text-secondary" data-testid="image-retry">
        The image could not be fetched at the first try. It is being fetched again.
      </p>
    );
  }
  if (report.portNotice && isDeployInProgress(deploy.status)) {
    return (
      <p role="status" className="mt-3 rounded-lg border border-border-primary bg-surface-card px-4 py-3 text-sm text-text-primary" data-testid="port-notice">
        {report.portNotice.message}
      </p>
    );
  }
  const run = report.preDeploy;
  if (run?.status === 'running' && deploy.status === 'pending') {
    return (
      <p className="mt-3 text-sm text-text-secondary" data-testid="predeploy-running">
        Running your pre-deploy command. Nothing moves until it passes; it is stopped after{' '}
        {minutesOrSeconds(run.timeoutSeconds)}.
      </p>
    );
  }
  const rollback = report.rollback;
  const strategy = report.strategy ? strategyLine(report.strategy) : '';
  return (
    <div className="mt-3 space-y-3" data-testid="deploy-report">
      {strategy && (
        <p className="text-sm text-text-secondary" data-testid="strategy-line">
          {strategy}
          {keepsWarmVersion(report.strategy) && <WarmBilled />}
        </p>
      )}
      {deploy.status === 'canary' && <CanaryBanner deploy={deploy} />}
      {(warmDeployId(deploy) || restartableDeployId(deploy)) && (
        <SwitchBackButton deploy={deploy} />
      )}
      {run && run.status !== 'running' && (
        <>
          <p
            className={
              run.status === 'succeeded' ? 'text-sm text-text-secondary' : 'text-sm text-bad-text'
            }
            data-testid="predeploy-result"
          >
            {preDeployLine(run)}
          </p>
          {run.output && (
            <OutputBlock
              testId="predeploy-output"
              title="What it printed (the end of it)"
              text={run.output}
            />
          )}
        </>
      )}
      {rollback && (
        <p
          className={
            rollback.outcome === 'restore-failed'
              ? 'text-sm text-bad-text'
              : 'text-sm text-text-secondary'
          }
          data-testid="rollback-outcome"
        >
          {ROLLBACK_HEADLINE[rollback.outcome]}
          {rollback.detail && (
            <span className="block text-xs text-text-tertiary">{rollback.detail}</span>
          )}
        </p>
      )}
      {report.switch && report.switch.gapMillis >= MIN_REPORTED_GAP_MILLIS && (
        <p className="text-sm text-text-secondary" data-testid="switch-gap">
          {gapLine(report.switch.gapMillis)}
        </p>
      )}
      {report.logTail && (
        <OutputBlock
          testId="deploy-log-tail"
          title="Last log lines of the new copies"
          text={report.logTail}
        />
      )}
    </div>
  );
}
