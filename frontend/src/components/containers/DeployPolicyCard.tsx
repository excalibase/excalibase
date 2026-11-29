import { useState } from 'react';
import { apiErrorMessage, useSetDeployPolicy, type App } from '../../api/apps';
import { secondaryButton } from './ContainerBits';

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

function rangeError(label: string, seconds: number, range: { min: number; max: number }): string | undefined {
  if (seconds === 0) return undefined;
  const valid = Number.isInteger(seconds) && seconds >= range.min && seconds <= range.max;
  return valid ? undefined : `${label} must be between ${range.min} and ${range.max} seconds, or empty for the default.`;
}

interface Props {
  readonly app: App;
  readonly canEdit: boolean;
}

// How a deploy of this app is run: a command that must pass before anything
// switches, and how long the new copies get to become healthy.
export function DeployPolicyCard({ app, canEdit }: Props) {
  const save = useSetDeployPolicy(app.projectId, app.id);
  const [command, setCommand] = useState((app.preDeployCommand ?? []).join('\n'));
  const [preTimeout, setPreTimeout] = useState(app.preDeployTimeoutSeconds ? String(app.preDeployTimeoutSeconds) : '');
  const [deployTimeout, setDeployTimeout] = useState(app.deployTimeoutSeconds ? String(app.deployTimeoutSeconds) : '');
  const [problem, setProblem] = useState<string>();
  const [saved, setSaved] = useState(false);

  const submit = () => {
    setSaved(false);
    const policy = {
      preDeployCommand: toLines(command),
      preDeployTimeoutSeconds: toSeconds(preTimeout),
      deployTimeoutSeconds: toSeconds(deployTimeout),
    };
    const refusal =
      rangeError('The pre-deploy time limit', policy.preDeployTimeoutSeconds, PREDEPLOY_TIMEOUT) ??
      rangeError('The deploy time limit', policy.deployTimeoutSeconds, DEPLOY_TIMEOUT);
    setProblem(refusal);
    if (refusal) return;
    save.mutate({ version: app.version, policy }, { onSuccess: () => setSaved(true) });
  };

  return (
    <section className="bg-surface-card border border-border-primary rounded-lg p-4 space-y-4" data-testid="deploy-policy">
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
          One argument per line. It replaces the image&apos;s start command, runs once in a one-off container of the new
          image with this container&apos;s variables, and finishes before any traffic moves, so it suits database
          migrations. If it fails, nothing is switched and the previous deploy keeps serving.
        </span>
      </label>
      <div className="grid gap-4 sm:grid-cols-2">
        <label className="block space-y-1">
          <span className="text-sm font-medium text-text-primary">Pre-deploy time limit (seconds)</span>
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
          <span className="text-sm font-medium text-text-primary">Time to become healthy (seconds)</span>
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
            A deploy that is not healthy by then is marked failed and the previous deploy is kept or put back.
          </span>
        </label>
      </div>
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
