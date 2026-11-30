import { lazy, Suspense } from 'react';
import { Spinner } from '../../containers/ContainerBits';
import type { DatabaseInstance } from '../../../types';
import { AppPanel } from './AppPanel';
import { DatabasePanel } from './DatabasePanel';
import { FunctionsPanel } from './FunctionsPanel';
import { PanelFrame } from './PanelFrame';
import type { ServiceRef } from './panelState';
import { SitePanel } from './SitePanel';

const StorageV2 = lazy(() => import('../../storage/v2/StorageV2').then((m) => ({ default: m.StorageV2 })));

interface ServicePanelProps {
  readonly projectId: string;
  readonly service: ServiceRef;
  readonly tab: string;
  // The database, when the project has one; the panel for a database is only built from it.
  readonly database?: DatabaseInstance;
  readonly onTab: (key: string) => void;
  readonly onClose: () => void;
}

// The side panel of the selected service. Each tab shows the page or component
// the service already has; this only arranges them.
export function ServicePanel({ projectId, service, tab, database, onTab, onClose }: ServicePanelProps) {
  switch (service.kind) {
    case 'database':
      return database ? <DatabasePanel project={database} tab={tab} onTab={onTab} onClose={onClose} /> : null;
    case 'app':
      return <AppPanel projectId={projectId} appId={service.id ?? ''} tab={tab} onTab={onTab} onClose={onClose} />;
    case 'site':
      return <SitePanel projectId={projectId} siteId={service.id ?? ''} tab={tab} onTab={onTab} onClose={onClose} />;
    case 'storage':
      return (
        <PanelFrame title={service.id ?? 'Storage'} subtitle="Storage bucket" onClose={onClose} idPrefix="storage">
          <Suspense fallback={<Spinner />}>
            <StorageV2 initialBucket={service.id} embedded />
          </Suspense>
        </PanelFrame>
      );
    case 'functions':
      return <FunctionsPanel projectId={projectId} tab={tab} onTab={onTab} onClose={onClose} />;
  }
}
