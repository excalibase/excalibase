import { Link, useSearchParams } from 'react-router-dom';
import { useSetWorkflowEnabled, useWorkflows, type Workflow } from '../../../../api/workflows';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { formatInstant } from '../../../../utils/instant';
import { serverErrorMessage } from '../../../../utils/serverError';
import { Badge } from '../../../ui/v2/Badge';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { Alert, ReadOnlyNote } from '../../../ui/v2/PageParts';
import { TabStrip } from '../../../ui/v2/TabStrip';
import { headRow, tableClass, tableWrap, td, th } from '../../../services/v2/sections';
import { EmptyNote, LoadingRows, ProjectPage } from '../ProjectPage';
import { RunsTable } from './RunsTable';

const TABS = [{ key: 'workflows', label: 'Workflows' }, { key: 'runs', label: 'Runs' }] as const;

// The project's workflows and their runs (EXC-296).
export function WorkflowsPage() {
  const projectId = useRouteProjectId();
  const [params, setParams] = useSearchParams();
  const view = params.get('view') === 'runs' ? 'runs' : 'workflows';
  const { canDevelop, isLoading } = useProjectRole(projectId);
  return (
    <ProjectPage testId="workflows-page" title="Workflows" description="Steps the platform runs for this project, on request."
      actions={canDevelop ? <Link className="pri" to={`/project/${projectId}/workflows/new`}>New workflow</Link> : undefined}>
      {!isLoading && !canDevelop && <ReadOnlyNote testId="workflows-read-only">Changing and running workflows needs the Developer role or above.</ReadOnlyNote>}
      <TabStrip label="Workflow views" tabs={TABS} active={view} onSelect={(key) => setParams(key === 'runs' ? { view: 'runs' } : {})} />
      {view === 'runs' ? <RunsTable projectId={projectId} /> : <WorkflowList projectId={projectId} canDevelop={canDevelop} />}
    </ProjectPage>
  );
}

function WorkflowList({ projectId, canDevelop }: { readonly projectId: string; readonly canDevelop: boolean }) {
  const list = useWorkflows(projectId);
  const setEnabled = useSetWorkflowEnabled(projectId);
  if (list.isLoading) return <LoadingRows label="Loading workflows" />;
  if (list.isError) {
    return <ErrorState title="The workflows could not be loaded" onRetry={() => { void list.refetch(); }}>{serverErrorMessage(list.error, 'Nothing was changed; try again in a moment.')}</ErrorState>;
  }
  if (!list.data?.length) return <EmptyNote>No workflows in this project.</EmptyNote>;
  return (
    <>
      {setEnabled.isError && <Alert>{serverErrorMessage(setEnabled.error, 'The workflow was not changed')}</Alert>}
      <div className={tableWrap}>
        <table className={tableClass} aria-label="Workflows">
          <thead><tr className={headRow}>{['Name', 'State', 'Revision', 'Changed', ''].map((h) => <th key={h} className={th}>{h}</th>)}</tr></thead>
          <tbody>
            {list.data.map((w) => (
              <Row key={w.id} workflow={w} projectId={projectId} canDevelop={canDevelop} busy={setEnabled.isPending}
                onToggle={() => setEnabled.mutate({ id: w.id, enabled: !w.enabled })} />
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

interface RowProps {
  readonly workflow: Workflow;
  readonly projectId: string;
  readonly canDevelop: boolean;
  readonly busy: boolean;
  readonly onToggle: () => void;
}

function Row({ workflow, projectId, canDevelop, busy, onToggle }: RowProps) {
  const verb = workflow.enabled ? 'Disable' : 'Enable';
  return (
    <tr>
      <td className={td}>
        <Link className="text-accent-primary-hover hover:underline" to={`/project/${projectId}/workflows/${workflow.id}`}>{workflow.name}</Link>
        <span className="block text-xs text-text-tertiary">{workflow.slug}</span>
      </td>
      <td className={td}><Badge tone={workflow.enabled ? 'ok' : 'neutral'}>{workflow.enabled ? 'Enabled' : 'Disabled'}</Badge></td>
      <td className={td}>{workflow.currentRevision}</td>
      <td className={td}>{formatInstant(workflow.updatedAt)}</td>
      <td className={`${td} text-right`}>
        {canDevelop && <button type="button" className="ghost" disabled={busy} aria-label={`${verb} ${workflow.name}`} onClick={onToggle}>{verb}</button>}
      </td>
    </tr>
  );
}
