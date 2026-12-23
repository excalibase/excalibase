import { useState } from 'react';
import { Link } from 'react-router-dom';
import { GitFork, Loader2 } from 'lucide-react';
import {
  useReadReplicas,
  useFailedReplica,
  usePromoteReplica,
  useReplicaPromotion,
  isPromotionSettled,
  type ReadReplica,
  type ReplicaLag,
} from '../api/readReplicas';
import { refusalMessage } from '../api/clusterSettings';
import { useProjectRole } from '../hooks/useProjectRole';
import { ConfirmModal } from './ui/ConfirmModal';
import { StatusBadge } from './shared/StatusBadge';
import { Button } from './Button';
import { plainProvisionFailure } from '../utils/provisionFailure';

interface ReadReplicasCardProps {
  readonly projectId: string;
}

const ONE_WAY =
  'Promoting is one way. The replica stops following this database, can never be a replica again, gets its own ' +
  'credentials and counts as a project of its own against your plan. Anything this database wrote after the ' +
  'replica last caught up is not in it.';

function lagText(lag: ReplicaLag | undefined, status: string): string {
  if (status === 'FAILED') return 'failed';
  if (status !== 'ACTIVE') return 'being built';
  if (!lag) return 'lag unknown';
  if (!lag.streaming) return 'not receiving changes right now';
  if (lag.bytes === 0) return 'caught up';
  return `${lag.bytes.toLocaleString()} bytes and ${lag.seconds.toFixed(1)} s behind`;
}

// ReadReplicasCard lists a database's read replicas with how far each is behind, and lets an Admin
// promote one by hand (EXC-956). Hidden while there is no replica.
export function ReadReplicasCard({ projectId }: ReadReplicasCardProps) {
  const replicas = useReadReplicas(projectId, true);
  if (!replicas.data || replicas.data.length === 0) return null;

  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4" data-testid="read-replicas-card">
      <h4 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-2">
        <GitFork className="w-4 h-4" /> Read replicas
      </h4>
      <ul className="space-y-2">
        {replicas.data.map((replica) => (
          <ReplicaRow key={replica.projectId} projectId={projectId} replica={replica} />
        ))}
      </ul>
    </div>
  );
}

function ReplicaRow({ projectId, replica }: { readonly projectId: string; readonly replica: ReadReplica }) {
  const [confirming, setConfirming] = useState(false);
  const role = useProjectRole(projectId);
  const promote = usePromoteReplica(projectId);
  const promotion = useReplicaPromotion(projectId, replica.projectId, promote.isSuccess || replica.promoting === true);
  const state = promotion.data?.state ?? promote.data?.state;
  const asked = promote.isSuccess || replica.promoting === true;
  const unread = promotion.isError;
  const running = promote.isPending || (asked && !unread && state !== 'pending' && !isPromotionSettled(state));
  const pending = asked && !unread && state === 'pending';
  const name = replica.projectName || replica.projectId;
  const failed = replica.status === 'FAILED';
  const failure = useFailedReplica(replica.projectId, failed);

  return (
    <li className="flex flex-wrap items-center gap-3 text-sm" data-testid={`replica-${replica.projectId}`}>
      <span className="text-text-primary">{name}</span>
      {replica.databaseState && <StatusBadge status={replica.databaseState} />}
      <span className="text-xs text-text-secondary" data-testid={`replica-lag-${replica.projectId}`}>
        {lagText(replica.lag, replica.status)}
      </span>
      {role.canAdmin && (
        <Button
          size="sm"
          variant="secondary"
          className="ml-auto"
          disabled={replica.status !== 'ACTIVE' || running}
          onClick={() => setConfirming(true)}
          data-testid={`replica-promote-${replica.projectId}`}
        >
          {running ? <Loader2 className="w-4 h-4 animate-spin" /> : 'Promote'}
        </Button>
      )}
      {failed && (
        <p className="w-full break-words text-xs text-color-error" data-testid={`replica-failure-${replica.projectId}`}>
          <span>{failure.data?.failureMessage ?? plainProvisionFailure(failure.data?.failureReason, failure.data?.failureKind)}</span>{' '}
          <Link to={`/project/${replica.projectId}/settings`} aria-label={`Open ${name} settings`} className="text-purple-400 hover:underline">Open its settings</Link>
        </p>
      )}
      {running && (
        <p className="w-full text-xs text-text-secondary" data-testid={`replica-promoting-${replica.projectId}`}>
          Promoting. This can take a few minutes; you can leave this page.
        </p>
      )}
      {pending && (
        <p className="w-full text-xs text-text-secondary" data-testid={`replica-pending-${replica.projectId}`}>
          The promotion is waiting for the platform to pick it up again. Promote to start it now.
        </p>
      )}
      {state === 'failed' && (
        <p role="alert" className="w-full text-xs text-color-error" data-testid={`replica-promote-failed-${replica.projectId}`}>
          {promotion.data?.message ?? 'The promotion did not finish.'}
        </p>
      )}
      {promote.isError && (
        <p role="alert" className="w-full text-xs text-color-error" data-testid={`replica-promote-error-${replica.projectId}`}>
          {refusalMessage(promote.error)}
        </p>
      )}
      <ConfirmModal
        open={confirming}
        onClose={() => setConfirming(false)}
        onConfirm={() => {
          setConfirming(false);
          promote.mutate(replica.projectId);
        }}
        title={`Promote ${name}`}
        message={ONE_WAY}
        confirmText={name}
        confirmLabel="Promote"
        destructive
        loading={promote.isPending}
      />
    </li>
  );
}
