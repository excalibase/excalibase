import { useState } from 'react';
import { apiErrorMessage } from '../../../api/apps';
import { useSite, useSiteDeploys, type IssuedDeployToken } from '../../../api/sites';
import { Spinner } from '../../containers/ContainerBits';
import { siteCardStatus } from './cardStatus';
import { PanelFrame } from './PanelFrame';
import { tabsFor } from './panelState';
import { SiteDeploysTab } from './site/SiteDeploysTab';
import { SiteSettingsTab } from './site/SiteSettingsTab';

interface SitePanelProps {
  readonly projectId: string;
  readonly siteId: string;
  readonly tab: string;
  readonly onTab: (key: string) => void;
  readonly onClose: () => void;
}

export function SitePanel({ projectId, siteId, tab, onTab, onClose }: SitePanelProps) {
  const { data: site, error } = useSite(projectId, siteId);
  const { data: deploys = [] } = useSiteDeploys(projectId, siteId);
  // The deploy token is shown once; it lives here so a tab change keeps it, and the panel will not close over it.
  const [issued, setIssued] = useState<IssuedDeployToken | null>(null);
  if (error || !site) {
    return (
      <PanelFrame title="Site" onClose={onClose} idPrefix="site">
        {error ? <p role="alert" className="text-sm text-bad-text">{apiErrorMessage(error, 'Could not load this site')}</p> : <Spinner />}
      </PanelFrame>
    );
  }
  return (
    <PanelFrame title={site.name} subtitle={site.hostname} status={siteCardStatus(site, deploys)} tabsLabel="Site" tabs={tabsFor('site')} tab={tab} onTab={onTab} onClose={onClose} idPrefix="site" held={issued !== null}>
      {tab === 'settings'
        ? <SiteSettingsTab projectId={projectId} site={site} onDeleted={onClose} />
        : <SiteDeploysTab projectId={projectId} site={site} deploys={deploys} issued={issued} onIssued={setIssued} />}
    </PanelFrame>
  );
}
