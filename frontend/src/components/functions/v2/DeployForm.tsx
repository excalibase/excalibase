import { useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { useCreateEdgeFunction } from '../../../hooks/useEdgeFunctions';
import type { EdgeFunction } from '../../../types/edgefn';
import { serverErrorMessage } from '../../../utils/serverError';
import { Alert } from '../../ui/v2/PageParts';
import { canDeploy, draftOf, blankDraft, type Draft } from './functionDraft';
import { FilesEditor } from './FilesEditor';

interface Props {
  readonly projectId: string;
  // A function opened for editing; null is a new one.
  readonly editing: EdgeFunction | null;
  readonly onNew: () => void;
}

const duplicate = (draft: Draft): boolean => new Set(draft.files.map((f) => f.path.trim())).size !== draft.files.length;

// Deploys one function: a new one, or a deployed one's source sent again under its id.
export function DeployForm({ projectId, editing, onNew }: Props) {
  const create = useCreateEdgeFunction(projectId);
  const inFlight = useRef(false);
  const [draft, setDraft] = useState<Draft>(() => (editing ? draftOf(editing) : blankDraft()));
  const [active, setActive] = useState(0);
  const [done, setDone] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const redeploy = editing !== null;
  const verb = redeploy ? 'Redeploy' : 'Deploy';

  const deploy = async () => {
    // A fast double click lands twice before the button is disabled; two deploys of one function race each other.
    if (inFlight.current || !canDeploy(draft)) return;
    inFlight.current = true;
    setError(null);
    setDone(null);
    try {
      const saved = await create.mutateAsync({ id: draft.id.trim(), name: draft.name.trim(), files: [...draft.files] });
      setDone(saved.name);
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
    <section aria-labelledby="deploy-title" className="space-y-3 rounded-lg border border-border-primary bg-bg-secondary p-4 text-[13px]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 id="deploy-title" className="text-sm font-semibold text-text-primary">{redeploy ? `Redeploy ${editing.name}` : 'New function'}</h2>
        {redeploy && <button type="button" className="ghost" onClick={onNew}>Start a new function</button>}
      </div>
      {done && (
        <p data-testid="deploy-done" role="status" className="rounded-lg border border-ok-border bg-ok-surface px-3 py-2 text-ok-text">
          Deployed {done}.{' '}
          <Link to={`/project/${projectId}?service=functions&tab=functions`} className="underline">Open it in the Functions panel</Link>
        </p>
      )}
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
      {duplicate(draft) && <p data-testid="files-problem" className="text-xs text-bad-text">Two files have the same name; each file needs its own.</p>}
      <button type="button" className="pri" disabled={create.isPending || !canDeploy(draft)} onClick={() => { void deploy(); }} data-testid="submit-fn-btn">
        {create.isPending ? 'Deploying…' : verb}
      </button>
    </section>
  );
}
