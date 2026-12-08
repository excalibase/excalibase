import { useState } from 'react';
import { apiErrorMessage, useSetDeployPolicy, type App, type DeployStrategy } from '../../api/apps';
import { useFeatureEnabled, useStandbyMaxMinutes } from '../../hooks/useDeploymentMode';
import { secondaryButton } from './ContainerBits';
import { canaryShareText } from './canaryShare';

const DEPLOY_TIMEOUT = { min: 30, max: 1800 };
const PREDEPLOY_TIMEOUT = { min: 10, max: 1800 };

const inputClass =
  'w-full rounded border border-border-primary bg-bg-secondary px-2 py-1.5 text-sm text-text-primary disabled:opacity-60';

const toLines = (text: string): string[] =>
  text
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '');

// An empty box means the default, which the server reads as zero.
const toSeconds = (text: string): number => (text.trim() === '' ? 0 : Number(text));

function rangeError(
  label: string,
  seconds: number,
  range: { min: number; max: number },
): string | undefined {
  if (seconds === 0) return undefined;
  const valid = Number.isInteger(seconds) && seconds >= range.min && seconds <= range.max;
  return valid
    ? undefined
    : `${label} must be between ${range.min} and ${range.max} seconds, or empty for the default.`;
}

interface Props {
  readonly app: App;
  readonly canEdit: boolean;
}

// How a deploy of this app is run: a command that must pass before anything
// switches, and how long the new copies get to become healthy.
// The canary share and hold as sent, or why they are refused; empty boxes send the defaults.
function canarySettings(percentText: string, holdText: string) {
  const canaryPercent = toSeconds(percentText);
  const canaryHoldMinutes = toSeconds(holdText);
  if (
    canaryPercent !== 0 &&
    !(Number.isInteger(canaryPercent) && canaryPercent >= 1 && canaryPercent <= 50)
  ) {
    return { refusal: 'The canary share must be between 1 and 50 percent, or empty for one copy.' };
  }
  if (
    canaryHoldMinutes !== 0 &&
    !(Number.isInteger(canaryHoldMinutes) && canaryHoldMinutes >= 5 && canaryHoldMinutes <= 120)
  ) {
    return { refusal: 'The canary hold must be between 5 and 120 minutes, or empty for 30.' };
  }
  return { settings: { canaryPercent, canaryHoldMinutes } };
}

