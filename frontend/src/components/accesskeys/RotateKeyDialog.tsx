import { useState } from 'react';
import { ConfirmModal } from '../ui/ConfirmModal';
import { GRACE_CHOICES } from '../../api/accessKeys';
import type { AccessToken } from '../../api/accessTokens';

export function RotateKeyDialog({ token, loading, onClose, onConfirm }: {
  readonly token: AccessToken | null;
  readonly loading: boolean;
  readonly onClose: () => void;
  readonly onConfirm: (graceSeconds: number) => void;
}) {
  const [grace, setGrace] = useState(0);
  const close = () => { setGrace(0); onClose(); };
  return (
    <ConfirmModal
      open={token !== null}
      onClose={close}
      onConfirm={() => { onConfirm(grace); setGrace(0); }}
      title="Rotate access key"
      message={`Rotate "${token?.name ?? ''}" (${token?.accessKeyId ?? ''})? You get a new key ID and secret with the same name, access and project${token?.policyId ? '. It keeps its policy' : ''}.`}
      confirmLabel="Rotate"
      loading={loading}
    >
      <fieldset className="space-y-2">
        <legend className="text-sm text-text-primary mb-1">What happens to the old key</legend>
        {GRACE_CHOICES.map((choice) => (
          <label key={choice.seconds} className="flex items-center gap-2 text-sm text-text-secondary">
            <input type="radio" name="rotate-grace" checked={grace === choice.seconds} onChange={() => setGrace(choice.seconds)} />
            {choice.label}
          </label>
        ))}
      </fieldset>
    </ConfirmModal>
  );
}
