import { useRef, useState } from 'react';
import { useCreateBucket } from '../../../hooks/useStorage';
import { serverErrorMessage } from '../../../utils/serverError';
import { bucketNameProblem } from '../../../pages/StoragePage';
import { Button } from '../../Button';
import { Alert } from '../../ui/v2/PageParts';

interface NewBucketFormProps {
  readonly projectId: string;
  readonly onCreated: (name: string) => void;
  readonly onCancel: () => void;
}

// Makes a bucket. The name is checked against the server's rule before anything is sent.
export function NewBucketForm({ projectId, onCreated, onCancel }: NewBucketFormProps) {
  const [name, setName] = useState('');
  const [isPublic, setIsPublic] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const create = useCreateBucket(projectId);
  // A fast double click lands twice before isPending re-renders the button.
  const inFlight = useRef(false);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (inFlight.current) return;
    const problem = bucketNameProblem(name);
    setError(problem);
    if (problem) return;
    inFlight.current = true;
    try {
      onCreated((await create.mutateAsync({ name, public: isPublic })).name);
    } catch (err) {
      setError(serverErrorMessage(err, 'The bucket was not created'));
    } finally {
      inFlight.current = false;
    }
  };

  return (
    <form onSubmit={submit} aria-label="New bucket" className="space-y-2 rounded-lg border border-border-primary bg-bg-secondary p-3">
      <label className="block text-xs text-text-secondary" htmlFor="new-bucket-name">Bucket name</label>
      <input id="new-bucket-name" value={name} onChange={(event) => setName(event.target.value)} maxLength={63} placeholder="avatars" aria-invalid={error ? true : undefined}
        className="w-full rounded-lg border border-border-primary bg-bg-primary px-3 py-2 text-sm text-text-primary" />
      <p className="text-xs text-text-tertiary">3 to 63 lowercase letters, digits and hyphens, not starting or ending with a hyphen.</p>
      <label className="flex items-center gap-2 text-sm text-text-secondary">
        <input type="checkbox" checked={isPublic} onChange={(event) => setIsPublic(event.target.checked)} />
        <span>Public: anyone can read files without signing in</span>
      </label>
      {error && <Alert>{error}</Alert>}
      <div className="flex justify-end gap-2">
        <Button type="button" size="sm" variant="ghost" onClick={onCancel}>Cancel</Button>
        <Button type="submit" size="sm" disabled={!name || create.isPending}>{create.isPending ? 'Creating...' : 'Create bucket'}</Button>
      </div>
    </form>
  );
}