export function DeployPolicyCard({ app, canEdit }: Props) {
  const save = useSetDeployPolicy(app.projectId, app.id);
  const [command, setCommand] = useState((app.preDeployCommand ?? []).join('\n'));
  const [preTimeout, setPreTimeout] = useState(
    app.preDeployTimeoutSeconds ? String(app.preDeployTimeoutSeconds) : '',
  );
  const [deployTimeout, setDeployTimeout] = useState(
    app.deployTimeoutSeconds ? String(app.deployTimeoutSeconds) : '',
  );
  const { enabled: strategyOffered } = useFeatureEnabled('app_blue_green');
  const standbyMax = useStandbyMaxMinutes();
  const [strategy, setStrategy] = useState<DeployStrategy>(app.deployStrategy ?? '');
  const [standby, setStandby] = useState(app.standbyMinutes ? String(app.standbyMinutes) : '');
  const { enabled: canaryOffered } = useFeatureEnabled('app_canary');
  const [canaryPercent, setCanaryPercent] = useState(
    app.canaryPercent ? String(app.canaryPercent) : '',
  );
  const [canaryHold, setCanaryHold] = useState(
    app.canaryHoldMinutes ? String(app.canaryHoldMinutes) : '',
  );
  const showCanary = canaryOffered || (app.deployStrategy ?? '') === 'canary';
  // A saved blue-green stays visible after an install switches the feature off, so it is never a hidden setting.
  const showStrategy =
    strategyOffered ||
    (app.deployStrategy ?? '') === 'blue-green' ||
    (app.deployStrategy ?? '') === 'canary';
  const [problem, setProblem] = useState<string>();
  const [saved, setSaved] = useState(false);

  const submit = () => {
    setSaved(false);
    const policy = {
      preDeployCommand: toLines(command),
      preDeployTimeoutSeconds: toSeconds(preTimeout),
      deployTimeoutSeconds: toSeconds(deployTimeout),
    };
    const standbyMinutes = toSeconds(standby);
    const standbyRefusal =
      showStrategy &&
      standbyMinutes !== 0 &&
      !(Number.isInteger(standbyMinutes) && standbyMinutes >= 1 && standbyMinutes <= standbyMax)
        ? `The standby must be between 1 and ${standbyMax} minutes, or empty for the default.`
        : undefined;
    const canary = strategy === 'canary' ? canarySettings(canaryPercent, canaryHold) : undefined;
    const refusal =
      rangeError('The pre-deploy time limit', policy.preDeployTimeoutSeconds, PREDEPLOY_TIMEOUT) ??
      rangeError('The deploy time limit', policy.deployTimeoutSeconds, DEPLOY_TIMEOUT) ??
      standbyRefusal ??
      canary?.refusal ??
      (canary?.settings
        ? canaryShareText(app.replicas, canary.settings.canaryPercent)?.refusal
        : undefined);
    setProblem(refusal);
    if (refusal) return;
    const sent = showStrategy
      ? { ...policy, deployStrategy: strategy, standbyMinutes, ...(canary?.settings ?? {}) }
      : policy;
    save.mutate({ version: app.version, policy: sent }, { onSuccess: () => setSaved(true) });
  };

  // Read on every render, so it follows the app's copies when they change.
  const shareLine = canarySettings(canaryPercent, '').settings
    ? canaryShareText(app.replicas, toSeconds(canaryPercent))?.text
    : undefined;

  return (
    <section
      className="bg-surface-card border border-border-primary rounded-lg p-4 space-y-4"
      data-testid="deploy-policy"
    >
      <h4 className="text-sm font-semibold text-text-primary">Deploy checks</h4>
      <label className="block space-y-1">
        <span className="text-sm font-medium text-text-primary">Pre-deploy command</span>
        <textarea
          className={`${inputClass} font-mono`}
          rows={3}
          value={command}
          disabled={!canEdit}
          onChange={(event) => setCommand(event.target.value)}
          placeholder={'npm\nrun\nmigrate'}
          data-testid="predeploy-command"
        />
        <span className="block text-xs text-text-tertiary" data-testid="predeploy-help">
          One argument per line. It replaces the image&apos;s start command, runs once in a one-off
          container of the new image with this container&apos;s variables, and finishes before any
          traffic moves, so it suits database migrations. If it fails, nothing is switched and the
          previous deploy keeps serving.
        </span>
      </label>
      <div className="grid gap-4 sm:grid-cols-2">
        <label className="block space-y-1">
          <span className="text-sm font-medium text-text-primary">
            Pre-deploy time limit (seconds)
          </span>
          <input
            type="number"
            className={inputClass}
            value={preTimeout}
            placeholder="300"
            disabled={!canEdit}
            onChange={(event) => setPreTimeout(event.target.value)}
            data-testid="predeploy-timeout"
          />
        </label>
        <label className="block space-y-1">
          <span className="text-sm font-medium text-text-primary">
            Time to become healthy (seconds)
          </span>
          <input
            type="number"
            className={inputClass}
            value={deployTimeout}
            placeholder="600"
            disabled={!canEdit}
            onChange={(event) => setDeployTimeout(event.target.value)}
            data-testid="deploy-timeout"
          />
          <span className="block text-xs text-text-tertiary">
            A deploy that is not healthy by then is marked failed and the previous deploy is kept or
            put back.
          </span>
        </label>
      </div>
      {showStrategy && (
        <div className="grid gap-4 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-sm font-medium text-text-primary">Deploy strategy</span>
            <select
              className={inputClass}
              value={strategy}
              disabled={!canEdit || (app.disk !== undefined && strategy !== 'blue-green')}
              onChange={(event) => setStrategy(event.target.value as DeployStrategy)}
              data-testid="deploy-strategy"
            >
              <option value="">Rolling update (default)</option>
              <option value="blue-green">Blue-green</option>
              {showCanary && <option value="canary">Canary</option>}
            </select>
            <span className="block text-xs text-text-tertiary" data-testid="strategy-help">
              Blue-green starts the new version beside the old one and moves all traffic at once
              when every copy is ready. The old copies keep running for the standby time, and you
              will be billed for them while they run, once surge billing is on. An app with a disk
              cannot use it: a disk has one writer.
            </span>
          </label>
          <label className="block space-y-1">
            <span className="text-sm font-medium text-text-primary">Standby (minutes)</span>
            <input
              type="number"
              className={inputClass}
              value={standby}
              placeholder="15"
              min={1}
              max={standbyMax}
              disabled={!canEdit}
              onChange={(event) => setStandby(event.target.value)}
              data-testid="standby-minutes"
            />
          </label>
        </div>
      )}
      {showStrategy && strategy === 'canary' && (
        <div className="grid gap-4 sm:grid-cols-2">
          <label className="block space-y-1">
            <span className="text-sm font-medium text-text-primary">Canary share (%)</span>
            <input
              type="number"
              className={inputClass}
              value={canaryPercent}
              placeholder="one copy"
              min={1}
              max={50}
              disabled={!canEdit}
              onChange={(event) => setCanaryPercent(event.target.value)}
              data-testid="canary-percent"
            />
            {shareLine && (
              <span className="block text-xs text-text-secondary" data-testid="canary-share">
                {shareLine}
              </span>
            )}
            <span className="block text-xs text-text-tertiary" data-testid="canary-help">
              The share is reached by running new copies beside the app&apos;s, so it is rounded to
              what whole copies give: with one copy serving, a canary always takes half. Empty runs
              one new copy.
            </span>
          </label>
          <label className="block space-y-1">
            <span className="text-sm font-medium text-text-primary">Canary hold (minutes)</span>
            <input
              type="number"
              className={inputClass}
              value={canaryHold}
              placeholder="30"
              min={5}
              max={120}
              disabled={!canEdit}
              onChange={(event) => setCanaryHold(event.target.value)}
              data-testid="canary-hold"
            />
            <span className="block text-xs text-text-tertiary">
              A canary that is not promoted by then is aborted, and all traffic goes back.
            </span>
          </label>
        </div>
      )}
      {problem && (
        <p role="alert" className="text-sm text-red-400">
          {problem}
        </p>
      )}
      {save.error && (
        <p role="alert" className="text-sm text-red-400">
          {apiErrorMessage(save.error, 'The deploy checks could not be saved')}
        </p>
      )}
      {canEdit && (
        <div className="flex items-center gap-3">
          <button
            type="button"
            className={secondaryButton}
            onClick={submit}
            disabled={save.isPending}
            data-testid="deploy-policy-save"
          >
            Save
          </button>
          {saved && (
            <output className="text-xs text-text-tertiary" data-testid="deploy-policy-saved">
              Saved. It applies from the next deploy.
            </output>
          )}
        </div>
      )}
    </section>
  );
}
