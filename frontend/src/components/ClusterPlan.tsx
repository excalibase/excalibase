import { useState } from 'react';
import { ConfirmModal } from './ui/ConfirmModal';
import { refusalMessage, useChangeTier, type ClusterSettings } from '../api/clusterSettings';
import { COMPACT_INPUT_CLASS } from './ui/inputStyles';

interface ClusterPlanProps {
  readonly projectId: string;
  readonly settings: ClusterSettings;
  readonly busy: boolean;
  readonly mysql?: boolean;
}

// The furthest ahead the control plane takes a time.
const HORIZON_MS = 30 * 24 * 3600_000;

// pickedTime reads a datetime-local value, which is in the browser's own zone;
// null unless it is ahead and within the horizon.
function pickedTime(value: string): string | null {
  const at = new Date(value).getTime();
  const ahead = at - Date.now();
  return ahead > 0 && ahead <= HORIZON_MS ? new Date(at).toISOString() : null;
}

interface PlannedMoveProps {
  readonly planned: NonNullable<ClusterSettings['scheduledPlanChange']>;
  readonly canChange: boolean;
  readonly disabled: boolean;
  // What the owner of a missed move can do about it.
  readonly retry: string;
  readonly onCancel: () => void;
}

function PlannedMove({ planned, canChange, disabled, retry, onCancel }: PlannedMoveProps) {
  const at = new Date(planned.at).toLocaleString();
  return (
    <p className={planned.missed ? 'text-color-error' : ''} data-testid="planned-change">
      {planned.missed
        ? `The move onto ${planned.tier} planned for ${at} was not made. ${retry}`
        : `The database moves onto ${planned.tier} on ${at}.`}{' '}
      {canChange && (
        <button
          type="button"
          className="underline disabled:opacity-50"
          disabled={disabled}
          onClick={onCancel}
          aria-label={planned.missed ? 'Dismiss the missed move' : 'Cancel the planned move'}
        >
          {planned.missed ? 'Dismiss' : 'Cancel'}
        </button>
      )}
    </p>
  );
}

function ChangeRefusal({ error }: { readonly error: unknown }) {
  return (
    <p className="text-color-error" data-testid="cluster-settings-error">
      {refusalMessage(error)}
    </p>
  );
}

// PausedPlan is all a paused project offers of the plan: the move planned before it was paused, and its cancel.
export function PausedPlan({ projectId, settings }: Pick<ClusterPlanProps, 'projectId' | 'settings'>) {
  const change = useChangeTier(projectId);
  const planned = settings.scheduledPlanChange;
  return (
    <div className="mt-2 space-y-2 text-xs text-text-secondary">
      {planned && (
        <PlannedMove
          planned={planned}
          canChange={settings.canChange}
          disabled={change.isPending}
          retry="Choose a new time or move when the project is active."
          onCancel={() => change.mutate({ tier: planned.tier, cancelScheduled: true })}
        />
      )}
      {change.isError && <ChangeRefusal error={change.error} />}
    </div>
  );
}

// ClusterPlan moves the database onto the organization's plan. A database with
// one copy restarts for that, so the owner confirms it or picks a time (EXC-1086).
// A MySQL move is made now or not at all: the control plane plans none for later (EXC-1244).
export function ClusterPlan({ projectId, settings, busy, mysql = false }: ClusterPlanProps) {
  const change = useChangeTier(projectId);
  const [confirming, setConfirming] = useState(false);
  const planned = settings.scheduledPlanChange;
  const disabled = busy || change.isPending;
  const behind = settings.tier !== settings.orgTier;
  // A MySQL database is offered the move only while there is one to make and its copies are not filling.
  const offered = settings.canChange && (!mysql || (behind && !settings.copiesFilling));

  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2">
        <span>
          Plan: <span className="text-text-primary font-medium">{settings.tier}</span>; organization
          plan: <span className="text-text-primary font-medium">{settings.orgTier}</span>.
        </span>
        {offered && (
          <button
            type="button"
            className="px-3 py-1.5 bg-accent-primary hover:opacity-90 text-white text-xs font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            disabled={!behind || disabled}
            onClick={() => setConfirming(true)}
            data-testid="tier-apply-btn"
          >
            Move onto {settings.orgTier}
          </button>
        )}
      </div>

      {mysql && behind && settings.canChange && settings.copiesFilling && (
        <p>The plan can change once the new copies are full.</p>
      )}

      {planned && (
        <PlannedMove
          planned={planned}
          canChange={settings.canChange}
          disabled={disabled}
          retry="Choose a new time or move now."
          onCancel={() => change.mutate({ tier: planned.tier, cancelScheduled: true })}
        />
      )}
      {change.isError && <ChangeRefusal error={change.error} />}

      {confirming && (
        <PlanDialog
          mysql={mysql}
          settings={settings}
          loading={change.isPending}
          onClose={() => setConfirming(false)}
          onChoose={(choice) => {
            setConfirming(false);
            change.mutate({ tier: settings.orgTier, ...choice });
          }}
        />
      )}
    </div>
  );
}

