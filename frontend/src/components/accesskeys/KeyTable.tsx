import { scopeLabel, type AccessToken } from '../../api/accessTokens';
import { keyStatus, type KeyStatus } from '../../api/accessKeys';
import { formatInstant, parseInstant } from '../../utils/instant';

const STATUS_TEXT: Record<KeyStatus, { label: string; tone: string }> = {
  active: { label: 'Active', tone: 'text-green-400' },
  ending: { label: 'Ending soon', tone: 'text-amber-300' },
  expired: { label: 'Expired', tone: 'text-text-tertiary' },
};

const ROW_BUTTON = 'px-2 py-1 rounded focus:outline-none focus:ring-2 focus:ring-accent-primary';

function formatDate(value?: string | null): string {
  return value && !Number.isNaN(parseInstant(value)) ? formatInstant(value) : 'Never';
}

export function KeyTable({ tokens, projectName, policyName, onRotate, onRevoke }: {
  readonly tokens: AccessToken[];
  readonly projectName: (id: string) => string;
  // The name of a key policy, when the caller may read it.
  readonly policyName: (id: string) => string | undefined;
  readonly onRotate: (token: AccessToken) => void;
  readonly onRevoke: (token: AccessToken) => void;
}) {
  return (
    <div className="relative overflow-x-auto max-w-full" data-testid="access-keys-scroll">
      <table className="w-full text-sm min-w-[52rem]">
        <thead className="text-left text-text-secondary">
          <tr>
            <th className="py-2 pr-3">Key ID</th><th className="pr-3">Name</th><th className="pr-3">Policy</th><th className="pr-3">Created</th>
            <th className="pr-3">Last used</th><th className="pr-3">Expires</th><th className="pr-3">Status</th>
            <th><span className="sr-only">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {tokens.map((token) => {
            const state = keyStatus(token.expiresAt);
            const status = STATUS_TEXT[state];
            const isKey = Boolean(token.accessKeyId);
            return (
              <tr key={token.id} data-testid={`access-key-${token.id}`} className="border-t border-border-primary text-text-primary align-top">
                <td className="py-2 pr-3">
                  {isKey ? <code className="text-xs break-all">{token.accessKeyId}</code>
                    : <span className="text-text-secondary">Legacy token <code className="text-xs">{token.tokenPrefix}…</code></span>}
                </td>
                <td className="pr-3">
                  <div>{token.name}</div>
                  <div className="text-xs text-text-tertiary">
                    {scopeLabel(token.scopes)} · {token.projectId ? projectName(token.projectId) : 'All your projects'}
                  </div>
                </td>
                <td className="pr-3" data-testid="key-policy">
                  {token.policyId ? (policyName(token.policyId) ?? <code className="text-xs break-all">{token.policyId}</code>) : 'Your own access'}
                </td>
                <td className="pr-3" data-testid="key-created">{formatDate(token.createdAt)}</td>
                <td className="pr-3" data-testid="key-last-used">{formatDate(token.lastUsed)}</td>
                <td className="pr-3" data-testid="key-expires">{formatDate(token.expiresAt)}</td>
                <td className={`pr-3 ${status.tone}`} data-testid="key-status">{status.label}</td>
                <td className="text-right whitespace-nowrap">
                  {isKey && state === 'active' && (
                    <button type="button" onClick={() => onRotate(token)} aria-label={`Rotate ${token.name} (${token.accessKeyId})`}
                      className={`${ROW_BUTTON} text-purple-400 hover:text-purple-300`}>Rotate</button>
                  )}
                  <button type="button" onClick={() => onRevoke(token)} aria-label={`Revoke ${token.name} (${token.accessKeyId ?? token.tokenPrefix})`}
                    className={`${ROW_BUTTON} text-red-400 hover:text-red-300`}>Revoke</button>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
