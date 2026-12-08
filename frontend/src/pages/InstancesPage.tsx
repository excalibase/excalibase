import { lazy, Suspense } from 'react';
import { useNavigate } from 'react-router-dom';
import { projectOperationMessage } from '../hooks/projectFollow';
import { useInstances, useDeprovisionDatabase } from '../hooks/useProvisioning';
import { StatusBadge } from '../components/shared/StatusBadge';
import { ProjectNameCell } from '../components/shared/ProjectNameCell';
import { Button } from '../components/Button';
import { Database, DatabaseZap, Loader2, Trash2, Eye, Sprout, Star, Crown } from 'lucide-react';
import { useAuthStore } from '../stores/auth-store';
import { DELETION_PROTECTED_REASON, isDeletionProtected } from '../utils/deletionProtection';
import { engineIcon, engineLabel } from '../utils/engine';
import { LayoutLoading } from '../components/layout/v2/LayoutLoading';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { formatInstant } from '../utils/instant';
import { ContainerLinks } from '../components/containers/ContainerNav';
const ProjectsPage = lazy(() => import('./home/ProjectsPage').then((m) => ({ default: m.ProjectsPage })));

const ADMIN_ROLES = new Set(['platform_admin', 'platform_operator']);

function getInstanceCountLabel(count: number): string {
  return `${count} instance${count === 1 ? '' : 's'}`;
}

// With studio_v2 on, the shared table replaces this page.
export function InstancesPage() {
  const { enabled } = useStudioV2();
  return enabled ? <Suspense fallback={<LayoutLoading />}><ProjectsPage /></Suspense> : <LegacyInstancesPage />;
}

function LegacyInstancesPage() {
  const { data: instances = [], isLoading } = useInstances();
  const deprovision = useDeprovisionDatabase();
  const navigate = useNavigate();
  const user = useAuthStore((s) => s.user);
  const canDelete = user != null && ADMIN_ROLES.has(user.role);

  const handleDelete = async (e: React.MouseEvent, projectId: string) => {
    e.stopPropagation();
    if (confirm(`Delete ${projectId}? It is stopped now and permanently deleted after 7 days; an org owner can cancel until then.`)) {
      try {
        await deprovision.mutateAsync(projectId);
      } catch (err) {
        alert(projectOperationMessage(err, `${projectId} was not scheduled for deletion`));
      }
    }
  };

  return (
    <div className="max-w-7xl mx-auto space-y-4">
      <div className="flex items-center justify-between">
        <p className="text-text-secondary text-sm">{getInstanceCountLabel(instances.length)}</p>
        <Button size="sm" onClick={() => navigate('/provision')}>
          <DatabaseZap className="w-4 h-4 mr-1.5" />
          Provision New
        </Button>
      </div>

      <ContainerLinks />
      <div className="bg-surface-card border border-border-primary rounded-xl overflow-hidden">
        {renderInstancesContent({ isLoading, instances, navigate, canDelete, deprovision, handleDelete })}
      </div>
    </div>
  );
}

interface InstancesContentArgs {
  readonly isLoading: boolean;
  readonly instances: ReturnType<typeof useInstances>['data'];
  readonly navigate: ReturnType<typeof useNavigate>;
  readonly canDelete: boolean;
  readonly deprovision: ReturnType<typeof useDeprovisionDatabase>;
  readonly handleDelete: (e: React.MouseEvent, projectId: string) => Promise<void>;
}

// renderInstancesContent flattens the loading / empty / table tri-state out of
// the JSX ternary chain (S3358) into an explicit early-return helper.
function renderInstancesContent(args: InstancesContentArgs) {
  if (args.isLoading) {
    return (
      <div className="flex items-center justify-center py-16">
        <Loader2 className="w-6 h-6 animate-spin text-accent-primary" />
      </div>
    );
  }
  const instances = args.instances ?? [];
  if (instances.length === 0) {
    return (
      <div className="text-center py-16">
        <Database className="w-12 h-12 mx-auto mb-3 text-text-tertiary" />
        <p className="text-text-secondary mb-4">No database instances found.</p>
        <Button onClick={() => args.navigate('/provision')}>Create your first database</Button>
      </div>
    );
  }
  return (
    <table className="w-full text-sm">
      <thead>
        <tr className="text-text-tertiary border-b border-border-primary bg-bg-secondary">
          <th className="text-left px-6 py-3 font-medium">Project</th>
          <th className="text-left px-6 py-3 font-medium">Type</th>
          <th className="text-left px-6 py-3 font-medium">Tier</th>
          <th className="text-left px-6 py-3 font-medium">Status</th>
          <th className="text-left px-6 py-3 font-medium">Created</th>
          <th className="px-6 py-3" />
        </tr>
      </thead>
      <tbody>
        {instances.map((inst) => (
          <tr
            key={inst.projectId}
            className="border-b border-border-primary last:border-0 hover:bg-surface-hover transition-colors cursor-pointer"
            onClick={() => args.navigate(`/project/${inst.projectId}`)}
          >
            <td className="px-6 py-4">
              <div className="flex items-center gap-2">
                <span className="text-lg">{engineIcon(inst)}</span>
                <ProjectNameCell projectId={inst.projectId} projectName={inst.projectName} />
              </div>
            </td>
            <td className="px-6 py-4 text-text-secondary">{engineLabel(inst)}</td>
            <td className="px-6 py-4">
              <TierBadge tier={inst.tier} />
            </td>
            <td className="px-6 py-4"><StatusBadge status={inst.status} stage={inst.currentStage} deletionDueAt={inst.deletionDueAt} /></td>
            <td className="px-6 py-4 text-text-tertiary">{formatInstant(inst.createdAt, 'date')}</td>
            <td className="px-6 py-4">
              <fieldset
                className="flex items-center gap-2 justify-end border-0 p-0 m-0"
                aria-label="Row actions"
              >
                <Button
                  variant="secondary"
                  size="sm"
                  onClick={(e) => { e.stopPropagation(); args.navigate(`/project/${inst.projectId}`); }}
                >
                  <Eye className="w-4 h-4" />
                </Button>
                {args.canDelete && (
                  <Button
                    variant="danger"
                    size="sm"
                    disabled={args.deprovision.isPending || isDeletionProtected(inst)}
                    title={isDeletionProtected(inst) ? DELETION_PROTECTED_REASON : 'Delete project'}
                    aria-label={`Delete ${inst.projectId}`}
                    data-testid={`delete-instance-${inst.projectId}`}
                    onClick={(e) => args.handleDelete(e, inst.projectId)}
                  >
                    <Trash2 className="w-4 h-4" />
                  </Button>
                )}
              </fieldset>
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const TIER_CONFIG: Record<string, { style: string; icon: React.ElementType; label: string }> = {
  FREE:       { style: 'bg-bg-tertiary text-text-secondary border-border-secondary',          icon: Sprout, label: 'Free'       },
  STANDARD:   { style: 'bg-blue-500/10 text-blue-400 border-blue-500/30',                    icon: Star,   label: 'Standard'  },
  ENTERPRISE: { style: 'bg-violet-500/10 text-violet-400 border-violet-500/30',              icon: Crown,  label: 'Enterprise'},
};

function TierBadge({ tier }: { readonly tier: string }) {
  const cfg = TIER_CONFIG[tier] ?? TIER_CONFIG.FREE;
  const Icon = cfg.icon;
  return (
    <span className={`inline-flex items-center gap-1 px-2 py-0.5 rounded text-xs border font-medium ${cfg.style}`}>
      <Icon className="w-3 h-3" />{cfg.label}
    </span>
  );
}
