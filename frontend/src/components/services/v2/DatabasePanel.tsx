import { DatabaseRequired } from '../../DatabaseRequired';
import { DatabaseRunning } from '../../DatabaseRunning';
import { lazyPart } from '../../../utils/lazyPart';
import { Spinner } from '../../containers/ContainerBits';
import type { DatabaseInstance } from '../../../types';
import { databaseServiceStatus } from '../serviceStatus';
import { DbOverviewTab } from './DbOverviewTab';
import { PanelFrame } from './PanelFrame';
import { tabsFor } from './panelState';
import { engineLabel, isMySQLProject } from '../../../utils/engine';
import { BetaMark } from '../../ui/v2/BetaMark';
import { MYSQL_STAGE } from '../../../utils/stage';
import { LazyPart } from '../../ui/v2/LazyPart';

// The panel opens on the overview; the other tabs (editor, charts, logs) are fetched when first opened.
const DbBackupsTab = lazyPart(() => import('./DbBackupsTab').then((x) => x.DbBackupsTab));
const DbConnectTab = lazyPart(() => import('./DbConnectTab').then((x) => x.DbConnectTab));
const DbDataTab = lazyPart(() => import('./data/DbDataTab').then((x) => x.DbDataTab));
const DbLogsTab = lazyPart(() => import('./DbLogsTab').then((x) => x.DbLogsTab));
const DbMetricsTab = lazyPart(() => import('./DbMetricsTab').then((x) => x.DbMetricsTab));
const MoreTab = lazyPart(() => import('./more/MoreTab').then((x) => x.MoreTab));
const DbSettingsTab = lazyPart(() => import('./DbSettingsTab').then((x) => x.DbSettingsTab));

interface PanelProps {
  readonly tab: string;
  readonly onTab: (key: string) => void;
  readonly onClose: () => void;
}

// The guards are the ones the pages have on their own routes: a MySQL project
// or one still being set up gets the same explanation here.
function TabBody({ project, tab }: { readonly project: DatabaseInstance; readonly tab: string }) {
  switch (tab) {
    case 'connect':
      return <DbConnectTab project={project} />;
    case 'data':
      return (
        <DatabaseRequired mysql>
          <DatabaseRunning>
            <DbDataTab project={project} />
          </DatabaseRunning>
        </DatabaseRequired>
      );
    case 'backups':
      return (
        <DatabaseRequired mysql>
          <DbBackupsTab project={project} />
        </DatabaseRequired>
      );
    case 'metrics':
      return (
        <DatabaseRequired mysql>
          <DbMetricsTab project={project} />
        </DatabaseRequired>
      );
    case 'logs':
      return (
        <DatabaseRequired mysql>
          <DbLogsTab project={project} />
        </DatabaseRequired>
      );
    case 'more':
      return <MoreTab project={project} />;
    case 'settings':
      return <DbSettingsTab project={project} />;
    default:
      return <DbOverviewTab project={project} />;
  }
}

export function DatabasePanel({ project, tab, onTab, onClose }: PanelProps & { readonly project: DatabaseInstance }) {
  const mysql = isMySQLProject(project);
  return (
    <PanelFrame
      title="Database"
      subtitle={<>{engineLabel(project)}{mysql && <>{' '}<BetaMark stage={MYSQL_STAGE.stage} /></>}</>}
      note={mysql ? MYSQL_STAGE.note : undefined}
      status={databaseServiceStatus(project)}
      tabsLabel="Database"
      tabs={tabsFor('database')}
      tab={tab}
      onTab={onTab}
      onClose={onClose}
      idPrefix="db"
      guardTabs
    >
      <LazyPart key={tab} fallback={<Spinner />}>
        <TabBody project={project} tab={tab} />
      </LazyPart>
    </PanelFrame>
  );
}
