import { useRef, useState } from 'react';
import { V1Marker } from '../components/layout/V1Marker';
import { Link } from 'react-router-dom';
import { KeyRound, Loader2 } from 'lucide-react';
import { Button } from '../components/Button';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { CreateKeyForm } from '../components/accesskeys/CreateKeyForm';
import { KeyTable } from '../components/accesskeys/KeyTable';
import { NewKeyNotice } from '../components/accesskeys/NewKeyNotice';
import { RotateKeyDialog } from '../components/accesskeys/RotateKeyDialog';
import { useFeatureEnabled, useStudioV2 } from '../hooks/useDeploymentMode';
import { AccessKeysV2 } from '../components/accesskeys/v2/AccessKeysV2';
import { useInstances } from '../hooks/useProvisioning';
import { useKeyPolicies } from '../api/keyPolicies';
import { AccessTokensPage } from './AccessTokensPage';
import { useAccessTokens, useRevokeAccessToken, type AccessToken } from '../api/accessTokens';
import {
  MAX_ACTIVE_KEYS, activeKeyCount, keyErrorText, toIssuedKey, useRotateAccessKey, type IssuedKey,
} from '../api/accessKeys';

function AccessKeysView() {
  const tokens = useAccessTokens();
  const projects = useInstances();
  const keyPolicies = useKeyPolicies();
  const revokeKey = useRevokeAccessToken();
  const rotateKey = useRotateAccessKey();
  const nameRef = useRef<HTMLInputElement>(null);
  const [issued, setIssued] = useState<IssuedKey | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [revoking, setRevoking] = useState<AccessToken | null>(null);
  const [rotating, setRotating] = useState<AccessToken | null>(null);

  const projectName = (id: string) => projects.data?.find((p) => p.projectId === id)?.projectName || id;

  const policyName = (id: string) => keyPolicies.options.find((option) => option.id === id)?.name;

  const closeNotice = () => {
    setIssued(null);
    nameRef.current?.focus();
  };

  const confirmRevoke = async () => {
    if (!revoking) return;
    setError(null);
    try {
      await revokeKey.mutateAsync(revoking.id);
    } catch (err) {
      setError(keyErrorText(err, 'Could not revoke the key'));
    } finally {
      setRevoking(null);
    }
  };

  const confirmRotate = async (graceSeconds: number) => {
    if (!rotating) return;
    setError(null);
    try {
      const created = await rotateKey.mutateAsync({ id: rotating.id, graceSeconds });
      const fresh = toIssuedKey(created);
      rotateKey.reset();
      setIssued(fresh);
    } catch (err) {
      setError(keyErrorText(err, 'Could not rotate the key'));
    } finally {
      setRotating(null);
    }
  };

  return (
    <div className="space-y-6 max-w-5xl min-w-0">
      <div>
        <p className="text-xs uppercase tracking-wide text-text-tertiary">Account settings</p>
        <h1 className="flex items-center gap-2 text-xl font-semibold text-text-primary"><KeyRound className="w-5 h-5" /> Access keys</h1>
        <p className="text-sm text-text-secondary mt-1">
          Access keys let scripts and CI call the Excalibase API as you. A key never does more than your own account, and
          every key expires. You can hold {MAX_ACTIVE_KEYS} active keys at a time. A password reset revokes every key.
        </p>
        <Link to="/account/security" className="mt-2 inline-block text-sm text-purple-400 hover:underline">Account security: two-step sign-in</Link>
      </div>

      <div aria-live="polite">
        {error && <div role="alert" className="px-4 py-3 rounded-lg bg-red-500/10 border border-red-500/30 text-red-400 text-sm">{error}</div>}
      </div>
      {issued && <NewKeyNotice key={issued.keyId} issued={issued} onDone={closeNotice} />}

      <CreateKeyForm nameRef={nameRef} onCreated={setIssued} onError={setError} />

      {tokens.isLoading && <Loader2 className="w-5 h-5 animate-spin text-text-secondary" aria-label="Loading keys" />}
      {tokens.isError && (
        <div role="alert" className="flex flex-wrap items-center gap-3 text-sm text-red-400">
          <span>{keyErrorText(tokens.error, 'Could not load your keys')}</span>
          <Button type="button" variant="secondary" onClick={() => { void tokens.refetch(); }}>Try again</Button>
        </div>
      )}
      {tokens.data && (
        <p className="text-sm text-text-secondary">You hold {activeKeyCount(tokens.data)} of {MAX_ACTIVE_KEYS} active access keys.</p>
      )}
      {tokens.data?.length === 0 && <p className="text-sm text-text-secondary">No access keys yet.</p>}
      {!!tokens.data?.length && <KeyTable tokens={tokens.data} projectName={projectName} policyName={policyName} onRotate={setRotating} onRevoke={setRevoking} />}

      <RotateKeyDialog token={rotating} loading={rotateKey.isPending} onClose={() => setRotating(null)}
        onConfirm={(grace) => { void confirmRotate(grace); }} />
      <ConfirmModal
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        onConfirm={() => { void confirmRevoke(); }}
        title="Revoke access key"
        message={`Revoke "${revoking?.name ?? ''}" (${revoking?.accessKeyId ?? revoking?.tokenPrefix ?? ''})? Anything using it stops working immediately. This cannot be undone.`}
        confirmLabel="Revoke"
        destructive
        loading={revokeKey.isPending}
      />
    </div>
  );
}

// Access keys while the server reports the feature; until then, and when it is off, the page as before.
export function AccessKeysPage() {
  const { enabled, isLoading } = useFeatureEnabled('accesskeys');
  const studioV2 = useStudioV2().enabled;
  if (isLoading) return <Loader2 className="w-5 h-5 animate-spin text-text-secondary" aria-label="Loading" />;
  if (!enabled) return <AccessTokensPage />;
  return studioV2 ? <AccessKeysV2 /> : <V1Marker name="AccessKeysView"><AccessKeysView /></V1Marker>;
}
