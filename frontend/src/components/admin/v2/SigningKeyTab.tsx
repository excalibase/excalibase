import { useState } from 'react';
import { Button } from '../../Button';
import { useAuditLog } from '../../../hooks/useAdminConsole';
import type { AuditRow } from '../../../api/adminConsole';
import {
  signingKeyProblem, useSigningKeyOp, useSigningKeyStatus,
  type AuthPodKeys, type RingKey, type SigningKeyOp, type SigningKeyStatus,
} from '../../../api/signingKey';
import { formatInstant } from '../../../utils/instant';
import { relativeTime } from '../../../utils/relativeTime';
import { confirmWord, keyAge, promoteOpensAt, retireAfterOf } from '../../../utils/signingKeyView';
import { TypedConfirmDialog } from './TypedConfirmDialog';

type Step = 'stage' | 'promote' | 'retire' | 'emergency';

interface StepText { title: string; description: string; confirm: string; danger?: boolean }

const STEPS: Record<Step, StepText> = {
  stage: {
    title: 'Stage a new signing key',
    description: 'A new key is generated and published, but nothing signs with it yet. Every auth pod must already serve the current key id.',
    confirm: 'Stage',
  },
  promote: {
    title: 'Promote the staged key',
    description: 'The staged key starts signing and the current key is kept to verify older tokens. Nobody is signed out.',
    confirm: 'Promote',
  },
  retire: {
    title: 'Retire the previous key',
    description: 'The previous key stops verifying. Tokens it signed that are still unexpired stop working, so wait until the time shown.',
    confirm: 'Retire',
  },
  emergency: {
    title: 'Replace the signing key now',
    description: 'A new key signs at once and every other key is dropped. Every access token stops verifying; clients refresh with their refresh token. Use this after a compromise. Afterwards check the auth pods below and restart any pod still serving the old key. Customer backends may keep the old key set for about 30 s.',
    confirm: 'Replace key',
    danger: true,
  },
};

function KeyLine({ label, testId, children }: { readonly label: string; readonly testId: string; readonly children: React.ReactNode }) {
  return (
    <div data-testid={testId} className="rounded-lg border border-border-primary p-3">
      <p className="text-xs uppercase tracking-wide text-text-tertiary">{label}</p>
      {children}
    </div>
  );
}

function Kid({ value }: { readonly value: string }) {
  return <p className="break-all font-mono text-sm text-text-primary">{value}</p>;
}

function CurrentKey({ key_ }: { readonly key_: RingKey }) {
  return (
    <KeyLine label="Current key (signs)" testId="current-key">
      <Kid value={key_.kid} />
      <p className="text-xs text-text-secondary" title={formatInstant(key_.at)}>In use for {keyAge(key_.at)}</p>
    </KeyLine>
  );
}

function StagedKey({ key_ }: { readonly key_: RingKey }) {
  const opens = promoteOpensAt(key_.at);
  return (
    <KeyLine label="Staged key (published, does not sign yet)" testId="staged-key">
      <Kid value={key_.kid} />
      <p className="text-xs text-text-secondary">Staged {keyAge(key_.at)} ago; may sign from {formatInstant(opens)}</p>
    </KeyLine>
  );
}

function PreviousKey({ status, key_ }: { readonly status: SigningKeyStatus; readonly key_: RingKey }) {
  const until = retireAfterOf(status);
  return (
    <KeyLine label="Previous key (verifies older tokens)" testId="previous-key">
      <Kid value={key_.kid} />
      <p className="text-xs text-text-secondary">
        {until === null ? 'Still accepted; no retire time is recorded.' : `Still accepted until ${formatInstant(until)}`}
      </p>
    </KeyLine>
  );
}

function AuthPods({ pods }: { readonly pods: readonly AuthPodKeys[] }) {
  if (pods.length === 0) return null;
  return (
    <div data-testid="auth-pods" className="rounded-lg border border-border-primary p-3">
      <p className="text-xs uppercase tracking-wide text-text-tertiary">Auth pods and the keys they serve</p>
      <ul className="mt-1 space-y-1 text-sm">
        {pods.map((pod) => (
          <li key={pod.pod}>
            <span className="font-mono">{pod.pod}</span>{' '}
            {pod.error ? <span className="text-amber-400">could not be asked: {pod.error}</span> : <span className="break-all font-mono text-xs text-text-secondary">{(pod.kids ?? []).join(', ')}</span>}
          </li>
        ))}
      </ul>
    </div>
  );
}

function auditOutcome(row: AuditRow): string {
  try {
    const parsed = JSON.parse(row.details ?? '') as { outcome?: string; reason?: string };
    return [parsed.outcome, parsed.reason].filter(Boolean).join(': ');
  } catch {
    return '';
  }
}

