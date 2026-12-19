import { useState } from 'react';
import { Link } from 'react-router-dom';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { SkeletonTable } from '../../ui/Skeleton';
import { Alert, PageHeader } from '../../ui/v2/PageParts';
import { ErrorState } from '../../ui/v2/ErrorState';
import { DialogFrame } from '../../services/v2/add/DialogFrame';
import { RotateKeyDialog } from '../RotateKeyDialog';
import { ExpireKeyDialog } from '../ExpireKeyDialog';
import { useInstances } from '../../../hooks/useProvisioning';
import { useKeyPolicies } from '../../../api/keyPolicies';
import { useAccessTokens, useRevokeAccessToken, type AccessToken } from '../../../api/accessTokens';
import { MAX_ACTIVE_KEYS, activeKeyCount, keyErrorText, keyStatus, toIssuedKey, useExpireAccessKey, useRotateAccessKey, type IssuedKey } from '../../../api/accessKeys';
import { formatInstant } from '../../../utils/instant';
import { toast } from '../../../utils/toast';
import { useAuthStore } from '../../../stores/auth-store';
import { CreateKeyForm } from './CreateKeyForm';
import { KeySecretPanel } from './KeySecretPanel';
import { KeyTableV2 } from './KeyTableV2';
import { PAGE_CONTAINER_CLASS } from '../../ui/v2/pageStyles';

type Dialog = { readonly kind: 'form' } | { readonly kind: 'secret'; readonly issued: IssuedKey; readonly policy?: string } | null;

function Cleanup({ expired }: { readonly expired: readonly AccessToken[] }) {
  if (expired.length === 0) return null;
  return (
    <section aria-label="Cleanup" className="flex flex-col gap-1 rounded-[10px] border border-border-primary bg-surface-card px-4 py-3 text-[13px]">
      <div className="font-semibold">{expired.length} expired {expired.length === 1 ? 'key' : 'keys'} can be deleted</div>
      <ul className="text-text-secondary">
        {expired.map((key) => (
          <li key={key.id}>
            Key <b className="text-text-primary">{key.accessKeyId ?? key.tokenPrefix}</b> of <b className="text-text-primary">{key.name}</b> expired on {formatInstant(key.expiresAt, 'date')} and no longer works.
          </li>
        ))}
      </ul>
    </section>
  );
}

