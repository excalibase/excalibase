import { useEdgeFunctions } from '../../../hooks/useEdgeFunctions';
import type { EdgeFunction } from '../../../types/edgefn';
import { serverErrorMessage } from '../../../utils/serverError';
import { ErrorState } from '../../ui/v2/ErrorState';
import { LoadingRows, EmptyNote } from '../../project/v2/ProjectPage';
import { READ_CHANGED_NOTHING } from '../../containers/ReadFailed';

interface Props {
  readonly projectId: string;
  readonly editingId: string | null;
  readonly onEdit: (fn: EdgeFunction) => void;
}

// The project's deployed functions; opening one loads its source into the form to read or deploy again.
export function ExistingFunctions({ projectId, editingId, onEdit }: Props) {
  const functions = useEdgeFunctions(projectId);
  if (functions.isLoading) return <LoadingRows label="Loading" />;
  if (functions.isError) {
    return (
      <ErrorState title="The functions could not be loaded" onRetry={() => { void functions.refetch(); }}>
        {serverErrorMessage(functions.error, READ_CHANGED_NOTHING)}
      </ErrorState>
    );
  }
  const list = functions.data ?? [];
  if (list.length === 0) return <EmptyNote>No functions in this project yet. Deploy your first one above.</EmptyNote>;
  return (
    <section aria-labelledby="deployed-title" className="space-y-2 rounded-lg border border-border-primary bg-bg-secondary p-4 text-[13px]">
      <h2 id="deployed-title" className="text-sm font-semibold text-text-primary">Deployed functions ({list.length})</h2>
      <ul className="divide-y divide-border-primary">
        {list.map((fn) => (
          <li key={fn.id} className="flex items-center justify-between gap-3 py-2">
            <span className="min-w-0">
              <span className="block truncate text-text-primary">{fn.name}</span>
              <span className="block text-xs text-text-tertiary">{fn.id} · v{fn.version} · {fn.broken ? <span className="text-bad-text">cannot be read</span> : `${fn.files.length} ${fn.files.length === 1 ? 'file' : 'files'}`}</span>
            </span>
            <button type="button" className="btn" data-testid={`fn-item-${fn.id}`} aria-pressed={fn.id === editingId} aria-label={`Edit ${fn.name}`} onClick={() => onEdit(fn)}>Edit</button>
          </li>
        ))}
      </ul>
    </section>
  );
}
