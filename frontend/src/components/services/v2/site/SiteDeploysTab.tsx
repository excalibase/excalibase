import { useState } from 'react';
import { apiErrorMessage } from '../../../../api/apps';
import { useDeploySite, useRereadSitesWhenShown, useRollbackSite, type IssuedDeployToken, type Site, type SiteDeploy } from '../../../../api/sites';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { SiteCiSnippet } from '../../../sites/SiteCiSnippet';
import { SiteDeployTokens } from '../../../sites/SiteDeployTokens';
import { SiteDomains } from '../../../sites/SiteDomains';
import { SiteGitBuilds } from '../../../sites/SiteGitBuilds';
import { SiteUpload } from '../../../sites/SiteUpload';
import { Spinner } from '../../../containers/ContainerBits';
import { formatWhen } from '../../../containers/appCopy';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { Notice, Section } from '../sections';
import { SiteDeployTable } from './SiteDeployTable';
import { siteDeployRows, type SiteDeployRow } from './siteDeployRows';

interface Props {
  readonly projectId: string;
  readonly site: Site;
  readonly deploys: readonly SiteDeploy[];
  readonly issued: IssuedDeployToken | null;
  readonly onIssued: (token: IssuedDeployToken | null) => void;
}

function LiveVersion({ site, deploys }: Pick<Props, 'site' | 'deploys'>) {
  const live = deploys.find((d) => d.live);
  const newerFailed = live !== undefined && deploys[0]?.status === 'FAILED';
  return (
    <Section id="site-live" title="Live version" aside={live && <a href={site.url} target="_blank" rel="noreferrer" className="text-[13px]" data-testid="site-url">Open site ↗</a>}>
      <p className="text-sm text-text-secondary">
        {live ? `Serving the deploy from ${formatWhen(live.createdAt)}.` : 'Nothing is live yet. Publish a version to put the site online.'}
        {newerFailed && ' The newer deploy failed, so visitors still see this one.'}
      </p>
    </Section>
  );
}

export function SiteDeploysTab({ projectId, site, deploys, issued, onIssued }: Props) {
  useRereadSitesWhenShown(projectId);
  const deploy = useDeploySite(projectId, site.id);
  const rollback = useRollbackSite(projectId, site.id);
  const { canDevelop, canAdmin, isLoading: roleLoading } = useProjectRole(projectId);
  const [asking, setAsking] = useState<SiteDeployRow | null>(null);
  const confirm = () => {
    if (asking?.action) rollback.mutate(asking.action.id);
    setAsking(null);
  };
  if (roleLoading) return <Spinner />;
  return (
    <div className="space-y-4" data-testid="site-deploys">
      {!canDevelop && <Notice testId="site-readonly">You are a Viewer on this project: you can read the deploys. Publishing, rolling back and deploy tokens need the Developer role.</Notice>}
      <LiveVersion site={site} deploys={deploys} />
      {canDevelop && (
        <Section id="site-publish" title="Publish a new version">
          <SiteUpload deploying={deploy.isPending} onDeploy={(archive) => deploy.mutateAsync(archive)} />
        </Section>
      )}
      <div className="space-y-2">
        <h3 className="text-sm font-semibold text-text-primary">Deploys</h3>
        {rollback.error != null && <p role="alert" className="rounded-lg border border-bad-border bg-bad-surface px-4 py-3 text-sm text-bad-text">{apiErrorMessage(rollback.error, 'The rollback failed')}</p>}
        {deploys.length === 0
          ? <p className="text-sm text-text-secondary" data-testid="site-deploys-empty">No deploys yet. Publish your build output above, or deploy from CI, to put the site online.</p>
          : <SiteDeployTable rows={siteDeployRows(deploys)} canRollBack={canDevelop} onRollBack={setAsking} />}
      </div>
      <SiteGitBuilds projectId={projectId} siteId={site.id} canDevelop={canDevelop} canAdmin={canAdmin} serverSite={site.kind === 'server'} />
      <Section id="site-domains" title="Domains">
        <SiteDomains projectId={projectId} siteId={site.id} canDevelop={canDevelop} />
      </Section>
      <Section id="site-ci" title="Deploy from CI">
        <SiteCiSnippet projectId={projectId} siteId={site.id} />
        {canDevelop && <SiteDeployTokens projectId={projectId} siteId={site.id} issued={issued} onIssuedChange={onIssued} />}
      </Section>
      <ConfirmModal
        open={asking !== null} onClose={() => setAsking(null)} onConfirm={confirm} confirmLabel="Roll back"
        title="Roll back the site"
        message={asking ? `Make the deploy of ${formatWhen(asking.createdAt)} live again? It serves those files with the routing it was published with.` : ''}
      />
    </div>
  );
}
