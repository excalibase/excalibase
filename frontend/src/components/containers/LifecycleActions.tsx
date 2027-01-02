import { useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Loader2, Pause, Play, Trash2 } from 'lucide-react';
import {
  LifecycleFailedError,
  useDeleteApp,
  useFollowLifecycle,
  useForgetApp,
  usePauseApp,
  useRefreshApps,
  useResumeApp,
  type App,
  type LifecycleOperation,
  type PendingLifecycle,
} from '../../api/apps';
import { secondaryButton } from './ContainerBits';

const PENDING_TEXT: Record<LifecycleOperation, string> = {
  pause: 'Pausing',
  resume: 'Resuming',
  deletion: 'Deleting',
};

const PAUSABLE = new Set(['ACTIVE', 'FAILED', 'PAUSING']);

const canResume = (app: App): boolean =>
  (app.status === 'PAUSED' && app.replicas > 0) || app.status === 'RESUMING';

interface LifecycleActionsProps {
  readonly app: App;
  readonly deployed: boolean;
  readonly onError: (err: unknown) => void;
  // How often the app is read while an operation it started is under way.
  readonly followMs?: number;
  // The panel's Settings tab owns Delete, so the panel leaves it out here.
  readonly showDelete?: boolean;
  readonly resumeLabel?: string;
  // False while the platform refuses to start the app until its cause is removed.
  readonly allowStart?: boolean;
}

// Follows the operation the server accepted until the app shows it finished or
// records why it did not; a deleted app returns to the containers list.
export function useLifecycleFollow(app: App, followMs: number, onError: (err: unknown) => void, onDeleted?: () => void) {
  const navigate = useNavigate();
  const [pending, setPending] = useState<PendingLifecycle | null>(null);
  const follow = useFollowLifecycle(app.projectId, app.id, pending, followMs);
  const refresh = useRefreshApps(app.projectId);
  const forget = useForgetApp(app.projectId, app.id);
  const outcome = follow.data;
  const followError = follow.error;

  useEffect(() => {
    if (!pending) return;
    if (followError) {
      setPending(null);
      onError(followError);
      return;
    }
    if (!outcome || outcome.state === 'pending') return;
    setPending(null);
    if (outcome.state === 'done' && pending.operation === 'deletion') {
      if (onDeleted) onDeleted();
      else navigate(`/project/${app.projectId}/containers`);
      void forget();
      return;
    }
    if (outcome.state === 'failed') onError(new LifecycleFailedError(outcome.reason));
    void refresh();
  }, [outcome, followError, pending, onError, onDeleted, navigate, refresh, forget, app.projectId]);

  return { pending, start: setPending };
}

export function LifecycleActions({ app, deployed, onError, followMs = 3000, showDelete = true, resumeLabel = 'Resume', allowStart = true }: LifecycleActionsProps) {
  const pause = usePauseApp(app.projectId, app.id);
  const resume = useResumeApp(app.projectId, app.id);
  const hasDisk = app.disk !== undefined;
  const remove = useDeleteApp(app.projectId, app.id, hasDisk);
  const { pending, start } = useLifecycleFollow(app, followMs, onError);
  const [confirming, setConfirming] = useState(false);
  // Erasing a disk takes the same typed confirmation as deleting a project.
  const [typedName, setTypedName] = useState('');
  const busy = pause.isPending || resume.isPending || remove.isPending || pending !== null;
  const confirmed = !hasDisk || typedName === app.name;
  const started = (accepted: PendingLifecycle) => {
    onError(null);
    start(accepted);
  };
  // busy disables the buttons a render late; a second quick click would start the operation twice.
  const inFlight = useRef(false);
  const run = (action: typeof pause, onSuccess: (accepted: PendingLifecycle) => void) => {
    if (inFlight.current) return;
    inFlight.current = true;
    action.mutate(undefined, { onSuccess, onError, onSettled: () => { inFlight.current = false; } });
  };

  const confirmDelete = () =>
    run(remove, (accepted) => {
      setConfirming(false);
      started(accepted);
    });

  return (
    <>
      {pending && (
        <output className="flex items-center gap-1.5 text-sm text-text-secondary" data-testid="lifecycle-pending">
          <Loader2 className="w-4 h-4 animate-spin" />
          {PENDING_TEXT[pending.operation]}… this can take a few minutes
        </output>
      )}
      {deployed && PAUSABLE.has(app.status) && (
        <button
          type="button"
          onClick={() => run(pause, started)}
          disabled={busy}
          className={secondaryButton}
          data-testid="pause-button"
        >
          <Pause className="w-4 h-4" /> Pause
        </button>
      )}
      {allowStart && deployed && canResume(app) && (
        <button
          type="button"
          onClick={() => run(resume, started)}
          disabled={busy}
          className={secondaryButton}
          data-testid="resume-button"
        >
          <Play className="w-4 h-4" /> {resumeLabel}
        </button>
      )}
      {!showDelete ? null : confirming ? (
        <span className="flex items-center gap-2 text-sm">
          <span className="text-text-secondary" data-testid="delete-confirm-text">
            {hasDisk
              ? `This stops the container and removes it with its history, secret values and its disk: every file on the disk is erased. Type ${app.name} to confirm.`
              : 'This stops the container and removes it with its history and secret values.'}
          </span>
          {hasDisk && (
            <input
              value={typedName}
              onChange={(e) => setTypedName(e.target.value)}
              aria-label="Type the container name to confirm"
              placeholder={app.name}
              className="w-32 px-2 py-1 rounded-md bg-bg-tertiary border border-border-primary text-text-primary"
              data-testid="delete-confirm-name"
            />
          )}
          <button
            type="button"
            onClick={confirmDelete}
            disabled={busy || !confirmed}
            className="px-3 py-1.5 rounded-lg bg-red-600 text-white text-sm hover:bg-red-700 disabled:opacity-50"
            data-testid="delete-confirm"
          >
            Delete
          </button>
          <button
            type="button"
            onClick={() => {
              setConfirming(false);
              setTypedName('');
            }}
            className={secondaryButton}
            data-testid="delete-cancel"
          >
            Cancel
          </button>
        </span>
      ) : (
        <button
          type="button"
          onClick={() => setConfirming(true)}
          disabled={busy}
          className={secondaryButton}
          data-testid="delete-button"
        >
          <Trash2 className="w-4 h-4" /> Delete
        </button>
      )}
    </>
  );
}
