import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { planLabel, useCurrentOrg } from '../hooks/useMemberOrgs';
import { useOrgUsage } from './usage/useOrgUsage';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import { CreditsSection } from './usage/CreditsSection';
import { PlanBudgetSection } from './usage/PlanBudgetSection';
import { appsValue, gib, Line, projectsValue, Section } from './usage/UsageParts';
import { PageHeader } from '../components/ui/v2/PageParts';
import { PAGE_CONTAINER_CLASS } from '../components/ui/v2/pageStyles';
import { SkeletonCard } from '../components/ui/Skeleton';
import { ErrorState } from '../components/ui/v2/ErrorState';

const CELL = 'px-3 py-2.5 text-left';

// Plan and use for the current org, read from the project and plan lists. CPU and memory are plan sizes, not live readings.
export function UsagePage() {
  useDocumentTitle('Usage & credits');
  const { orgName, tierName, tier, usage, isLoading, failed } = useOrgUsage();
  const credits = useFeatureEnabled('credits').enabled;
  const { org } = useCurrentOrg();
  const [month] = useState(() => new Date().toLocaleString(undefined, { month: 'long', year: 'numeric' }));
  return (
    <div className={PAGE_CONTAINER_CLASS} data-testid="usage-page">
      <PageHeader title="Usage & credits" description={`${orgName ?? 'Your organization'} · ${month}`} />
      {failed && <ErrorState title="Could not load your usage">Nothing was changed. Reload the page to try again.</ErrorState>}
      {isLoading && <SkeletonCard />}
      {!failed && !isLoading && !tierName && <p className="text-sm text-text-secondary">You are not in an organization yet. <Link to="/instances" className="text-purple-400 hover:text-purple-300">See your projects</Link></p>}
      <div className="grid items-start gap-4 [grid-template-columns:repeat(auto-fit,minmax(min(100%,320px),1fr))]">
      {credits && org && <CreditsSection orgId={org.id} />}
      {tierName && (
        <Section title="Plan">
          <Line label={orgName ?? 'Organization'} value={planLabel(tierName)} />
          {tier && <Line label="Database size" value={`${tier.cpu} CPU, ${tier.memory} memory per database`} />}
          {tier && <Line label="Disk per project" value={`${tier.storageSize}, up to ${tier.maxStorageSize}`} />}
          <p className="text-xs text-text-secondary">Each project can hold any services, within these caps.</p>
        </Section>
      )}
      </div>
      <PlanBudgetSection orgId={org?.id} />
      {usage && tierName && (
        <Section title="Usage">
          <Line label="Projects" value={projectsValue(usage.projects, usage.limitsKnown)} />
          <Line label="Databases" value={usage.databases} />
          {usage.storageGiB !== null && <Line label="Disk allocated" value={usage.storagePartial ? `≥ ${gib(usage.storageGiB)} (some unknown)` : gib(usage.storageGiB)} />}
          {usage.perProject.length > 0 && (
            <table className="w-full border-collapse text-text-primary">
              <thead className="bg-bg-secondary text-text-secondary"><tr><th className={CELL}>Project</th><th className={CELL}>Apps</th><th className={CELL}>Disk</th></tr></thead>
              <tbody>
                {usage.perProject.map((p) => (
                  <tr key={p.projectId} className="border-t border-border-primary">
                    <td className={CELL}><Link to={`/project/${p.projectId}`} className="hover:underline">{p.name}</Link></td>
                    <td className={CELL}>{appsValue(p.apps, tier)}</td>
                    <td className={CELL}>{p.storageGiB === null ? '—' : gib(p.storageGiB)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          <p className="text-text-secondary">Live CPU and memory readings are on each project's Usage tab.</p>
        </Section>
      )}
    </div>
  );
}
