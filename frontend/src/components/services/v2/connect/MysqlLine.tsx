import type { ProjectEndpoint } from '../../../../api/projectEndpoint';
import { caFileName } from '../../../CertificateAuthority';
import { publicTarget } from '../../../ConnectionParts';
import { CommandLine } from './CommandLine';

// The mysql client's way in once the public port is open. It verifies the server against the
// certificate authority that Connection strings offers to download, and asks for the password.
export function MysqlLine({ projectId, endpoint }: { readonly projectId: string; readonly endpoint?: ProjectEndpoint }) {
  if (!endpoint) return null;
  const target = publicTarget(endpoint);
  const where = target
    ? `--host=${target.host} --port=${target.port} --user=${endpoint.username}`
    : '--host=[host] --port=[port] --user=[username]';
  const command = `mysql ${where} --password --ssl-mode=VERIFY_IDENTITY --ssl-ca=${caFileName(projectId)} ${target ? endpoint.database : '[database]'}`;
  return (
    <>
      <CommandLine command={command} ready={target !== null} copyLabel="Copy mysql command" />
      {target && endpoint.caCertificate && (
        <p className="mt-1 text-xs text-text-tertiary">Download {caFileName(projectId)} under Connection strings below.</p>
      )}
    </>
  );
}
