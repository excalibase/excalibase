import { useProjectEndpoint } from '../../api/projectEndpoint';
import type { SshTunnelAccess } from '../../api/sshTunnel';
import { clientCommand, KEY_FILE, localPort, tunnelCommand, type SshAddress, type SshEngine, type SshTarget } from '../../utils/sshCommands';
import { CertificateAuthority, caFileName } from '../CertificateAuthority';
import { CommandBlock } from './CommandBlock';

const ENGINES: Record<SshEngine, { name: string; tool: string }> = {
  postgres: { name: 'PostgreSQL', tool: 'psql' },
  mysql: { name: 'MySQL', tool: 'mysql' },
  documentdb: { name: 'MongoDB (DocumentDB)', tool: 'mongosh' },
};

interface Login {
  readonly username?: string;
  readonly database?: string;
}

function GuiSettings({ address, target, username, database }: { readonly address: SshAddress; readonly target: SshTarget } & Login) {
  const rows: ReadonlyArray<readonly [string, string]> = [
    ['SSH host', address.host], ['SSH port', String(address.port)], ['SSH user', address.user], ['SSH private key', `${KEY_FILE} (the file on your computer)`],
    ['Database host', target.host], ['Database port', String(target.port)], ['Database user', username ?? '—'],
    ...(target.engine === 'documentdb' ? [] : [['Database name', database ?? '—'] as const]),
    ['Password', 'your database password'], ['SSL / TLS', 'required'],
  ];
  return (
    <details>
      <summary className="cursor-pointer text-text-secondary">Settings for a GUI tool with its own SSH option</summary>
      <GuiNote engine={target.engine} />
      <dl className="mt-2 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs">
        {rows.map(([label, value]) => (
          <div key={label} className="contents"><dt className="text-text-tertiary">{label}</dt><dd className="min-w-0 break-all font-mono">{value}</dd></div>
        ))}
      </dl>
    </details>
  );
}

function GuiNote({ engine }: { readonly engine: SshEngine }) {
  return (
    <p className="mt-2 text-xs text-text-tertiary">
      Use these when the tool opens the tunnel itself; do not also run the ssh command.
      {engine === 'documentdb' && ' Choose the SCRAM-SHA-256 sign-in, a direct connection, and allow a host name that does not match the certificate.'}
    </p>
  );
}

function Way({ projectId, address, target, username, database }: { readonly projectId: string; readonly address: SshAddress; readonly target: SshTarget } & Login) {
  const engine = ENGINES[target.engine];
  const caPem = useProjectEndpoint(target.engine === 'documentdb' ? projectId : undefined).data?.caCertificate ?? '';
  return (
    <section aria-label={engine.name} className="flex flex-col gap-2 border-t border-border-primary pt-3">
      <h4 className="font-semibold">{engine.name}</h4>
      <p>1. Open the tunnel and leave it running. It prints nothing when it works.</p>
      <CommandBlock command={tunnelCommand(address, target)} label={`${engine.name} tunnel command`} testId="tunnel-command" />
      {target.engine === 'documentdb' && (
        <>
          <p>Download the database&apos;s certificate, <code>{caFileName(projectId)}</code>, into the folder you run {engine.tool} from.</p>
          <CertificateAuthority projectId={projectId} pem={caPem} />
        </>
      )}
      <p>2. In a second window, connect to your end of the tunnel (port {localPort(target.engine)}). It asks for your database password.</p>
      <CommandBlock command={clientCommand(target.engine, username, database, caFileName(projectId))} label={`${engine.tool} command`} testId="client-command" />
      <GuiSettings address={address} target={target} username={username} database={database} />
    </section>
  );
}

export function SshTunnelSteps({ projectId, access, username, database }: { readonly projectId: string; readonly access: SshTunnelAccess } & Login) {
  const { host, port, user, targets = [], hostKeyFingerprint, knownHostsLine } = access;
  if (!host || !port || !user) return null;
  const address = { host, port, user };
  return (
    <>
      {targets.map((target) => (
        <Way key={target.engine} projectId={projectId} address={address} target={target} username={username} database={database} />
      ))}
      <p className="text-xs text-text-tertiary">
        Keep the tunnel open and let your tool keep its connection. A key that makes more than 60 connections shorter than 2 seconds within 5 minutes
        is paused for 15 minutes, and new connections then fail with &quot;administratively prohibited&quot;.
      </p>
      <div className="flex flex-col gap-1.5 border-t border-border-primary pt-3">
        <h4 className="font-semibold">Check the server the first time</h4>
        <p className="text-text-secondary">The first time, ssh asks if you trust the server. Answer yes only if the fingerprint it shows is this one:</p>
        <code className="break-all">{hostKeyFingerprint}</code>
        {knownHostsLine && (
          <>
            <p className="text-xs text-text-tertiary">Or add this line to <code>~/.ssh/known_hosts</code> and ssh does not ask:</p>
            <CommandBlock command={knownHostsLine} label="known_hosts line" />
          </>
        )}
      </div>
    </>
  );
}
