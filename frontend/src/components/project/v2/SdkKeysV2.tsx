import { useState } from 'react';
import { ConnectSnippets } from '../../ConnectSnippets';
import { FirstApiCallGuide } from '../../api/FirstApiCallGuide';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { ErrorState } from '../../ui/v2/ErrorState';
import { Alert } from '../../ui/v2/PageParts';
import { tableClass, tableWrap, headRow, th, td } from '../../services/v2/sections';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { useHoldSecret } from '../../../hooks/useHoldSecret';
import { displayPrefix, useCreateSdkKey, useRevokeSdkKey, useSdkKeys, type CreatedSdkKey, type SdkKey, type SdkKeyType } from '../../../api/sdkKeys';
import { serverErrorMessage } from '../../../utils/serverError';
import { formatInstant } from '../../../utils/instant';
import { EmptyNote, LoadingRows, PageSection, ProjectPage } from './ProjectPage';
import { SdkKeySecret } from './SdkKeySecret';

// The keys of the project's API: a publishable key for the front end, a secret key for a server.
export function SdkKeysV2() {
  const projectId = useRouteProjectId();
  const keys = useSdkKeys(projectId);
  const createKey = useCreateSdkKey(projectId);
  const revokeKey = useRevokeSdkKey(projectId);
  const [name, setName] = useState('');
  const [keyType, setKeyType] = useState<SdkKeyType>('publishable');
  const [created, setCreated] = useState<CreatedSdkKey | null>(null);
  const [revoking, setRevoking] = useState<SdkKey | null>(null);
  const [error, setError] = useState<string | null>(null);
  // The key is held from the click until it is saved: while the request is out and while it is on screen.
  useHoldSecret('sdk-key-secret', created !== null || createKey.isPending);

  const generate = async (event: React.FormEvent) => {
    event.preventDefault();
    setError(null);
    try {
      setCreated(await createKey.mutateAsync({ name: name.trim(), keyType }));
      createKey.reset();
      setName('');
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not generate the key'));
    }
  };

  const confirmRevoke = async () => {
    if (!revoking) return;
    setError(null);
    try {
      await revokeKey.mutateAsync(revoking.id);
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not revoke the key'));
    } finally {
      setRevoking(null);
    }
  };

  return (
    <ProjectPage testId="sdk-keys-page" title="API keys"
      description="The SDK exchanges a key for a session. A publishable key belongs in your app's front end; a secret key acts as the service role and stays on your server.">
      <FirstApiCallGuide projectId={projectId} />
      {error && <Alert>{error}</Alert>}
      {created && <SdkKeySecret created={created} onDone={() => setCreated(null)} />}
      <PageSection id="sdk-key-new" title="Generate a key">
        <form onSubmit={generate} className="flex flex-wrap items-end gap-3 text-[13px]">
          <div className="flex flex-col gap-1.5">
            <label htmlFor="sdk-key-name">Key name</label>
            <input id="sdk-key-name" className="inp" value={name} maxLength={100} placeholder="web app" onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="flex flex-col gap-1.5">
            <label htmlFor="sdk-key-type">Key type</label>
            <select id="sdk-key-type" className="inp" value={keyType} onChange={(e) => setKeyType(e.target.value as SdkKeyType)}>
              <option value="publishable">Publishable (front end)</option>
              <option value="secret">Secret (server only)</option>
            </select>
          </div>
          <button type="submit" className="pri" disabled={createKey.isPending}>Generate key</button>
        </form>
      </PageSection>
      <KeyList keys={keys} onRevoke={setRevoking} />
      <PageSection id="sdk-keys-usage-title" title="Use a key from code">
        <div data-testid="sdk-keys-usage"><ConnectSnippets projectId={projectId} /></div>
      </PageSection>
      <ConfirmModal open={revoking !== null} onClose={() => setRevoking(null)} onConfirm={confirmRevoke} destructive
        title="Revoke key" message={`Revoke "${revoking?.name || (revoking ? displayPrefix(revoking) : '')}"? Apps using it stop working immediately.`}
        confirmLabel="Revoke key" loading={revokeKey.isPending} />
    </ProjectPage>
  );
}

function KeyList({ keys, onRevoke }: { readonly keys: ReturnType<typeof useSdkKeys>; readonly onRevoke: (key: SdkKey) => void }) {
  if (keys.isLoading) return <LoadingRows label="Loading keys" />;
  if (keys.isError) return <ErrorState title="The keys could not be loaded" onRetry={() => { void keys.refetch(); }}>{serverErrorMessage(keys.error, 'Your keys are safe; try again in a moment.')}</ErrorState>;
  if (!keys.data?.length) return <EmptyNote>No keys yet.</EmptyNote>;
  return (
    <div className={tableWrap}>
      <table className={tableClass}>
        <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Type</th><th className={th}>Key</th><th className={th}>Created</th><th className={th}><span className="sr-only">Actions</span></th></tr></thead>
        <tbody>
          {keys.data.map((key) => (
            <tr key={key.id} data-testid={`sdk-key-${key.id}`}>
              <td className={td}>{key.name || '—'}</td>
              <td className={td}>{key.keyType}</td>
              <td className={td}><code className="text-xs">{displayPrefix(key)}…</code></td>
              <td className={td}>{formatInstant(key.createdAt)}</td>
              <td className={`${td} text-right`}><button type="button" className="dng" onClick={() => onRevoke(key)}>Revoke</button></td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
