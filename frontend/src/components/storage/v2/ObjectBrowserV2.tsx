import { useRef, useState } from 'react';
import { Download, Globe, Loader2, Lock, Trash2, Upload, Users } from 'lucide-react';
import { useDeleteBucket, useDeleteObject, useDownloadURL, useObjects, useUploadFile, type Bucket } from '../../../hooks/useStorage';
import { useFeatureEnabled } from '../../../hooks/useDeploymentMode';
import { serverErrorMessage } from '../../../utils/serverError';
import { formatInstant } from '../../../utils/instant';
import { Button } from '../../Button';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { Alert } from '../../ui/v2/PageParts';
import { BucketAccessPanel } from '../BucketAccessPanel';

const KB = 1024;
// How many files go up at once.
const UPLOAD_LANES = 3;

interface Problem {
  readonly id: number;
  readonly text: string;
}

export function formatBytes(bytes: number): string {
  if (bytes < KB) return `${bytes} B`;
  if (bytes < KB * KB) return `${(bytes / KB).toFixed(1)} KB`;
  if (bytes < KB ** 3) return `${(bytes / KB ** 2).toFixed(1)} MB`;
  return `${(bytes / KB ** 3).toFixed(2)} GB`;
}

interface ObjectBrowserProps {
  readonly projectId: string;
  readonly bucket: Bucket;
  readonly canWrite: boolean;
  readonly onBucketDeleted: () => void;
}