interface PlanDialogProps {
  readonly settings: ClusterSettings;
  readonly mysql: boolean;
  readonly loading: boolean;
  readonly onClose: () => void;
  readonly onChoose: (choice: { acceptRestart?: boolean; at?: string }) => void;
}

// planMoveWords is what the move does to the database, said before it is confirmed.
function planMoveWords({ orgTier, instances, planChangeRestarts }: ClusterSettings, mysql: boolean): string {
  if (!mysql) {
    return planChangeRestarts
      ? 'This database has one copy, so changing its size restarts it. It is usually unavailable for less than a minute, and open connections drop.'
      : `The database is resized to the ${orgTier} plan. Instances restart one at a time, and connections drop while each restarts.`;
  }
  const cost = `The new size is what counts against your organization's plan and credit. If the disk is smaller than the ${orgTier} plan's starting disk, it grows with the move. A disk is never made smaller.`;
  if (instances > 1) {
    return `The database is resized to the ${orgTier} plan. Its servers restart one at a time. Writing pauses briefly while another server takes over, and open connections drop. ${cost}`;
  }
  if (planChangeRestarts) {
    return `Its one server restarts to take the ${orgTier} plan: reading and writing stop, usually for about a minute, and open connections drop. ${cost}`;
  }
  return `The database moves onto the ${orgTier} plan and keeps running. ${cost}`;
}

function PlanDialog({ settings, mysql, loading, onClose, onChoose }: PlanDialogProps) {
  const [later, setLater] = useState(false);
  const [time, setTime] = useState('');
  const restarts = settings.planChangeRestarts;
  const at = pickedTime(time);

  const confirm = () => {
    if (!restarts) return onChoose({});
    if (!later) return onChoose({ acceptRestart: true });
    const chosen = pickedTime(time);
    if (chosen) onChoose({ at: chosen });
  };

  let confirmLabel = 'Move';
  if (restarts) confirmLabel = later ? 'Plan the move' : 'Restart now';

  return (
    <ConfirmModal
      open
      onClose={onClose}
      onConfirm={confirm}
      title={`Move onto the ${settings.orgTier} plan`}
      message={planMoveWords(settings, mysql)}
      confirmLabel={confirmLabel}
      confirmDisabled={restarts && later && !at}
      loading={loading}
    >
      {restarts && !mysql && (
        <div className="space-y-2 text-sm text-text-secondary">
          <label className="flex items-center gap-2">
            <input type="radio" name="plan-when" checked={!later} onChange={() => setLater(false)} />
            Restart now
          </label>
          <label className="flex items-center gap-2">
            <input type="radio" name="plan-when" checked={later} onChange={() => setLater(true)} />
            Pick a time
          </label>
          {later && (
            <>
              <input
                type="datetime-local"
                value={time}
                onChange={(event) => setTime(event.target.value)}
                aria-label="Time of the change"
                className={COMPACT_INPUT_CLASS}
              />
              <p className="text-xs">Your local time, at most 30 days ahead.</p>
            </>
          )}
        </div>
      )}
    </ConfirmModal>
  );
}
