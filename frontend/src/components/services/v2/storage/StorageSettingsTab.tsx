import { useState } from 'react';
import { useDeleteBucket, type Bucket } from '../../../../hooks/useStorage';
import { serverErrorMessage } from '../../../../utils/serverError';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { Notice, Section } from '../sections';

interface Props {
  readonly projectId: string;
  readonly bucket: Bucket;
  readonly canWrite: boolean;
  readonly onDeleted: () => void;
}

export function StorageSettingsTab({ projectId, bucket, canWrite, onDeleted }: Props) {
  const remove = useDeleteBucket(projectId);
  const [asking, setAsking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const confirm = async () => {
    setAsking(false);
    setError(null);
    try {
      await remove.mutateAsync(bucket.name);
      onDeleted();
    } catch (err) {
      setError(serverErrorMessage(err, 'The bucket was not deleted'));
    }
  };
  return (
    <div className="space-y-4" data-testid="storage-settings">
      {!canWrite && <Notice testId="storage-readonly">You are a Viewer on this project: you can read the settings. Changing buckets needs the Developer role.</Notice>}
      <Section id="storage-visibility" title="Who can read objects">
        <fieldset className="space-y-2">
          <legend className="sr-only">Who can read objects</legend>
          <label className="flex items-start gap-2 text-sm text-text-primary">
            <input type="radio" name="visibility" checked={!bucket.public} readOnly disabled={bucket.public} />
            <span><b>Private</b> <span className="text-text-tertiary">(default)</span><br /><span className="text-text-tertiary">Only signed-in requests with a key can read.</span></span>
          </label>
          <label className="flex items-start gap-2 text-sm text-text-primary">
            <input type="radio" name="visibility" checked={bucket.public} readOnly disabled={!bucket.public} />
            <span><b>Public</b><br /><span className="text-text-tertiary">Anyone with the address can read every object in this bucket. Writing still needs a key.</span></span>
          </label>
        </fieldset>
        <p className="text-xs text-text-tertiary">The visibility cannot be changed after the bucket is made. To change it, make a new bucket and move the files.</p>
      </Section>
      {canWrite && (
        <Section id="storage-delete" title="Delete this bucket">
          <p className="text-sm text-text-secondary">Removes the bucket and all its objects. This cannot be undone.</p>
          {error && <p role="alert" className="break-words text-xs text-bad-text">{error}</p>}
          <button type="button" className="dng" disabled={remove.isPending} onClick={() => setAsking(true)}>Delete bucket</button>
        </Section>
      )}
      <ConfirmModal
        open={asking} onClose={() => setAsking(false)} onConfirm={confirm} title="Delete bucket" confirmText={bucket.name} confirmLabel="Delete bucket" destructive
        message={`Delete bucket "${bucket.name}" and all its objects? This cannot be undone.`}
      />
    </div>
  );
}
