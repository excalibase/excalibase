import { useRef, useState } from 'react';
import { useCreateEdgeFunction } from '../../../hooks/useEdgeFunctions';
import type { EdgeFunction } from '../../../types/edgefn';
import { serverErrorMessage } from '../../../utils/serverError';
import { Alert } from '../../ui/v2/PageParts';
import { canDeploy, deployProblem, draftOf, blankDraft, INDEX, type Draft } from './functionDraft';
import { FilesEditor } from './FilesEditor';
import { RoleGate } from '../../shared/RoleGate';

interface Props {
  readonly projectId: string;
  // A function opened for editing; null is a new one.
  readonly editing: EdgeFunction | null;
  readonly onNew: () => void;
  // Called with the function's name once it is deployed, and with null when a new deploy starts.
  readonly onDone: (name: string | null) => void;
}


// Deploys one function: a new one, or a deployed one's source sent again under its id.
export function DeployForm({ projectId, editing, onNew, onDone }: Props) {
  const create = useCreateEdgeFunction(projectId);
  const inFlight = useRef(false);
  const [draft, setDraft] = useState<Draft>(() => (editing ? draftOf(editing) : blankDraft()));
  // Deploying over a record that cannot be read: the empty file it starts with is not the person's code yet.
  const unwritten = editing?.broken === true && draft.files.some((f) => f.path === INDEX && f.content.trim() === '');
  const problem = deployProblem(draft) ?? (unwritten ? 'index.ts is empty.' : null);
  const [active, setActive] = useState(0);
  const [error, setError] = useState<string | null>(null);
  const redeploy = editing !== null;
  const verb = redeploy ? 'Redeploy' : 'Deploy';

  const deploy = async () => {
    // A fast double click lands twice before the button is disabled; two deploys of one function race each other.
    if (inFlight.current || !canDeploy(draft) || unwritten) return;
    inFlight.current = true;
    setError(null);
    onDone(null);
    try {
      const saved = await create.mutateAsync({ id: draft.id.trim(), name: draft.name.trim(), files: [...draft.files] });
      onDone(saved.name);
      if (redeploy) onNew();
      setDraft(blankDraft());
      setActive(0);
    } catch (err) {
      setError(serverErrorMessage(err, 'The function was not deployed'));
    } finally {
      inFlight.current = false;
    }
  };

  return (
    <RoleGate projectId={projectId} need="developer" what="deploying a function" className="block">
      <section aria-labelledby="deploy-title" className="space-y-3 rounded-lg border border-border-primary bg-bg-secondary p-4 text-[13px]">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 id="deploy-title" className="text-sm font-semibold text-text-primary">{redeploy ? `Redeploy ${editing.name}` : 'New function'}</h2>
          {redeploy && <button type="button" className="ghost" onClick={onNew}>Start a new function</button>}
        </div>
        {editing?.broken && <p className="text-xs text-bad-text">This function&apos;s stored record is unreadable, so its code cannot be read. Put your code in index.ts and redeploy.</p>}
        {error && <Alert>{error}</Alert>}
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <label htmlFor="fn-id-field">ID (slug)</label>
            <input id="fn-id-field" className="inp font-mono" readOnly={redeploy} value={draft.id} placeholder="hello-world"
              onChange={(e) => setDraft({ ...draft, id: e.target.value })} data-testid="fn-id-input" />
          </div>
          <div className="flex flex-col gap-1.5">
            <label htmlFor="fn-name-field">Display name</label>
            <input id="fn-name-field" className="inp" value={draft.name} placeholder="Hello World" onChange={(e) => setDraft({ ...draft, name: e.target.value })} />
          </div>
        </div>
        <FilesEditor draft={draft} active={active} onActive={setActive} onChange={setDraft} />
        {problem && <p id="deploy-problem" data-testid="files-problem" className="text-xs text-bad-text">{problem}</p>}
        <button type="button" className="pri" aria-describedby={problem ? 'deploy-problem' : undefined} disabled={create.isPending || problem !== null} onClick={() => { void deploy(); }} data-testid="submit-fn-btn">
          {create.isPending ? 'Deploying…' : verb}
        </button>
      </section>
    </RoleGate>
  );
}
