import { useEffect, useRef, useState } from 'react';
import { HardDrive, Loader2 } from 'lucide-react';
import { ConfirmModal } from './ui/ConfirmModal';
import {
  refusalMessage,
  useChangeTier,
  useClusterSettings,
  useResizeStorage,
  useTuneParameters,
  type ClusterSettings,
} from '../api/clusterSettings';
import type { DatabaseInstance } from '../types';
import { formatBytes } from '../utils/formatBytes';
import { PlanBudgetLeft } from './PlanBudgetLeft';
import { ClusterCopies } from './ClusterCopies';
import { ClusterServerless } from './ClusterServerless';
import { COMPACT_INPUT_CLASS } from './ui/inputStyles';

interface ClusterSettingsCardProps {
  readonly project: DatabaseInstance;
}

const buttonClass =
  'px-3 py-1.5 bg-accent-primary hover:opacity-90 text-white text-xs font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed';

// gibibytes reads a size the control plane wrote in whole Gi or Ti ("5Gi", "2Ti").
function gibibytes(size: string): number {
  const match = /^(\d+)(Gi|Ti)$/.exec(size);
  if (!match) return Number.NaN;
  return Number(match[1]) * (match[2] === 'Ti' ? 1024 : 1);
}

// ClusterSettingsCard lets an admin grow the disk, move the database onto the
// organization's plan and tune the allowlisted Postgres settings (EXC-492).
// Every change shows what the control plane answered, or why it refused.
export function ClusterSettingsCard({ project }: ClusterSettingsCardProps) {
  // A single host changes none of these: the control plane refuses the read, so the card is not offered.
  if (project.deploymentMode === 'docker') return null;
  return <ClusterSettingsPanel project={project} />;
}

function ClusterSettingsPanel({ project }: ClusterSettingsCardProps) {
  const active = project.status === 'ACTIVE';
  const settings = useClusterSettings(project.projectId, active);

  return (
    <div
      className="rounded-lg border border-border-primary bg-surface-card p-4"
      data-testid="cluster-settings-card"
    >
      <h4 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-2">
        <HardDrive className="w-4 h-4" /> Size, plan and Postgres settings
      </h4>
      {!active && (
        <p className="text-xs text-text-secondary" data-testid="cluster-settings-inactive">
          The project must be active before its disk, plan or settings can change.
        </p>
      )}
      {active && settings.isLoading && <Loader2 className="w-4 h-4 animate-spin" />}
      {active && settings.isError && (
        <p className="text-xs text-color-error">{refusalMessage(settings.error)}</p>
      )}
      {active && settings.data && (
        <ClusterSettingsBody projectId={project.projectId} orgId={project.orgId} settings={settings.data} />
      )}
    </div>
  );
}

interface BodyProps {
  readonly projectId: string;
  readonly orgId?: string;
  readonly settings: ClusterSettings;
}

