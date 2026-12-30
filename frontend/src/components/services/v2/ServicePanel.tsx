import { lazyPart } from '../../../utils/lazyPart';
import type { DatabaseInstance } from '../../../types';
import { Spinner } from '../../containers/ContainerBits';
import { LazyPart } from '../../ui/v2/LazyPart';
import { DatabasePanel } from './DatabasePanel';
import { PanelCloseButton } from './PanelFrame';
import type { ServiceRef } from './panelState';

// These panels are fetched when their kind of service is first opened. The database panel comes with
// the page: it is the one opened most, and fetching it on the click made that click visibly slower.
const AppPanel = lazyPart(() => import('./AppPanel').then((m) => m.AppPanel));
const FunctionsPanel = lazyPart(() => import('./FunctionsPanel').then((m) => m.FunctionsPanel));
const SitePanel = lazyPart(() => import('./SitePanel').then((m) => m.SitePanel));
const StoragePanel = lazyPart(() => import('./StoragePanel').then((m) => m.StoragePanel));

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
export function ServicePanel(props: ServicePanelProps) {
  const waiting = (
    <div className="flex min-w-0 flex-1 items-start justify-between gap-3 border-l border-border-primary bg-bg-secondary px-5 pt-[18px]">
      <div className="min-w-0 flex-1"><Spinner /></div>
      <PanelCloseButton onClose={props.onClose} />
    </div>
  );
  return (
    <LazyPart fallback={waiting}>
      <PanelOfKind {...props} />
    </LazyPart>
  );
}

function PanelOfKind({ projectId, service, tab, database, onTab, onClose }: ServicePanelProps) {
  switch (service.kind) {
    case 'database':
      return database ? <DatabasePanel project={database} tab={tab} onTab={onTab} onClose={onClose} /> : null;
    case 'app':
      return <AppPanel projectId={projectId} appId={service.id ?? ''} tab={tab} onTab={onTab} onClose={onClose} />;
    case 'site':
      return <SitePanel projectId={projectId} siteId={service.id ?? ''} tab={tab} onTab={onTab} onClose={onClose} />;
    case 'storage':
      return <StoragePanel projectId={projectId} bucketName={service.id ?? ''} tab={tab} onTab={onTab} onClose={onClose} />;
    case 'functions':
      return <FunctionsPanel projectId={projectId} tab={tab} onTab={onTab} onClose={onClose} />;
  }
}