function RecentChanges() {
  const query = useAuditLog({ action: 'signing_key.' });
  const rows = query.data?.pages[0]?.items ?? [];
  return (
    <section data-testid="signing-audit" aria-label="Recent changes" className="space-y-2">
      <h3 className="text-sm font-semibold text-text-primary">Recent changes</h3>
      {rows.length === 0 ? <p className="text-sm text-text-secondary">No changes logged yet.</p> : (
        <ul className="divide-y divide-border-primary text-sm">
          {rows.map((row) => (
            <li key={row.id} className="flex flex-wrap gap-x-3 py-1.5">
              <span className="font-mono text-xs">{row.action}</span>
              <span className="text-text-secondary">{auditOutcome(row)}</span>
              <span className="text-text-secondary">{row.actorEmail ?? row.actorId ?? 'system'}</span>
              <time className="text-text-tertiary" dateTime={row.at} title={formatInstant(row.at)}>{relativeTime(row.at)}</time>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

interface ActionsProps {
  readonly status: SigningKeyStatus;
  readonly repair: boolean;
  readonly busy: boolean;
  readonly onStep: (step: Step) => void;
  readonly onRepair: () => void;
}

function Actions({ status, repair, busy, onStep, onRepair }: ActionsProps) {
  return (
    <div className="flex flex-wrap gap-2">
      {mayStage(status) && <Button onClick={() => onStep('stage')} disabled={busy}>Stage a new key</Button>}
      {status.staged && <Button onClick={() => onStep('promote')} disabled={busy}>Promote staged key</Button>}
      {status.previous && <Button variant="secondary" onClick={() => onStep('retire')} disabled={busy}>Retire previous key</Button>}
      {repair && <Button variant="secondary" onClick={onRepair} disabled={busy}>Repair legacy keys</Button>}
      <Button variant="danger" onClick={() => onStep('emergency')} disabled={busy}>Replace key now (emergency)</Button>
    </div>
  );
}

// The routes are not mounted when the vault cannot do compare-and-set, which Studio sees as a 404.
function StatusProblem({ error }: { readonly error: unknown }) {
  const missing = (error as { response?: { status?: number } } | null)?.response?.status === 404;
  return (
    <p role="alert" aria-label="Signing key status unavailable" className="text-sm text-red-400">
      {missing ? 'Key rotation is not available on this install.' : 'The signing key status could not be read. Check the server log.'}
    </p>
  );
}

// A new key is refused while the previous one may still have live tokens, so the button is not offered then.
function mayStage(status: SigningKeyStatus): boolean {
  if (status.staged) return false;
  const until = retireAfterOf(status);
  return !status.previous || until === null || until <= Date.now();
}

// Rotating the token-signing key (EXC-17): stage, wait, promote, wait, retire; or replace it at once after a
// compromise. Platform admins only; the server refuses a step taken out of order and says why.
export function SigningKeyTab() {
  const status = useSigningKeyStatus();
  const operation = useSigningKeyOp();
  const [step, setStep] = useState<Step | null>(null);
  const [outcome, setOutcome] = useState<string | null>(null);
  const [problem, setProblem] = useState<string | null>(null);

  const run = (op: SigningKeyOp) => {
    setOutcome(null);
    setProblem(null);
    operation.mutate(op, {
      onSuccess: (next) => setOutcome(`${op} done. The current key is ${next.current.kid}.`),
      onError: (error) => setProblem(signingKeyProblem(error)),
      onSettled: () => setStep(null),
    });
  };

  if (status.isError) return <StatusProblem error={status.error} />;
  if (!status.data) return <p className="text-sm text-text-secondary">Loading the signing key…</p>;
  const ring = status.data;
  return (
    <div className="space-y-4" aria-label="Signing key">
      <p className="text-sm text-text-secondary">One key signs every end-user access token. The staged rotation never signs anyone out; the steps and their waits are in docs/signing-key-rotation.md.</p>
      <div className="grid gap-3 md:grid-cols-3">
        <CurrentKey key_={ring.current} />
        {ring.staged && <StagedKey key_={ring.staged} />}
        {ring.previous && <PreviousKey status={ring} key_={ring.previous} />}
      </div>
      <AuthPods pods={ring.authPods ?? []} />
      {(ring.warnings ?? []).length > 0 && (
        <ul role="alert" aria-label="Auth pods warnings" className="space-y-1 text-sm text-amber-400">
          {(ring.warnings ?? []).map((warning) => <li key={warning}>{warning}</li>)}
        </ul>
      )}
      {outcome && <output className="block text-sm text-emerald-400">{outcome}</output>}
      {problem && <p role="alert" aria-label="Rotation failed" className="text-sm text-red-400">{problem}</p>}
      <Actions status={ring} repair={problem?.includes('run mirror-legacy') ?? false} busy={operation.isPending}
        onStep={setStep} onRepair={() => run('mirror-legacy')} />
      {step && (
        <TypedConfirmDialog title={STEPS[step].title} description={STEPS[step].description} word={confirmWord(step)}
          confirmLabel={STEPS[step].confirm} danger={STEPS[step].danger} busy={operation.isPending}
          onConfirm={() => run(step)} onCancel={() => setStep(null)} />
      )}
      <RecentChanges />
    </div>
  );
}
