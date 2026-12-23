import { useState } from 'react';
import { permissionsText, useRevokeS3Key, useS3Keys, type CreatedS3Key, type S3Key } from '../../../../api/s3Keys';
import type { Bucket } from '../../../../hooks/useStorage';
import { useFeatureEnabled } from '../../../../hooks/useDeploymentMode';
import { serverErrorMessage } from '../../../../utils/serverError';
import { BucketAccessPanel } from '../../../storage/BucketAccessPanel';
import { CreateKeyForm, NewKeyNotice } from '../../../storage/S3AccessPanel';
import { CopyRow } from '../connect/CopyRow';
import { ConfirmModal } from '../../../ui/ConfirmModal';
import { Spinner } from '../../../containers/ContainerBits';
import { Section, headRow, tableClass, tableWrap, td, th } from '../sections';
import { RoleGate } from '../../../shared/RoleGate';

interface Props {
  readonly projectId: string;
  readonly bucket: Bucket;
  readonly canWrite: boolean;
  // The key made here, kept by the panel so its secret outlives a tab change and holds the panel open.
  readonly created: CreatedS3Key | null;
  readonly onCreated: (key: CreatedS3Key | null) => void;
}

const reaches = (key: S3Key, bucket: string) => key.buckets.length === 0 || key.buckets.includes(bucket);
const accessText = (key: S3Key) => {
  const text = permissionsText(key);
  return text === 'read, write' ? 'Read and write' : text.charAt(0).toUpperCase() + text.slice(1);
};

const others = (key: readonly string[], bucket: string) => key.filter((name) => name !== bucket);

function KeyReach({ keyBuckets, bucket }: { readonly keyBuckets: readonly string[]; readonly bucket: string }) {
  if (keyBuckets.length === 0) return <span className="block text-xs text-text-tertiary">All buckets</span>;
  const rest = others(keyBuckets, bucket);
  return rest.length > 0 ? <span className="block text-xs text-warn-text">Also reaches: {rest.join(', ')}</span> : null;
}

// What revoking a key takes away: it is one key, so it goes for every bucket it reaches.
export function revokeMessage(key: S3Key): string {
  const reach = key.buckets.length === 0 ? 'every bucket of this project' : key.buckets.join(', ');
  const all = key.buckets.length === 1 ? '' : ' Revoking it removes access to every one of them, not only this bucket.';
  return `Revoke "${key.name}"? It reaches ${reach}.${all} Every S3 client using it is refused from its next request.`;
}

function KeysTable({ keys, bucket, canWrite, onRevoke }: { readonly keys: readonly S3Key[]; readonly bucket: string; readonly canWrite: boolean; readonly onRevoke: (key: S3Key) => void }) {
  if (keys.length === 0) return <p className="text-sm text-text-secondary">No key reaches this bucket yet.</p>;
  return (
    <div className={tableWrap}>
      <table className={tableClass} aria-label="Keys for this bucket">
        <thead><tr className={headRow}><th className={th}>Key ID</th><th className={th}>Name</th><th className={th}>Access</th><th className={th} /></tr></thead>
        <tbody>
          {keys.map((key) => (
            <tr key={key.id}>
              <td className={td}><code>{key.accessKeyId}</code></td>
              <td className={td}>{key.name}<KeyReach keyBuckets={key.buckets} bucket={bucket} /></td>
              <td className={`${td} text-text-tertiary`}>{accessText(key)}</td>
              <td className={`${td} text-right`}>
                {canWrite && <button type="button" className="text-bad-text hover:underline" aria-label={`Revoke ${key.name}`} onClick={() => onRevoke(key)}>Revoke</button>}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <span className="sr-only">{bucket}</span>
    </div>
  );
}

// The S3 keys of one bucket: their endpoint, the keys that reach it and the form for a new one.
function S3KeysSection({ projectId, bucket, canWrite, created, onCreated }: Props) {
  const keys = useS3Keys(projectId);
  const revoke = useRevokeS3Key(projectId);
  const [revoking, setRevoking] = useState<S3Key | null>(null);
  const [error, setError] = useState<string | null>(null);
  const confirmRevoke = async () => {
    const key = revoking;
    setRevoking(null);
    if (!key) return;
    setError(null);
    try {
      await revoke.mutateAsync(key.id);
    } catch (err) {
      setError(serverErrorMessage(err, 'The key was not revoked'));
    }
  };
  const mine = (keys.data?.keys ?? []).filter((key) => reaches(key, bucket.name));
  return (
    <>
      <Section id="storage-s3" title="Access">
        <CopyRow label="S3 endpoint" value={keys.data ? `${keys.data.endpoint}/${bucket.name}` : ''} />
        <p className="text-xs text-text-tertiary">These access keys can reach this bucket. Path-style addressing, region {keys.data?.region ?? 'auto'}.</p>
        {keys.isLoading && <Spinner />}
        {keys.error != null && <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(keys.error, 'The keys could not be loaded')}</p>}
        {error && <p role="alert" className="text-xs text-bad-text">{error}</p>}
        {keys.data && <RoleGate projectId={projectId} need="admin" what="managing S3 keys" quiet className="block">
          <KeysTable keys={mine} bucket={bucket.name} canWrite={canWrite} onRevoke={setRevoking} />
        </RoleGate>}
        {created && <NewKeyNotice created={created} onDone={() => onCreated(null)} />}
        {canWrite && !created && <RoleGate projectId={projectId} need="admin" what="managing S3 keys" className="block">
          <CreateKeyForm projectId={projectId} buckets={[bucket]} lockedBucket={bucket.name} onCreated={onCreated} onError={setError} />
        </RoleGate>}
        <p className="text-xs text-text-tertiary">A new key is limited to this bucket. Its secret is shown once, when you create it.</p>
      </Section>
      <ConfirmModal
        open={revoking !== null} onClose={() => setRevoking(null)} onConfirm={confirmRevoke} title="Revoke key" confirmLabel="Revoke key" destructive
        message={revoking ? revokeMessage(revoking) : ''}
      />
    </>
  );
}

// The keys section is there only where the server offers S3 (EXC-1075); who the app's users are is not an S3 matter.
export function StorageAccessTab(props: Props) {
  const s3 = useFeatureEnabled('s3').enabled;
  const { projectId, bucket, canWrite } = props;
  return (
    <div className="space-y-4" data-testid="storage-access">
      {s3 && <S3KeysSection {...props} />}
      {canWrite && (
        <Section id="storage-app-access" title="App user access">
          <BucketAccessPanel key={bucket.name} projectId={projectId} bucket={bucket.name} access={bucket.access ?? {}} />
        </Section>
      )}
    </div>
  );
}
