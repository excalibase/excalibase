import { useHoldSecret } from '../hooks/useHoldSecret';
import { useState } from 'react';
import { KeyRound } from 'lucide-react';
import { useResetPassword } from '../hooks/useProvisioning';
import { useProjectRole } from '../hooks/useProjectRole';
import { passwordProblem } from '../utils/databasePassword';
import { serverErrorMessage } from '../utils/serverError';
import type { StaleReplica, StaleReplicaReason } from '../types';
import { Button } from './Button';
import { DatabasePasswordField } from './DatabasePasswordField';
import { ProjectPasswordPanel } from './ProjectPasswordPanel';

type Step =
  | { kind: 'closed' }
  | { kind: 'asking' }
  | { kind: 'shown'; password: string; reader?: ReaderLogin; stale: Stale }
  | { kind: 'stale'; stale: Stale };

// The read-only login's new password, from the same answer as the owner's: shown once, held only in this step.
interface ReaderLogin {
  readonly username: string;
  readonly password: string;
}

interface Stale {
  readonly replicas: readonly StaleReplica[];
  readonly unchecked: boolean;
  // Copies that were not ready when the passwords changed: the reset worked, and their old sessions end once they are ready.
  readonly copiesCatchingUp: number;
  // The passwords changed, but the primary or a ready copy could not end the sessions opened with the old ones.
  readonly oldSessionsOpen: boolean;
}

const hasReplicaStale = (stale: Stale) => stale.replicas.length > 0 || stale.unchecked;
const hasStale = (stale: Stale) => hasReplicaStale(stale) || stale.copiesCatchingUp > 0 || stale.oldSessionsOpen;

function ReaderPasswordBlock({ reader }: { readonly reader: ReaderLogin }) {
  return (
    <section data-testid="reset-reader-block" aria-label="Read-only password" className="rounded-xl border border-amber-500/40 bg-amber-500/10 p-5 space-y-2">
      <h3 className="text-sm font-semibold text-text-primary">Your read-only password</h3>
      <p className="text-sm text-text-secondary">Copy it now. It will not be shown again.</p>
      <code data-testid="reset-reader-username" className="block bg-bg-tertiary border border-border-primary rounded px-3 py-2 text-xs font-mono text-text-primary break-all">{reader.username}</code>
      <code data-testid="reset-reader-password" className="block bg-bg-tertiary border border-border-primary rounded px-3 py-2 text-sm font-mono text-text-primary break-all">{reader.password}</code>
    </section>
  );
}

// What the reset left open on the database's own copies, apart from the read replicas.
function OldSessionsNotice({ stale }: { readonly stale: Stale }) {
  if (stale.copiesCatchingUp === 0 && !stale.oldSessionsOpen) return null;
  return (
    <output data-testid="old-sessions" className="block rounded-lg border border-color-warning/40 bg-color-warning/10 p-3 text-sm text-text-primary space-y-1">
      {stale.oldSessionsOpen && (
        <span className="block">The password was reset, but connections opened with the old password could not all be closed. Reset again to close them.</span>
      )}
      {stale.copiesCatchingUp > 0 && (
        <span className="block">
          The password was reset. {stale.copiesCatchingUp === 1 ? 'One copy of the database is' : `${stale.copiesCatchingUp} copies of the database are`} still
          catching up. Connections on {stale.copiesCatchingUp === 1 ? 'it' : 'them'} that were opened with the old password are closed as soon as {stale.copiesCatchingUp === 1 ? 'it is' : 'they are'} ready.
        </span>
      )}
    </output>
  );
}

// What each reason code means to the person reading it, and what is still wrong: a login that could not be
// saved still has the old password, while a replica that had not caught up only still has old sessions open.
const REASON_TEXT: Record<StaleReplicaReason, string> = {
  read_failed: 'the new login could not be read, so its saved read-only login still has the old password',
  refile_failed: 'the new login could not be saved, so its saved read-only login still has the old password',
  replay_timeout: 'the new login is saved, but the replica had not caught up in time, so sessions opened with the old password may still be open',
};

