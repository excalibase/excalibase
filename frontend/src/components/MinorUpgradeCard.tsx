import { useState } from 'react';
import { ArrowUpCircle, Loader2 } from 'lucide-react';
import { useUpgradeMinorVersion } from '../hooks/useProvisioning';
import { ConfirmModal } from './ui/ConfirmModal';
import type { DatabaseInstance } from '../types';
import { serverErrorMessage } from '../utils/serverError';
import { isMySQLProject } from '../utils/engine';
import { RoleGate } from './shared/RoleGate';

interface MinorUpgradeCardProps {
  readonly project: DatabaseInstance;
}

// How the server's sentence about a MySQL upgrade it did not see finish begins. The project stays ACTIVE,
// so no failure banner shows it: it belongs beside the button that continues it.
const UNFINISHED_UPGRADE = 'The upgrade to MySQL ';

function unfinishedUpgrade(project: DatabaseInstance): string | undefined {
  const said = project.failureMessage ?? project.failureReason;
  return said?.startsWith(UNFINISHED_UPGRADE) ? said : undefined;
}

// MinorUpgradeCard offers the one version change a running project can take:
// the newest patch of the major it already runs. Moving between majors is a
// different operation and is deliberately not offered here.
//
// It is a lifecycle action, so it sits behind the same confirmation as pause
// and delete, and it reports the state the control plane answered with. The
// patch starts a rolling restart that outlives the request, so a card that
// repainted "done" on a 200 would be claiming something nobody observed.
export function MinorUpgradeCard({ project }: MinorUpgradeCardProps) {
  const [confirming, setConfirming] = useState(false);
  const upgrade = useUpgradeMinorVersion();

  const mysql = isMySQLProject(project);
  const engine = mysql ? 'MySQL' : 'PostgreSQL';
  const major = mysql ? project.mysqlVersion : project.postgresVersion;
  const blocked = project.status !== 'ACTIVE' || !major;
  const unfinished = mysql ? unfinishedUpgrade(project) : undefined;
  // A MySQL project stays on its 8.4 LTS series; Postgres on its major.
  const scope = mysql
    ? `This project runs MySQL ${major}. A minor upgrade takes the newest 8.4 release; the series does not change.`
    : `This project runs PostgreSQL ${major}. A minor upgrade takes the newest patch release of ${major} — the major does not change.`;

  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4" data-testid="minor-upgrade-card">
      <h4 className="text-sm font-medium text-text-primary mb-2">{engine} Version</h4>
      <p className="text-xs text-text-secondary mb-3">
        {major ? scope : `This project records no ${engine} version, so its newest patch cannot be resolved.`}
        {project.status !== 'ACTIVE' && ' The project must be active before it can be upgraded.'}
      </p>

      {unfinished && (
        <p role="alert" className="text-xs text-color-error mb-3" data-testid="minor-upgrade-unfinished">
          {unfinished}
        </p>
      )}

      <RoleGate projectId={project.projectId} need="admin" what="upgrading the database">
        <button
          type="button"
          onClick={() => setConfirming(true)}
          disabled={blocked || upgrade.isPending}
          data-testid="minor-upgrade-btn"
          className="flex items-center gap-2 px-4 py-2 bg-accent-primary hover:opacity-90 text-white text-sm font-medium rounded-lg transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
        >
          {upgrade.isPending ? <Loader2 className="w-4 h-4 animate-spin" /> : <ArrowUpCircle className="w-4 h-4" />}
          Upgrade to newest patch
        </button>
      </RoleGate>

      {upgrade.isError && (
        <p className="text-xs text-color-error mt-3" data-testid="minor-upgrade-error">
          {serverErrorMessage(upgrade.error, 'The upgrade was not started')}
        </p>
      )}

      {upgrade.isSuccess && upgrade.data && (
        <p className="text-xs text-text-secondary mt-3" data-testid="minor-upgrade-result">
          {mysql
            ? `Upgrade requested. If a newer patch exists, it is being rolled out now. The version shown (MySQL ${upgrade.data.mysqlVersion}) changes when the servers run it.`
            : `Upgrade requested. The project reports status ${upgrade.data.status} on PostgreSQL ${upgrade.data.postgresVersion}${upgrade.data.currentStage ? ` (${upgrade.data.currentStage})` : ''}. The restart is rolling; the project page shows it as it settles.`}
        </p>
      )}

      <ConfirmModal
        open={confirming}
        onClose={() => setConfirming(false)}
        onConfirm={() => {
          setConfirming(false);
          upgrade.mutate(project.projectId);
        }}
        title="Upgrade to the newest patch"
        message={`This restarts the database for "${project.projectId}" onto the newest patch release of ${engine} ${major}. Connections drop while each instance restarts.`}
        confirmLabel="Upgrade"
        loading={upgrade.isPending}
      />
    </div>
  );
}
