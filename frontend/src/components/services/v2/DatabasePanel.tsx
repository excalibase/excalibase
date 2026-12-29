import { DatabaseRequired } from '../../DatabaseRequired';
import { DatabaseRunning } from '../../DatabaseRunning';
import { lazy } from 'react';
import { Spinner } from '../../containers/ContainerBits';
import type { DatabaseInstance } from '../../../types';
import { databaseServiceStatus } from '../serviceStatus';
import { DbOverviewTab } from './DbOverviewTab';
import { PanelFrame } from './PanelFrame';
import { tabsFor } from './panelState';
import { engineLabel, isMySQLProject, MYSQL_BETA_NOTE } from '../../../utils/engine';
import { BetaMark } from '../../ui/v2/BetaMark';
import { LazyPart } from '../../ui/v2/LazyPart';

// The panel opens on the overview; the other tabs (editor, charts, logs) are fetched when first opened.
const DbBackupsTab = lazy(() => import('./DbBackupsTab').then((x) => ({ default: x.DbBackupsTab })));
const DbConnectTab = lazy(() => import('./DbConnectTab').then((x) => ({ default: x.DbConnectTab })));
const DbDataTab = lazy(() => import('./data/DbDataTab').then((x) => ({ default: x.DbDataTab })));
const DbLogsTab = lazy(() => import('./DbLogsTab').then((x) => ({ default: x.DbLogsTab })));
const DbMetricsTab = lazy(() => import('./DbMetricsTab').then((x) => ({ default: x.DbMetricsTab })));
const MoreTab = lazy(() => import('./more/MoreTab').then((x) => ({ default: x.MoreTab })));
const DbSettingsTab = lazy(() => import('./DbSettingsTab').then((x) => ({ default: x.DbSettingsTab })));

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
      subtitle={<>{engineLabel(project)}{mysql && <>{' '}<BetaMark /></>}</>}
      note={mysql ? MYSQL_BETA_NOTE : undefined}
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
