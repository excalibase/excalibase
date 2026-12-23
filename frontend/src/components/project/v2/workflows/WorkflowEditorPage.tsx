import { useState } from 'react';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { useCheckWorkflow, useDeleteWorkflow, useSaveWorkflow, useWorkflow, type Problem, type WorkflowDetail } from '../../../../api/workflows';
import { useProjectRole } from '../../../../hooks/useProjectRole';
import { useRouteProjectId } from '../../../../hooks/useRouteProjectId';
import { serverErrorMessage } from '../../../../utils/serverError';
import { CodeEditor } from '../../../documents/CodeEditor';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { ErrorState } from '../../../ui/v2/ErrorState';
import { Alert, ReadOnlyNote } from '../../../ui/v2/PageParts';
import { LoadingRows, ProjectPage } from '../ProjectPage';
import { Problems } from './Problems';
import { RevisionHistory } from './RevisionHistory';
import { RunDialog } from './RunDialog';

const EXAMPLE = `id: hello-world
name: Hello world
inputs:
  - id: who
    type: STRING
    default: world
tasks:
  - id: greet
    type: log
    message: hello {{ inputs.who }}
`;

export function WorkflowEditorPage() {
  const projectId = useRouteProjectId();
  const { workflowId = '' } = useParams<{ workflowId: string }>();
  const workflow = useWorkflow(projectId, workflowId);
  if (!workflowId) return <Editor key="new" projectId={projectId} />;
  if (workflow.data) return <Editor key={workflow.data.id} projectId={projectId} saved={workflow.data} />;
  return (
    <ProjectPage testId="workflow-editor" title="Workflow">
      {workflow.isError
        ? <ErrorState title="The workflow could not be loaded" onRetry={() => { void workflow.refetch(); }}>{serverErrorMessage(workflow.error, 'Nothing was changed; try again in a moment.')}</ErrorState>
        : <LoadingRows label="Loading the workflow" />}
    </ProjectPage>
  );
}

// The problems a refused save carries.
const refused = (error: unknown): Problem[] | undefined => (error as { response?: { data?: { problems?: Problem[] } } } | null)?.response?.data?.problems;

function useEditor(projectId: string, saved: WorkflowDetail | undefined) {
  const navigate = useNavigate();
  const [source, setSource] = useState(saved?.source ?? EXAMPLE);
  const check = useCheckWorkflow(projectId);
  const save = useSaveWorkflow(projectId, saved?.id ?? '');
  const edit = (text: string) => {
    setSource(text);
    check.reset();
    save.reset();
  };
  const onCheck = () => { save.reset(); check.mutate(source); };
  const onSave = () => {
    check.reset();
    save.mutate(source, { onSuccess: (stored) => { if (!saved) navigate(`/project/${projectId}/workflows/${stored.id}`); } });
  };
  const problems = refused(save.error) ?? (check.data?.valid === false ? check.data.problems : undefined);
  const failure = check.error ?? (save.error && !refused(save.error) ? save.error : null);
  return { source, edit, onCheck, onSave, check, save, problems, failure, changed: !saved || source !== saved.source };
}

function Editor({ projectId, saved }: { readonly projectId: string; readonly saved?: WorkflowDetail }) {
  const { canDevelop, isLoading } = useProjectRole(projectId);
  const editor = useEditor(projectId, saved);
  const tasks = editor.check.data?.valid ? (editor.check.data.tasks?.length ?? 0) : null;
  return (
    <ProjectPage testId="workflow-editor" title={saved?.name ?? 'New workflow'} description={saved ? `${saved.slug}, revision ${saved.currentRevision}` : 'A workflow is written in YAML.'}
      actions={<Actions projectId={projectId} saved={saved} canDevelop={canDevelop} editor={editor} />}>
      <Link className="text-[13px] text-accent-primary-hover hover:underline" to={`/project/${projectId}/workflows`}>All workflows</Link>
      {!isLoading && !canDevelop && <ReadOnlyNote testId="workflows-read-only">Changing and running workflows needs the Developer role or above.</ReadOnlyNote>}
      <CodeEditor value={editor.source} onChange={editor.edit} ariaLabel="Workflow definition" testId="workflow-source" height="420px" />
      {editor.problems && <Problems problems={editor.problems} />}
      {editor.failure != null && <Alert>{serverErrorMessage(editor.failure, 'Nothing was saved; try again in a moment.')}</Alert>}
      {tasks !== null && <output data-testid="workflow-valid" className="block text-sm text-ok-text">The definition is valid: {tasks} task{tasks === 1 ? '' : 's'}.</output>}
      {saved && <RevisionHistory projectId={projectId} workflowId={saved.id} current={saved.currentRevision} source={saved.source} />}
    </ProjectPage>
  );
}

interface ActionsProps {
  readonly projectId: string;
  readonly saved?: WorkflowDetail;
  readonly canDevelop: boolean;
  readonly editor: ReturnType<typeof useEditor>;
}

function Actions({ projectId, saved, canDevelop, editor }: ActionsProps) {
  const [running, setRunning] = useState(false);
  return (
    <div className="flex flex-wrap gap-2">
      <button type="button" className="btn" disabled={editor.check.isPending} onClick={editor.onCheck}>Check</button>
      {canDevelop && <button type="button" className="pri" disabled={!editor.changed || editor.save.isPending} onClick={editor.onSave}>{saved ? 'Save' : 'Create'}</button>}
      {canDevelop && saved && <button type="button" className="btn" disabled={!saved.enabled} title={saved.enabled ? undefined : 'Enable the workflow to run it'} onClick={() => setRunning(true)}>Run</button>}
      {canDevelop && saved && <DeleteWorkflow projectId={projectId} saved={saved} />}
      {running && saved && <RunDialog projectId={projectId} workflowId={saved.id} inputs={saved.definition?.inputs ?? []} onClose={() => setRunning(false)} />}
    </div>
  );
}

function DeleteWorkflow({ projectId, saved }: { readonly projectId: string; readonly saved: WorkflowDetail }) {
  const navigate = useNavigate();
  const remove = useDeleteWorkflow(projectId);
  const [asking, setAsking] = useState(false);
  return (
    <>
      <button type="button" className="dng" onClick={() => setAsking(true)}>Delete</button>
      {remove.isError && <Alert>{serverErrorMessage(remove.error, 'The workflow was not deleted')}</Alert>}
      <ConfirmModal open={asking} onClose={() => setAsking(false)} destructive title="Delete workflow" confirmLabel="Delete workflow"
        message="This stops its runs and removes the workflow, its revisions and its run history." confirmText={saved.slug} loading={remove.isPending}
        onConfirm={() => remove.mutate(saved.id, { onSuccess: () => navigate(`/project/${projectId}/workflows`), onError: () => setAsking(false) })} />
    </>
  );
}