// Access keys of the board: a table of the person's keys, a dialog to create one, and the one-time secret screen.
export function AccessKeysV2() {
  const tokens = useAccessTokens();
  const projects = useInstances();
  const keyPolicies = useKeyPolicies();
  const revokeKey = useRevokeAccessToken();
  const rotateKey = useRotateAccessKey();
  const expireKey = useExpireAccessKey();
  const owner = useAuthStore((s) => s.user?.username) ?? 'you';
  const [dialog, setDialog] = useState<Dialog>(null);
  const [creating, setCreating] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [revoking, setRevoking] = useState<AccessToken | null>(null);
  const [rotating, setRotating] = useState<AccessToken | null>(null);
  const [expiring, setExpiring] = useState<AccessToken | null>(null);

  const projectName = (id: string) => projects.data?.find((p) => p.projectId === id)?.projectName || id;
  const policyName = (id: string) => keyPolicies.options.find((option) => option.id === id)?.name;

  const confirmRevoke = async () => {
    if (!revoking) return;
    setError(null);
    try {
      await revokeKey.mutateAsync(revoking.id);
      toast.success('Access key deleted');
    } catch (err) {
      setError(keyErrorText(err, 'Could not delete the key'));
    } finally {
      setRevoking(null);
    }
  };

  const confirmRotate = async (graceSeconds: number) => {
    if (!rotating) return;
    const source = rotating;
    setError(null);
    try {
      const fresh = toIssuedKey(await rotateKey.mutateAsync({ id: source.id, graceSeconds }));
      rotateKey.reset();
      setDialog({ kind: 'secret', issued: fresh, policy: source.policyId ? policyName(source.policyId) : undefined });
    } catch (err) {
      setError(keyErrorText(err, 'Could not rotate the key'));
    } finally {
      setRotating(null);
    }
  };

  const confirmExpire = async (expiresInSeconds: number) => {
    if (!expiring) return;
    setError(null);
    try {
      const result = await expireKey.mutateAsync({ id: expiring.id, expiresInSeconds });
      if (result.changed) toast.success(expiresInSeconds <= 1 ? 'Access key expired' : 'Access key expiry set');
      else setError('The key already ends sooner than that, so nothing was changed.');
    } catch (err) {
      setError(keyErrorText(err, 'Could not expire the key'));
    } finally {
      setExpiring(null);
    }
  };

  const list = tokens.data ?? [];
  const expired = list.filter((t) => keyStatus(t.expiresAt) === 'expired');
  const create = <button type="button" className="pri" onClick={() => setDialog({ kind: 'form' })}>Create access key</button>;

  return (
    <div className={PAGE_CONTAINER_CLASS} data-testid="access-keys-page">
      <PageHeader
        title="Access keys"
        description="For scripts, CI and AI coding tools that call the platform"
        actions={create}
      />
      <p className="text-[13px] text-text-secondary">
        A key never does more than your own account, and every key expires. You can hold {MAX_ACTIVE_KEYS} active keys at a time. A password reset revokes every key.{' '}
        <Link to="/account" className="text-purple-400 hover:text-purple-300">Account security: two-step sign-in</Link>
      </p>
      {error && <Alert>{error}</Alert>}
      {tokens.isLoading && <SkeletonTable rows={4} cols={6} />}
      {tokens.isError && <ErrorState title="Could not load your access keys" onRetry={() => { void tokens.refetch(); }}>{keyErrorText(tokens.error, 'Your keys are safe; try again in a moment.')}</ErrorState>}
      {tokens.data && <p className="text-[13px] text-text-secondary">You hold {activeKeyCount(list)} of {MAX_ACTIVE_KEYS} active access keys.</p>}
      {tokens.data?.length === 0 && (
        <div className="flex flex-col items-start gap-2 rounded-[10px] border border-border-primary bg-surface-card p-6 text-[13px]">
          <p className="text-base font-semibold">No access keys yet</p>
          <p className="text-text-secondary">Create a key to call the platform from a script, CI or a coding tool.</p>
        </div>
      )}
      {list.length > 0 && <KeyTableV2 tokens={list} projectName={projectName} policyName={policyName} onRotate={setRotating} onExpire={setExpiring} onDelete={setRevoking} />}
      {list.length > 0 && (
        <p className="text-xs text-text-secondary">
          Rotate creates a second key with the same name, access and project; delete the old one once your tools use the new one. Expire ends a key early, now or at a sooner time; it never extends one. Last used shows when the key last called the platform.
        </p>
      )}
      <Cleanup expired={expired} />

      {dialog && (
        <DialogFrame titleId="key-title" title={dialog.kind === 'secret' ? 'Access key created' : 'Create access key'} locked={dialog.kind === 'secret'} busy={creating} onClose={() => setDialog(null)}>
          {dialog.kind === 'form'
            ? <CreateKeyForm owner={owner} onCancel={() => setDialog(null)} onBusy={setCreating} onCreated={(issued, policy) => setDialog({ kind: 'secret', issued, policy })} />
            : <KeySecretPanel issued={dialog.issued} policy={dialog.policy} onDone={() => setDialog(null)} />}
        </DialogFrame>
      )}
      <RotateKeyDialog token={rotating} loading={rotateKey.isPending} onClose={() => setRotating(null)} onConfirm={(grace) => { void confirmRotate(grace); }} />
      <ExpireKeyDialog token={expiring} loading={expireKey.isPending} onClose={() => setExpiring(null)} onConfirm={(seconds) => { void confirmExpire(seconds); }} />
      <ConfirmModal
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        onConfirm={() => { void confirmRevoke(); }}
        title="Delete access key"
        message={`Delete "${revoking?.name ?? ''}" (${revoking?.accessKeyId ?? revoking?.tokenPrefix ?? ''})? Anything using it stops working immediately. This cannot be undone.`}
        confirmLabel="Delete"
        destructive
        loading={revokeKey.isPending}
      />
    </div>
  );
}