// A rotation that changed the read-only login but could not bring some replicas fully up to date; what is
// left to do for each is in its reason.
function StaleReplicasWarning({ stale, onDismiss }: { readonly stale: Stale; readonly onDismiss?: () => void }) {
  return (
    <div role="alert" data-testid="stale-replicas" className="rounded-lg border border-color-error/40 bg-color-error/10 p-3 text-sm text-text-primary space-y-2">
      <p className="font-medium">Some read replicas are not fully updated</p>
      {stale.unchecked ? (
        <p>The read replicas could not be checked, so some may still hold the old read-only password. It is saved again on the next rotation.</p>
      ) : (
        <>
          <p>These replicas are not fully up to date. The next rotation brings them up to date:</p>
          <ul className="list-disc pl-5 text-xs">
            {stale.replicas.map((replica) => (
              <li key={replica.replicaId}><span className="font-mono">{replica.replicaId}</span>: {REASON_TEXT[replica.reason] ?? replica.reason}</li>
            ))}
          </ul>
        </>
      )}
      {onDismiss && <Button type="button" variant="secondary" size="sm" onClick={onDismiss}>Dismiss</Button>}
    </div>
  );
}

// Resets the database password: the customer types a new one or leaves it
// blank for a generated one, and sees the result once in the one-time panel.
export function ResetPasswordButton({ projectId }: { readonly projectId: string }) {
  const { canAdmin } = useProjectRole(projectId);
  const reset = useResetPassword(projectId);
  const [step, setStep] = useState<Step>({ kind: 'closed' });
  const [chosen, setChosen] = useState('');
  const [problem, setProblem] = useState<string | undefined>();
  useHoldSecret('reset-password', step.kind === 'shown');

  if (!canAdmin) return null;

  const close = () => {
    reset.reset();
    setChosen('');
    setProblem(undefined);
    setStep({ kind: 'closed' });
  };

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    const found = passwordProblem(chosen) ?? undefined;
    setProblem(found);
    if (found) return;
    try {
      const answer = await reset.mutateAsync(chosen);
      reset.reset();
      setChosen('');
      const reader = answer.readerPassword ? { username: answer.readerUsername ?? 'excalibase_reader', password: answer.readerPassword } : undefined;
      setStep({ kind: 'shown', password: answer.password, reader, stale: { replicas: answer.staleReplicas ?? [], unchecked: answer.replicasUnchecked ?? false, copiesCatchingUp: answer.copiesCatchingUp ?? 0, oldSessionsOpen: answer.oldSessionsOpen ?? false } });
    } catch {
      // shown below from reset.error
    }
  };

  if (step.kind === 'shown') {
    const afterSaved = () => (hasStale(step.stale) ? setStep({ kind: 'stale', stale: step.stale }) : close());
    return (
      <div className="basis-full space-y-3">
        <OldSessionsNotice stale={step.stale} />
        {hasReplicaStale(step.stale) && <StaleReplicasWarning stale={step.stale} />}
        <ProjectPasswordPanel projectId={projectId} password={step.password} onDone={afterSaved} />
        {step.reader && <ReaderPasswordBlock reader={step.reader} />}
      </div>
    );
  }
  if (step.kind === 'stale') {
    return (
      <div className="basis-full space-y-3">
        <OldSessionsNotice stale={step.stale} />
        {hasReplicaStale(step.stale) ? (
          <StaleReplicasWarning stale={step.stale} onDismiss={close} />
        ) : (
          <Button type="button" variant="secondary" size="sm" onClick={close}>Dismiss</Button>
        )}
      </div>
    );
  }

  return (
    <>
      <Button variant="secondary" size="sm" className="inline-flex items-center" onClick={() => setStep({ kind: 'asking' })}>
        <KeyRound className="w-4 h-4 mr-1.5" /> Reset password
      </Button>
      {step.kind === 'asking' && (
        <div role="dialog" aria-modal="true" aria-label="Reset password" className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 p-4">
          <form onSubmit={(event) => void submit(event)} className="w-full max-w-md rounded-xl border border-border-primary bg-surface-card p-6 space-y-4">
            <h3 className="font-semibold text-text-primary">Reset password</h3>
            <p className="text-sm text-text-secondary">
              This changes the owner password and the passwords of the project's other logins, the read-only one included. Anything using an old password must be updated. The new passwords are shown once.
            </p>
            <DatabasePasswordField id="reset-password" label="New password (optional)" value={chosen} onChange={setChosen} error={problem} />
            {reset.error != null && (
              <p role="alert" className="text-xs text-color-error">{serverErrorMessage(reset.error, 'The password was not reset')}</p>
            )}
            <div className="flex justify-end gap-3">
              <Button type="button" variant="secondary" onClick={close}>Cancel</Button>
              <Button type="submit" disabled={reset.isPending}>Reset</Button>
            </div>
          </form>
        </div>
      )}
    </>
  );
}
