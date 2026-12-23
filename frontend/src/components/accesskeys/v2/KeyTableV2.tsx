import { scopeLabel, type AccessToken } from '../../../api/accessTokens';
import { keyStatus, type KeyStatus } from '../../../api/accessKeys';
import { formatInstant, parseInstant } from '../../../utils/instant';

const STATUS: Record<KeyStatus, { label: string; tone: string }> = {
  active: { label: 'Active', tone: 'text-ok-text' },
  ending: { label: 'Ending soon', tone: 'text-warn-text' },
  expired: { label: 'Expired', tone: 'text-bad-text' },
};

const SMALL = 'btn !min-h-8 !px-2.5 !py-1';

function when(value: string | null | undefined, none: string): string {
  return value && !Number.isNaN(parseInstant(value)) ? formatInstant(value) : none;
}

interface Props {
  readonly tokens: readonly AccessToken[];
  readonly projectName: (id: string) => string;
  readonly policyName: (id: string) => string | undefined;
  readonly onRotate: (token: AccessToken) => void;
  readonly onExpire: (token: AccessToken) => void;
  readonly onDelete: (token: AccessToken) => void;
}

// The access keys board's table. Every column of the v1 table is here: the policy and the scope sit under the name.
export function KeyTableV2({ tokens, projectName, policyName, onRotate, onExpire, onDelete }: Props) {
  return (
    <div className="overflow-x-auto rounded-[10px] border border-border-primary" data-testid="access-keys-scroll">
      <table className="w-full min-w-[60rem] border-collapse text-[13px] max-md:block max-md:min-w-0">
        <thead className="max-md:hidden">
          <tr className="bg-surface-card text-left font-medium text-text-secondary">
            {['Access key ID', 'Owner', 'Status', 'Created', 'Last used', 'Expires', 'Actions'].map((h) => <th key={h} className="px-3 py-2.5 font-medium">{h}</th>)}
          </tr>
        </thead>
        <tbody className="max-md:block">
          {tokens.map((token) => {
            const state = keyStatus(token.expiresAt);
            const status = STATUS[state];
            const isKey = Boolean(token.accessKeyId);
            const id = token.accessKeyId ?? token.tokenPrefix;
            return (
              <tr key={token.id} data-testid={`access-key-${token.id}`} className="border-t border-border-primary align-top text-text-primary max-md:flex max-md:flex-col max-md:py-1.5">
                <td className="px-3 py-2.5 max-md:py-1">
                  {isKey ? <code className="break-all text-xs">{token.accessKeyId}</code> : <span className="text-text-secondary">Legacy token <code className="text-xs">{token.tokenPrefix}…</code></span>}
                </td>
                <td className="px-3 py-2.5 max-md:py-1">
                  <div>{token.name}</div>
                  <div className="text-xs text-text-secondary">{scopeLabel(token.scopes)} · {token.projectId ? projectName(token.projectId) : 'All your projects'}</div>
                  {token.policyId && (
                    <div className="text-xs text-text-secondary" data-testid="key-policy">Policy: {policyName(token.policyId) ?? <code className="break-all">{token.policyId}</code>}</div>
                  )}
                </td>
                <td className={`px-3 py-2.5 max-md:py-1 ${status.tone}`} data-testid="key-status">{status.label}</td>
                <td className="px-3 py-2.5 text-text-secondary max-md:py-0.5 max-md:before:content-['Created:_']" data-testid="key-created">{when(token.createdAt, 'Never')}</td>
                <td className="px-3 py-2.5 text-text-secondary max-md:py-0.5 max-md:before:content-['Last_used:_']" data-testid="key-last-used">{when(token.lastUsed, 'Never used')}</td>
                <td className={`px-3 py-2.5 max-md:py-0.5 max-md:before:content-['Expires:_'] ${state === 'expired' ? 'text-bad-text' : ''}`} data-testid="key-expires">{when(token.expiresAt, 'Never')}{state === 'expired' && ' (expired)'}</td>
                <td className="whitespace-nowrap px-3 py-2.5 max-md:whitespace-normal">
                  <div className="flex gap-1.5 max-md:flex-wrap">
                    {state === 'expired' && <span className="self-center px-1 text-xs text-text-secondary">Expired: create a new key</span>}
                    {isKey && state === 'active' && <button type="button" className={SMALL} onClick={() => onRotate(token)} aria-label={`Rotate ${token.name} (${id})`}>Rotate</button>}
                    {isKey && state !== 'expired' && <button type="button" className={SMALL} onClick={() => onExpire(token)} aria-label={`Expire ${token.name} (${id})`}>Expire</button>}
                    <button type="button" className={`${SMALL} !border-bad-border !text-bad-text`} onClick={() => onDelete(token)} aria-label={`Delete ${token.name} (${id})`}>Delete</button>
                  </div>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
