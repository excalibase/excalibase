import type { Deploy, PreDeployRun, RollbackOutcome } from '../../api/apps';

const ROLLBACK_HEADLINE: Record<RollbackOutcome, string> = {
  'previous-kept': 'Your previous deploy is still serving. The new copies were removed.',
  restored: 'Your previous deploy was stopped for the switch and is running again.',
  'restore-failed': 'Your previous deploy could not be put back. Deploy again, or redeploy an earlier deploy.',
  'nothing-to-restore': 'Nothing was serving before this deploy, so there was nothing to go back to. The new copies were stopped.',
  'nothing-switched': 'Nothing was switched: the previous deploy was never touched.',
};

function minutesOrSeconds(seconds: number): string {
  if (seconds % 60 === 0) {
    const minutes = seconds / 60;
    return `${minutes} ${minutes === 1 ? 'minute' : 'minutes'}`;
  }
  return `${seconds} seconds`;
}

function preDeployLine(run: PreDeployRun): string {
  switch (run.status) {
    case 'succeeded':
      return 'The pre-deploy command passed.';
    case 'timed-out':
      return `The pre-deploy command did not finish within ${run.timeoutSeconds} seconds.`;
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

function OutputBlock({ testId, title, text }: { readonly testId: string; readonly title: string; readonly text: string }) {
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
  return (
    <div className="mt-3 space-y-3" data-testid="deploy-report">
      {run && run.status !== 'running' && (
        <>
          <p
            className={run.status === 'succeeded' ? 'text-sm text-text-secondary' : 'text-sm text-red-400'}
            data-testid="predeploy-result"
          >
            {preDeployLine(run)}
          </p>
          {run.output && <OutputBlock testId="predeploy-output" title="What it printed (the end of it)" text={run.output} />}
        </>
      )}
      {rollback && (
        <p
          className={rollback.outcome === 'restore-failed' ? 'text-sm text-red-400' : 'text-sm text-text-secondary'}
          data-testid="rollback-outcome"
        >
          {ROLLBACK_HEADLINE[rollback.outcome]}
          {rollback.detail && <span className="block text-xs text-text-tertiary">{rollback.detail}</span>}
        </p>
      )}
      {report.switch && report.switch.gapMillis >= MIN_REPORTED_GAP_MILLIS && (
        <p className="text-sm text-text-secondary" data-testid="switch-gap">
          {gapLine(report.switch.gapMillis)}
        </p>
      )}
      {report.logTail && (
        <OutputBlock testId="deploy-log-tail" title="Last log lines of the new copies" text={report.logTail} />
      )}
    </div>
  );
}
