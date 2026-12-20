import type { SshKey } from '../../api/sshKeys';
import { formatInstant } from '../../utils/instant';

const expired = (key: SshKey): boolean => Boolean(key.expiresAt) && Date.parse(key.expiresAt as string) <= Date.now();

function expiryText(key: SshKey): string {
  if (!key.expiresAt) return 'Never expires';
  return `${expired(key) ? 'Expired on' : 'Expires'} ${formatInstant(key.expiresAt, 'date')}`;
}

function usedText(key: SshKey): string {
  if (!key.lastUsedAt) return 'Never used';
  return `Last used ${formatInstant(key.lastUsedAt, 'datetime')}${key.lastUsedIp ? ` from ${key.lastUsedIp}` : ''}`;
}

export function SshKeyList({ keys, onRemove }: { readonly keys: readonly SshKey[]; readonly onRemove: (key: SshKey) => void }) {
  return (
    <ul className="flex flex-col gap-2">
      {keys.map((key) => (
        <li key={key.id} className="flex flex-wrap items-start gap-2 rounded-[10px] border border-border-primary bg-surface-card p-3.5 text-[13px]">
          <div className="min-w-0 flex-1 basis-56">
            <div className="break-words font-semibold">{key.name}</div>
            <code className="block break-all text-xs text-text-secondary">{key.fingerprint}</code>
            <div className="text-xs text-text-secondary">
              <span className={expired(key) ? 'text-bad-text' : undefined}>{expiryText(key)}</span> · {usedText(key)}
            </div>
          </div>
          <button type="button" className="btn" aria-label={`Remove ${key.name}`} onClick={() => onRemove(key)}>Remove</button>
        </li>
      ))}
    </ul>
  );
}