// One bucket: its files, and for a developer upload, delete and access rules.
export function ObjectBrowserV2({ projectId, bucket, canWrite, onBucketDeleted }: ObjectBrowserProps) {
  const objects = useObjects(projectId, bucket.name);
  const upload = useUploadFile(projectId, bucket.name);
  const removeObject = useDeleteObject(projectId, bucket.name);
  const download = useDownloadURL(projectId, bucket.name);
  const removeBucket = useDeleteBucket(projectId);
  const { enabled: appAccess } = useFeatureEnabled('appstorage');
  const picker = useRef<HTMLInputElement>(null);
  const [problems, setProblems] = useState<Problem[]>([]);
  const nextProblem = useRef(0);
  const [fileToDelete, setFileToDelete] = useState<string | null>(null);
  const [deletingBucket, setDeletingBucket] = useState(false);
  const [showAccess, setShowAccess] = useState(false);

  const fail = (what: string, err: unknown) => {
    nextProblem.current += 1;
    const problem = { id: nextProblem.current, text: `${what}: ${serverErrorMessage(err, 'no reason given')}` };
    setProblems((previous) => [...previous, problem]);
  };

  const uploadAll = async (files: File[]) => {
    setProblems([]);
    const queue = [...files];
    // Each lane takes the next waiting file when its own upload ends.
    const lane = async (): Promise<void> => {
      const file = queue.shift();
      if (!file) return;
      try {
        await upload.mutateAsync({ file, key: file.name });
      } catch (err) {
        fail(`Upload of ${file.name} failed`, err);
      }
      return lane();
    };
    await Promise.all(Array.from({ length: Math.min(UPLOAD_LANES, files.length) }, lane));
  };

  const pick = (input: HTMLInputElement) => {
    const files = Array.from(input.files ?? []);
    // Emptied so choosing the same file again still counts as a change.
    input.value = '';
    if (files.length > 0) void uploadAll(files);
  };

  const open = async (key: string) => {
    setProblems([]);
    try {
      globalThis.open((await download.mutateAsync(key)).url, '_blank', 'noopener');
    } catch (err) {
      fail(`Download of ${key} failed`, err);
    }
  };

  const deleteFile = async () => {
    const key = fileToDelete;
    setFileToDelete(null);
    if (!key) return;
    setProblems([]);
    try {
      await removeObject.mutateAsync(key);
    } catch (err) {
      fail(`Delete of ${key} failed`, err);
    }
  };

  const deleteBucket = async () => {
    setDeletingBucket(false);
    setProblems([]);
    try {
      await removeBucket.mutateAsync(bucket.name);
      onBucketDeleted();
    } catch (err) {
      fail(`Delete of bucket ${bucket.name} failed`, err);
    }
  };

  return (
    <section aria-label={`Files in ${bucket.name}`} className="min-w-0 flex-1 space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <h2 className="flex items-center gap-2 text-base font-semibold text-text-primary">
            {bucket.public ? <Globe className="h-4 w-4" aria-hidden="true" /> : <Lock className="h-4 w-4" aria-hidden="true" />}
            {bucket.name}
          </h2>
          <p className="text-xs text-text-tertiary">{bucket.public ? 'Public: anyone can read these files.' : 'Private: files are reached with signed links.'}</p>
        </div>
        {canWrite && (
          <div className="flex flex-wrap gap-2">
            <input ref={picker} type="file" multiple className="hidden" aria-label="Choose files to upload" tabIndex={-1} onChange={(event) => pick(event.target)} />
            {appAccess && <Button type="button" size="sm" variant="ghost" onClick={() => setShowAccess((shown) => !shown)}><Users className="mr-1 inline h-3.5 w-3.5" aria-hidden="true" />App access</Button>}
            <Button type="button" size="sm" disabled={upload.isPending} onClick={() => picker.current?.click()}><Upload className="mr-1 inline h-3.5 w-3.5" aria-hidden="true" />{upload.isPending ? 'Uploading...' : 'Upload'}</Button>
            <Button type="button" size="sm" variant="danger" disabled={removeBucket.isPending} onClick={() => setDeletingBucket(true)}>Delete bucket</Button>
          </div>
        )}
      </div>
      {problems.map((problem) => <Alert key={problem.id}>{problem.text}</Alert>)}
      {appAccess && canWrite && showAccess && <BucketAccessPanel key={bucket.name} projectId={projectId} bucket={bucket.name} access={bucket.access ?? {}} />}
      {objects.isPending && <Loader2 className="mx-auto h-5 w-5 animate-spin text-purple-400" aria-label="Loading files" />}
      {objects.error && <Alert>{`The files could not be loaded: ${serverErrorMessage(objects.error, 'no reason given')}`}</Alert>}
      {objects.data?.objects.length === 0 && <p className="py-10 text-center text-sm text-text-tertiary">{canWrite ? 'No files yet. Choose Upload to add some.' : 'No files yet.'}</p>}
      {!!objects.data?.objects.length && (
        <div className="overflow-x-auto rounded-lg border border-border-primary">
          <table className="w-full text-sm">
            <caption className="sr-only">{`Files in ${bucket.name}`}</caption>
            <thead className="bg-surface-card text-xs text-text-secondary">
              <tr>
                <th scope="col" className="px-3 py-2 text-left font-medium">Name</th>
                <th scope="col" className="px-3 py-2 text-right font-medium">Size</th>
                <th scope="col" className="px-3 py-2 text-left font-medium">Type</th>
                <th scope="col" className="px-3 py-2 text-left font-medium">Uploaded</th>
                <th scope="col" className="px-3 py-2"><span className="sr-only">Actions</span></th>
              </tr>
            </thead>
            <tbody>
              {objects.data.objects.map((file) => (
                <tr key={file.id} className="border-t border-border-primary">
                  <td className="px-3 py-2 font-mono text-xs">{file.key}</td>
                  <td className="px-3 py-2 text-right text-text-secondary">{formatBytes(file.size)}</td>
                  <td className="px-3 py-2 text-text-secondary">{file.mimeType ?? 'unknown'}</td>
                  <td className="px-3 py-2 text-text-secondary">{formatInstant(file.createdAt)}</td>
                  <td className="whitespace-nowrap px-3 py-2 text-right">
                    <button type="button" aria-label={`Download ${file.key}`} onClick={() => open(file.key)} className="rounded p-1 text-text-tertiary hover:text-text-primary"><Download className="h-4 w-4" aria-hidden="true" /></button>
                    {canWrite && <button type="button" aria-label={`Delete ${file.key}`} onClick={() => setFileToDelete(file.key)} className="rounded p-1 text-text-tertiary hover:text-red-400"><Trash2 className="h-4 w-4" aria-hidden="true" /></button>}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <ConfirmModal open={fileToDelete !== null} onClose={() => setFileToDelete(null)} onConfirm={deleteFile} title="Delete file" message={`Delete ${fileToDelete}? This cannot be undone.`} confirmLabel="Delete file" destructive />
      <ConfirmModal open={deletingBucket} onClose={() => setDeletingBucket(false)} onConfirm={deleteBucket} title="Delete bucket" message={`Delete bucket "${bucket.name}" and all its files? This cannot be undone.`} confirmText={bucket.name} confirmLabel="Delete bucket" destructive />
    </section>
  );
}
