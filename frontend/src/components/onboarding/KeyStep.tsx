import { useState } from 'react';
import { apiErrorMessage } from '../../api/apps';
import { displayPrefix, useCreateSdkKey, type SdkKey } from '../../api/sdkKeys';
import { CopyButton } from '../services/v2/connect/CopyRow';

interface Props {
  readonly projectId: string;
  readonly existing?: SdkKey;
  readonly shown: string | null;
  readonly canWrite: boolean;
  readonly onCreated: (plaintext: string) => void;
}

// Makes the publishable key here, so its value can go straight into the code; it is shown once and never again.
export function KeyStep({ projectId, existing, shown, canWrite, onCreated }: Props) {
  const create = useCreateSdkKey(projectId);
  const [error, setError] = useState('');
  const make = async () => {
    setError('');
    try {
      onCreated((await create.mutateAsync({ name: 'web', keyType: 'publishable' })).plaintext);
    } catch (err) {
      setError(apiErrorMessage(err, 'The key could not be created'));
    }
  };
  return (
    <div className="flex flex-col gap-2">
      {shown && (
        <div className="flex items-center gap-2">
          <code data-testid="new-key" className="min-w-0 flex-1 overflow-x-auto whitespace-nowrap rounded-md border border-border-secondary bg-bg-input px-2 py-1.5">{shown}</code>
          <CopyButton value={shown} label="Copy key" />
        </div>
      )}
      {shown && <span className="text-xs text-warn-text">Copy it now. It is shown only once; the code on the right already has it.</span>}
      {!shown && existing && <span className="text-xs text-text-secondary">Key {displayPrefix(existing)}… exists. Its value is never shown again, so the code uses a placeholder.</span>}
      {!shown && !existing && canWrite && <button type="button" className="btn self-start" disabled={create.isPending} onClick={() => void make()}>Create key</button>}
      {error && <p role="alert" className="text-xs text-bad-text">{error}</p>}
    </div>
  );
}