function ClusterSettingsBody({ projectId, orgId, settings }: BodyProps) {
  const resize = useResizeStorage(projectId);
  const tier = useChangeTier(projectId);
  const tune = useTuneParameters(projectId);
  const [size, setSize] = useState('');
  const [confirming, setConfirming] = useState<'resize' | 'tier' | null>(null);

  const current = gibibytes(settings.storageSize);
  const limit = gibibytes(settings.storageLimit);
  const wanted = Number(size);
  const canResize = Number.isInteger(wanted) && wanted > current && wanted <= limit;
  const failed = [resize, tier, tune].find((change) => change.isError);
  const busy = resize.isPending || tier.isPending || tune.isPending;

  return (
    <div className="space-y-4 text-xs text-text-secondary">
      <p>
        {settings.storageUsedBytes == null
          ? 'Databases used: unknown'
          : `${formatBytes(settings.storageUsedBytes)} used by the databases`}
        {' · '}
        <span className="text-text-primary font-medium">disk {settings.storageSize}</span>
        {' · '}
        {current < limit
          ? `grows up to ${settings.storageLimit} on this plan`
          : `fixed at ${settings.storageLimit} on this plan`}
        . {settings.instances} {settings.instances === 1 ? 'instance' : 'instances'}, {settings.cpu}{' '}
        CPU and {settings.memory} memory each. A disk can grow but never shrink.
      </p>
      {settings.canChange && current < limit && (
        <div className="flex items-center gap-2">
          <input
            type="number"
            min={current + 1}
            max={limit}
            value={size}
            onChange={(event) => setSize(event.target.value)}
            placeholder={`${current + 1}`}
            aria-label="New disk size in GiB"
            data-testid="resize-input"
            className={`${COMPACT_INPUT_CLASS} w-20`}
          />
          <span>GiB</span>
          <button
            type="button"
            className={buttonClass}
            disabled={!canResize || busy}
            onClick={() => setConfirming('resize')}
            data-testid="resize-btn"
          >
            Grow disk
          </button>
        </div>
      )}

      <div className="flex items-center gap-2">
        <span>
          Plan: <span className="text-text-primary font-medium">{settings.tier}</span>; organization
          plan: <span className="text-text-primary font-medium">{settings.orgTier}</span>.
        </span>
        {settings.canChange && (
          <button
            type="button"
            className={buttonClass}
            disabled={settings.tier === settings.orgTier || busy}
            onClick={() => setConfirming('tier')}
            data-testid="tier-apply-btn"
          >
            Move onto {settings.orgTier}
          </button>
        )}
      </div>

      <ClusterCopies projectId={projectId} settings={settings} busy={busy} />

      <ClusterServerless projectId={projectId} settings={settings} busy={busy} />

      <ParametersForm
        key={JSON.stringify(settings.parameters)}
        settings={settings}
        busy={busy}
        onSave={(parameters) => tune.mutate(parameters)}
      />

      <PlanBudgetLeft orgId={orgId} />
      {failed && (
        <p className="text-color-error" data-testid="cluster-settings-error">
          {refusalMessage(failed.error)}
        </p>
      )}

      <ConfirmModal
        open={confirming === 'resize'}
        onClose={() => setConfirming(null)}
        onConfirm={() => {
          setConfirming(null);
          resize.mutate(`${wanted}Gi`);
        }}
        title="Grow the disk"
        message={`The disk grows from ${settings.storageSize} to ${wanted}Gi while the database keeps running. It cannot be shrunk back.`}
        confirmLabel="Grow"
        loading={resize.isPending}
      />
      <ConfirmModal
        open={confirming === 'tier'}
        onClose={() => setConfirming(null)}
        onConfirm={() => {
          setConfirming(null);
          tier.mutate(settings.orgTier);
        }}
        title={`Move onto the ${settings.orgTier} plan`}
        message={`The database is resized to the ${settings.orgTier} plan. Instances restart one at a time, and connections drop while each restarts.`}
        confirmLabel="Move"
        loading={tier.isPending}
      />
    </div>
  );
}

// Each example is the Postgres default, or within the smallest plan's bounds.
const PARAMETER_EXAMPLES: Record<string, string> = {
  work_mem: '4MB',
  maintenance_work_mem: '64MB',
  effective_cache_size: '384MB',
  random_page_cost: '1.1',
  seq_page_cost: '1',
  effective_io_concurrency: '200',
  default_statistics_target: '100',
  jit: 'off',
  default_transaction_isolation: 'read committed',
  lock_timeout: '5s',
  deadlock_timeout: '1s',
};

interface ParametersFormProps {
  readonly settings: ClusterSettings;
  readonly busy: boolean;
  readonly onSave: (parameters: Record<string, string>) => void;
}

function ParametersForm({ settings, busy, onSave }: ParametersFormProps) {
  const [values, setValues] = useState<Record<string, string>>(settings.parameters);
  // A double click lands twice before `busy` disables the button; the second
  // save would only report the first as "busy".
  const sent = useRef(false);
  useEffect(() => {
    if (!busy) sent.current = false;
  }, [busy]);

  const save = () => {
    if (busy || sent.current) return;
    sent.current = true;
    // The server reads " 64 MB" as 64MB and enum values in any case; stray
    // spaces around a value are dropped here.
    const chosen = Object.fromEntries(
      Object.entries(values)
        .map(([name, value]) => [name, value.trim()])
        .filter(([, value]) => value !== ''),
    );
    onSave(chosen);
  };

  return (
    <div>
      <p className="mb-2">
        Postgres settings you may tune; empty means the default. Values are checked against the
        plan. Memory takes kB, MB, GB or TB (e.g. 64MB); times take ms, s, min or h (e.g. 5s).
      </p>
      <div className="grid grid-cols-1 gap-x-8 gap-y-2 lg:grid-cols-2">
        {settings.tunableParameters.map((name) => (
          <label
            key={name}
            className="flex items-center gap-3"
            data-testid={`param-${name}`}
          >
            <span className="w-44 shrink-0 font-mono [overflow-wrap:anywhere] sm:w-56">{name}</span>
            {settings.canChange ? (
              <input
                type="text"
                value={values[name] ?? ''}
                onChange={(event) => setValues({ ...values, [name]: event.target.value })}
                placeholder={PARAMETER_EXAMPLES[name]}
                className={`${COMPACT_INPUT_CLASS} w-32`}
              />
            ) : (
              <span className="font-mono text-text-primary">{values[name] ?? 'default'}</span>
            )}
          </label>
        ))}
      </div>
      {settings.canChange && (
        <button
          type="button"
          className={`${buttonClass} mt-2`}
          disabled={busy}
          onClick={save}
          data-testid="params-save-btn"
        >
          Save settings
        </button>
      )}
    </div>
  );
}
