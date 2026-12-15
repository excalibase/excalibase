import type { ProjectEndpoint } from '../../../../api/projectEndpoint';
import { publicTarget } from '../../../ConnectionParts';
import { CopyButton } from './CopyRow';

const SSL_PLAN = 'require';

// The command that connects from outside, once the public port is open; until then it
// is shown as a pattern with a Copy that cannot be pressed. The password is never part of it: psql asks for it.
export function PsqlLine({ endpoint }: { readonly endpoint?: ProjectEndpoint }) {
  const target = publicTarget(endpoint);
  if (!endpoint || endpoint.singleHost) return null;
  const sslmode = endpoint.requireTls ? 'verify-full' : SSL_PLAN;
  const command = target
    ? `psql "postgresql://${encodeURIComponent(endpoint.username)}@${target.host}:${target.port}/${endpoint.database}?sslmode=${sslmode}"`
    : 'psql "postgresql://[username]@[host]:[port]/[database]?sslmode=require"';
  return (
    <div className="mt-2 flex flex-wrap items-center gap-2 text-xs text-text-tertiary">
      {target ? 'Connect with' : 'Once open, connect with'}
      <code className="min-w-0 flex-1 break-all text-text-primary">{command}</code>
      <CopyButton value={command} label="Copy psql command" disabledReason={target ? undefined : 'Open the public port first'} />
    </div>
  );
}
