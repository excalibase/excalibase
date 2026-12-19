import { useState } from 'react';
import { ConfirmModal } from '../ui/ConfirmModal';
import { EXPIRY_CHOICES } from '../../api/accessKeys';
import type { AccessToken } from '../../api/accessTokens';

const NOW_SECONDS = EXPIRY_CHOICES[0].seconds;

// A choice later than the key's own end would change nothing: the server never extends a key.
function endsBefore(token: AccessToken | null, seconds: number): boolean {
  if (!token?.expiresAt) return true;
  return Date.now() + seconds * 1000 < Date.parse(token.expiresAt);
}

export function ExpireKeyDialog({ token, loading, onClose, onConfirm }: {
  readonly token: AccessToken | null;
  readonly loading: boolean;
  readonly onClose: () => void;
  readonly onConfirm: (expiresInSeconds: number) => void;
}) {
  const [seconds, setSeconds] = useState(NOW_SECONDS);
  const close = () => { setSeconds(NOW_SECONDS); onClose(); };
  return (
    <ConfirmModal
      open={token !== null}
      onClose={close}
      onConfirm={() => { onConfirm(seconds); setSeconds(NOW_SECONDS); }}
      title="Expire access key"
      message={`End "${token?.name ?? ''}" (${token?.accessKeyId ?? ''}) early? After that moment anything using it stops working. A key's end can only be moved sooner, never later.`}
      confirmLabel={seconds === NOW_SECONDS ? 'Expire now' : 'Set expiry'}
      destructive
      loading={loading}
    >
      <fieldset className="space-y-2">
        <legend className="text-sm text-text-primary mb-1">When it stops working</legend>
        {EXPIRY_CHOICES.map((choice) => (
          <label key={choice.seconds} className="flex items-center gap-2 text-sm text-text-secondary">
            <input type="radio" name="expire-when" checked={seconds === choice.seconds} disabled={!endsBefore(token, choice.seconds)} onChange={() => setSeconds(choice.seconds)} />
            {choice.label}
          </label>
        ))}
      </fieldset>
    </ConfirmModal>
  );
}
