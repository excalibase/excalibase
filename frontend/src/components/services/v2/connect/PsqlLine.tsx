import type { ProjectEndpoint } from '../../../../api/projectEndpoint';
import { publicTarget } from '../../../ConnectionParts';
import { CommandLine } from './CommandLine';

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
  return <CommandLine command={command} ready={target !== null} copyLabel="Copy psql command" />;
}
