import { Link } from 'react-router-dom';
import type { Org } from '../../api/orgs';
import { StatusBadge } from '../../components/shared/StatusBadge';
import { PageHeader } from '../../components/ui/v2/PageParts';
import { ErrorState } from '../../components/ui/v2/ErrorState';
import { SkeletonTable } from '../../components/ui/Skeleton';
import { useInstances } from '../../hooks/useProvisioning';
import { listedProjects } from '../../utils/deletionState';
import { planLabel } from '../../hooks/useMemberOrgs';

// The default tab of an organization: its projects, each a link into its canvas.
export function OrgProjects({ org, canCreate }: { readonly org: Org; readonly canCreate: boolean }) {
  const instances = useInstances();
  const projects = listedProjects(instances.data ?? []).filter((p) => p.orgId === org.id);
  return (
    <div className="mx-auto flex w-full max-w-4xl flex-col gap-[18px]" data-testid="org-projects-page">
      <PageHeader
        title={org.name}
        description={`${org.slug} · ${planLabel(org.tier)}`}
        actions={canCreate ? <Link to="/provision" className="pri">New project</Link> : undefined}
      />
      {instances.isLoading && <SkeletonTable rows={3} cols={2} />}
      {instances.isLoadingError && <ErrorState title="Could not load projects" onRetry={() => { void instances.refetch(); }}>Try again in a moment.</ErrorState>}
      {instances.isSuccess && projects.length === 0 && (
        <div className="rounded-[10px] border border-border-primary bg-surface-card p-6 text-[13px]"><p className="text-base font-semibold">No projects yet</p><p className="text-text-secondary">Create one to start adding services.</p></div>
      )}
      <ul className="flex flex-col gap-2">
        {projects.map((p) => (
          <li key={p.projectId}>
            <Link to={`/project/${p.projectId}`} className="flex items-center gap-3 rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px] text-text-primary hover:border-purple-500/50">
              <span className="flex-1 font-medium">{p.projectName || p.projectId}</span>
              <StatusBadge status={p.databaseState ?? p.status} stage={p.currentStage} step={p.currentStep} deletionDueAt={p.deletionDueAt} />
            </Link>
          </li>
        ))}
      </ul>
    </div>
  );
}
