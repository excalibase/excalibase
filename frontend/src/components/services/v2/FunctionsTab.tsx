import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useApiUrl } from '../../../hooks/useDeploymentMode';
import { useDeleteEdgeFunction } from '../../../hooks/useEdgeFunctions';
import { useProjectRole } from '../../../hooks/useProjectRole';
import type { EdgeFunction } from '../../../types/edgefn';
import { connectEndpoints } from '../../../utils/connectSnippets';
import { serverErrorMessage } from '../../../utils/serverError';
import { formatWhen } from '../../containers/appCopy';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { FunctionDetail } from './functions/FunctionDetail';
import { RecentLogs, SecretsSummary } from './functions/FunctionSummaries';
import { Notice, headRow, tableClass, tableWrap, td, th, toneText } from './sections';

interface Props {
  readonly projectId: string;
  readonly functions: readonly EdgeFunction[];
  readonly onTab: (key: string) => void;
}

function FunctionState({ fn }: { readonly fn: EdgeFunction }) {
  if (fn.broken) return <span className="text-bad-text">Cannot be read</span>;
  return <span className={fn.active ? toneText.success : 'text-text-tertiary'}>{fn.active ? 'Ready' : 'Inactive'}</span>;
}

export function FunctionsTab({ projectId, functions, onTab }: Props) {
  const { apiUrl, isLoading } = useApiUrl();
  const { canDevelop } = useProjectRole(projectId);
  const remove = useDeleteEdgeFunction(projectId);
  const [chosen, setChosen] = useState<string | null>(null);
  const [target, setTarget] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const selected = functions.find((fn) => fn.id === chosen) ?? functions[0];
  const invokeBase = apiUrl ? connectEndpoints(apiUrl, projectId).functions : undefined;
  const confirm = () => {
    if (!target) return;
    setError(null);
    remove.mutate(target, {
      onSuccess: () => setTarget(null),
      // Close the dialog so the reason is not hidden behind it.
      onError: (err) => { setTarget(null); setError(serverErrorMessage(err, 'The function was not deleted')); },
    });
  };
  if (isLoading) return null;
  return (
    <div className="space-y-4" data-testid="functions-list">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 className="text-sm font-semibold text-text-primary">Your functions</h3>
        {canDevelop && <Link to={`/project/${projectId}/edge-functions`} className="pri">New function</Link>}
      </div>
      {error && <p role="alert" className="text-sm text-bad-text">{error}</p>}
      {functions.length === 0 && <Notice>No functions in this project.</Notice>}
      {functions.length > 0 && (
        <div className={tableWrap}>
          <table className={tableClass} aria-label="Functions">
            <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Status</th><th className={th}>Last deployed</th></tr></thead>
            <tbody>
              {functions.map((fn) => (
                <tr key={fn.id} aria-selected={fn.id === selected?.id} className={fn.id === selected?.id ? 'bg-surface-hover' : undefined}>
                  <td className={td}><button type="button" className="text-accent-primary-hover hover:underline" aria-label={fn.name} onClick={() => setChosen(fn.id)}>{fn.name}</button><span className="block text-xs text-text-tertiary">v{fn.version}{!fn.broken && ` · ${fn.files.length} ${fn.files.length === 1 ? 'file' : 'files'}`}</span></td>
                  <td className={td}><FunctionState fn={fn} /></td>
                  <td className={`${td} text-text-tertiary`}>{formatWhen(fn.updatedAt)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {selected && <FunctionDetail key={selected.id} projectId={projectId} fn={selected} invokeBase={invokeBase} canDevelop={canDevelop} onDelete={setTarget} />}
      {selected && canDevelop && <RecentLogs projectId={projectId} fnId={selected.id} onOpen={() => onTab('logs')} />}
      {canDevelop && <SecretsSummary projectId={projectId} onAdd={() => onTab('secrets')} />}
      <ConfirmModal
        open={target !== null} onClose={() => setTarget(null)} onConfirm={confirm} title="Delete function"
        message={`This will remove "${target}" from this project.`} confirmText={target ?? ''} confirmLabel="Delete" destructive loading={remove.isPending}
      />
    </div>
  );
}
