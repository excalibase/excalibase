import type { Site } from '../../../../api/sites';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { DeleteSite, Routing, RoutingState } from '../../../../pages/SiteDetailPage';
import { Spinner } from '../../../containers/ContainerBits';
import { SiteServerEnv } from '../../../sites/SiteServerEnv';
import { Notice, Section } from '../sections';

interface Props {
  readonly projectId: string;
  readonly site: Site;
  readonly onDeleted: () => void;
}

export function SiteSettingsTab({ projectId, site, onDeleted }: Props) {
  const { canDevelop, isLoading } = useProjectRole(projectId);
  if (isLoading) return <Spinner />;
  return (
    <div className="space-y-4" data-testid="site-settings">
      {!canDevelop && <Notice testId="site-readonly">You are a Viewer on this project: you can read the settings. Changing them needs the Developer role.</Notice>}
      <Section id="site-routing" title="Routing">
        {canDevelop ? <Routing projectId={projectId} site={site} /> : <RoutingState site={site} />}
      </Section>
      {site.kind === 'server' && canDevelop ? (
        <Section id="site-env" title="Environment"><SiteServerEnv projectId={projectId} siteId={site.id} /></Section>
      ) : (
        <Section id="site-env" title="Variables"><p className="text-sm text-text-secondary">{site.kind !== 'server' ? 'A static site has no variables: it serves the files you deploy.' : 'Only a developer or an admin can change this site’s variables.'}</p></Section>
      )}
      {canDevelop && (
        <Section id="site-delete" title="Delete site">
          <DeleteSite projectId={projectId} site={site} afterDelete={onDeleted} />
        </Section>
      )}
    </div>
  );
}
