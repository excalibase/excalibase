import { useRef, useState } from 'react';
import { useObjects, type Bucket } from '../../../../hooks/useStorage';
import { formatBytes } from '../../../../utils/formatBytes';
import { serverErrorMessage } from '../../../../utils/serverError';
import { formatWhen } from '../../../containers/appCopy';
import { Spinner } from '../../../containers/ContainerBits';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { Notice, headRow, tableClass, tableWrap, td, th } from '../sections';
import { crumbs, listAt } from './objectRows';
import { useObjectActions } from './useObjectActions';

interface Props {
  readonly projectId: string;
  readonly bucket: Bucket;
  readonly canWrite: boolean;
}

const link = 'text-accent-primary-hover hover:underline';

export function StorageObjectsTab({ projectId, bucket, canWrite }: Props) {
  const objects = useObjects(projectId, bucket.name);
  const actions = useObjectActions(projectId, bucket.name);
  const picker = useRef<HTMLInputElement>(null);
  const [prefix, setPrefix] = useState('');
  const [filter, setFilter] = useState('');
  const [toDelete, setToDelete] = useState<string | null>(null);
  const { folders, files } = listAt(objects.data?.objects ?? [], prefix, filter);
  const empty = folders.length + files.length === 0;

  const pick = (input: HTMLInputElement) => {
    const chosen = Array.from(input.files ?? []);
    // Emptied so choosing the same file again still counts as a change.
    input.value = '';
    if (chosen.length > 0) void actions.uploadAll(chosen, prefix);
  };
  const confirmDelete = () => {
    const key = toDelete;
    setToDelete(null);
    if (key) void actions.remove(key);
  };
  const go = (next: string) => { setPrefix(next); setFilter(''); };

  return (
    <div className="space-y-3" data-testid="storage-objects">
      {!canWrite && <Notice testId="storage-readonly">You are a Viewer on this project: you can browse and download objects. Uploading and deleting need the Developer role.</Notice>}
      <div className="flex flex-wrap items-center gap-2">
        <nav aria-label="Path" className="flex min-w-0 flex-1 flex-wrap items-center gap-1 text-[13px] text-text-tertiary">
          {crumbs(bucket.name, prefix).map((crumb, index, all) => (
            <span key={crumb.prefix} className="flex items-center gap-1">
              {index > 0 && <span aria-hidden="true">/</span>}
              {index === all.length - 1 ? <span className="text-text-primary">{crumb.label}</span> : <button type="button" className={link} onClick={() => go(crumb.prefix)}>{crumb.label}</button>}
            </span>
          ))}
        </nav>
        <label className="flex items-center rounded-lg border border-border-secondary bg-bg-input px-2.5">
          <input aria-label="Filter objects" placeholder="Filter objects" value={filter} onChange={(e) => setFilter(e.target.value)} className="min-h-[34px] bg-transparent text-[13px] outline-none" />
        </label>
        {canWrite && (
          <>
            <input ref={picker} type="file" multiple className="hidden" aria-label="Choose files to upload" tabIndex={-1} onChange={(event) => pick(event.target)} />
            <button type="button" className="pri" disabled={actions.uploading} onClick={() => picker.current?.click()}>{actions.uploading ? 'Uploading…' : 'Upload'}</button>
          </>
        )}
      </div>
      {actions.problems.map((problem) => <p key={problem.id} role="alert" className="break-words text-xs text-bad-text">{problem.text}</p>)}
      {objects.isPending && <Spinner />}
      {objects.error != null && <p role="alert" className="text-sm text-bad-text">{`The objects could not be loaded: ${serverErrorMessage(objects.error, 'no reason given')}`}</p>}
      {objects.data && empty && <p className="py-6 text-center text-sm text-text-secondary">{filter ? 'No object matches the filter.' : `No objects yet.${canWrite ? ' Choose Upload to add some.' : ''}`}</p>}
      {objects.data && !empty && (
        <div className={tableWrap}>
          <table className={tableClass} aria-label="Objects">
            <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Type</th><th className={th}>Size</th><th className={th}>Modified</th><th className={th} /></tr></thead>
            <tbody>
              {folders.map((folder) => (
                <tr key={folder.prefix}>
                  <td className={td}><button type="button" className={link} onClick={() => go(folder.prefix)}>{folder.name}</button></td>
                  <td className={`${td} text-text-tertiary`}>—</td><td className={`${td} text-text-tertiary`}>—</td><td className={`${td} text-text-tertiary`}>—</td><td className={td} />
                </tr>
              ))}
              {files.map((file) => (
                <tr key={file.key}>
                  <td className={`${td} break-all`}>{file.name}</td>
                  <td className={`${td} text-text-tertiary`}>{file.mimeType ?? 'unknown'}</td>
                  <td className={`${td} text-text-tertiary`}>{formatBytes(file.size)}</td>
                  <td className={`${td} text-text-tertiary`}>{formatWhen(file.modified)}</td>
                  <td className={`${td} whitespace-nowrap text-right`}>
                    <button type="button" className={link} aria-label={`Download ${file.name}`} onClick={() => void actions.open(file.key)}>Download</button>
                    {canWrite && <>{' '}<button type="button" className="text-bad-text hover:underline" aria-label={`Delete ${file.name}`} onClick={() => setToDelete(file.key)}>Delete</button></>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {objects.data?.nextCursor && <p className="text-xs text-text-tertiary">Showing the first 100 objects of this bucket.</p>}
      <ConfirmModal open={toDelete !== null} onClose={() => setToDelete(null)} onConfirm={confirmDelete} title="Delete object" message={`Delete ${toDelete ?? ''}? This cannot be undone.`} confirmLabel="Delete object" destructive />
    </div>
  );
}
