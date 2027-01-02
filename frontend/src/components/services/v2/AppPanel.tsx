import { useCallback } from 'react';
import { lazyPart } from '../../../utils/lazyPart';
import { Link } from 'react-router-dom';
import { apiErrorMessage, useApp, useAppFollowsDeploys, useDeploys, type App, type Deploy } from '../../../api/apps';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { AppLogs } from '../../containers/AppLogs';
import { currentDeploy } from '../../containers/currentDeploy';
import { Spinner } from '../../containers/ContainerBits';
import { LazyPart } from '../../ui/v2/LazyPart';
import { AppDeploysTab } from './app/AppDeploysTab';
import { AppSettingsTab } from './app/AppSettingsTab';
import { AppVariablesTab } from './app/AppVariablesTab';
import { draftKey, unsavedEdits, useVariableDrafts } from './app/variableDrafts';
import { appCardStatus } from './cardStatus';
import { PanelFrame } from './PanelFrame';
import { tabsFor } from './panelState';
import { APPS_STAGE } from '../../../utils/stage';

const POLL_MS = 2000;

// The charts are fetched when the Metrics tab is first opened.
const ProjectContainersSection = lazyPart(() => import('../../monitoring/ProjectContainersSection').then((m) => m.ProjectContainersSection));

function MetricsTab({ projectId }: { readonly projectId: string }) {
  const { enabled } = useFeatureEnabled('hostmetrics');
  if (enabled) return <LazyPart fallback={<Spinner />}><ProjectContainersSection projectId={projectId} /></LazyPart>;
  return (
    <p className="text-sm text-text-secondary">
      Per-app metrics are not available here. The project&apos;s resource use is on the{' '}
      <Link to={`/project/${projectId}/monitoring/metrics`} className="text-purple-400 hover:underline">Metrics</Link> tab.
    </p>
  );
}

interface TabBodyProps {
  readonly tab: string;
  readonly projectId: string;
  readonly app: App;
  readonly deploys: readonly Deploy[];
  readonly onClose: () => void;
}

function TabBody({ tab, projectId, app, deploys, onClose }: TabBodyProps) {
  const appId = app.id;
  const onDeleted = useCallback(() => {
    useVariableDrafts.getState().forget(projectId, appId);
    onClose();
  }, [projectId, appId, onClose]);
  switch (tab) {
    case 'variables':
      return <AppVariablesTab projectId={projectId} app={app} />;
    case 'metrics':
      return <MetricsTab projectId={projectId} />;
    case 'logs':
      return <AppLogs projectId={projectId} appId={app.id} />;
    case 'settings':
      return <AppSettingsTab projectId={projectId} app={app} onDeleted={onDeleted} />;
    default:
      return <AppDeploysTab projectId={projectId} app={app} deploys={deploys} />;
  }
}

interface AppPanelProps {
  readonly projectId: string;
  readonly appId: string;
  readonly tab: string;
  readonly onTab: (key: string) => void;
  readonly onClose: () => void;
}

export function AppPanel({ projectId, appId, tab, onTab, onClose }: AppPanelProps) {
  const { data: app, error } = useApp(projectId, appId);
  const { data: deploys = [] } = useDeploys(projectId, appId, POLL_MS);
  const drafts = useVariableDrafts((state) => state.typed);
  const typed = drafts[draftKey(projectId, appId)];
  const changed = unsavedEdits(drafts, projectId, appId);
  useAppFollowsDeploys(projectId, appId, currentDeploy(deploys));
  if (error || !app) {
    return (
      <PanelFrame title="App" onClose={onClose} idPrefix="app">
        {error ? <p role="alert" className="text-sm text-bad-text">{apiErrorMessage(error, 'Could not load this app')}</p> : <Spinner />}
      </PanelFrame>
    );
  }
  return (
    <PanelFrame title={app.name} subtitle={app.image} status={appCardStatus(app, deploys)} mark={APPS_STAGE.stage} note={APPS_STAGE.note} tabsLabel="App" tabs={tabsFor('app')} tab={tab} onTab={onTab} onClose={onClose} idPrefix="app">
      {typed && tab !== 'variables' && (
        <p role="status" className="mb-4 text-sm text-warn-text">
          The variable {typed.name || 'you typed'} is not added yet, so a deploy does not include it.{' '}
          <button type="button" className="underline" onClick={() => onTab('variables')}>Open Variables</button>
        </p>
      )}
      {changed.length > 0 && tab !== 'variables' && (
        <p role="status" className="mb-4 text-sm text-warn-text">
          The change of {changed.join(', ')} is not saved yet, so a deploy does not include it.{' '}
          <button type="button" className="underline" onClick={() => onTab('variables')}>Open Variables</button>
        </p>
      )}
      <TabBody tab={tab} projectId={projectId} app={app} deploys={deploys} onClose={onClose} />
    </PanelFrame>
  );
}
