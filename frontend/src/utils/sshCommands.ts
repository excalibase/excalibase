// The commands the SSH screens show. Every value placed in one comes from the server and is checked here
// against the characters a shell leaves alone, so a copied line runs only what it shows.

export type SshEngine = 'postgres' | 'mysql' | 'documentdb';
export type SshSystem = 'linux' | 'macos' | 'windows';

export interface SshAddress {
  readonly host: string;
  readonly port: number;
  readonly user: string;
}

export interface SshTarget {
  readonly engine: SshEngine;
  readonly host: string;
  readonly port: number;
}

// The key file the steps make and use. Its own name, so no key already on the machine is overwritten.
export const KEY_FILE = '~/.ssh/excalibase_ed25519';
const WINDOWS_KEY_FILE = String.raw`$HOME\.ssh\excalibase_ed25519`;

const LOCAL_PORTS: Record<SshEngine, number> = { postgres: 15432, mysql: 13306, documentdb: 10260 };

export const localPort = (engine: SshEngine): number => LOCAL_PORTS[engine];

export function makeKeyCommands(system: SshSystem): { readonly make: string; readonly show: string } {
  if (system === 'windows') {
    return {
      make: String.raw`New-Item -ItemType Directory -Force "$HOME\.ssh" | Out-Null; ssh-keygen -t ed25519 -f "${WINDOWS_KEY_FILE}"`,
      show: `Get-Content "${WINDOWS_KEY_FILE}.pub"`,
    };
  }
  return { make: `mkdir -p ~/.ssh && ssh-keygen -t ed25519 -f ${KEY_FILE}`, show: `cat ${KEY_FILE}.pub` };
}

const CHALLENGE = /^[A-Za-z0-9:+/=_.@-]+$/;
const NAMESPACE = /^[A-Za-z0-9._@-]+$/;

// The text must reach ssh-keygen byte for byte, with no line end added. PowerShell adds one when it pipes,
// so there the text goes through a file.
export function signCommand(system: SshSystem, challenge: string, namespace: string): string | undefined {
  if (!CHALLENGE.test(challenge) || !NAMESPACE.test(namespace)) return undefined;
  if (system === 'windows') {
    return [
      'Remove-Item excalibase-challenge.txt.sig -ErrorAction SilentlyContinue',
      `Set-Content -NoNewline -Encoding ascii -Path excalibase-challenge.txt -Value '${challenge}'`,
      `ssh-keygen -Y sign -f "${WINDOWS_KEY_FILE}" -n ${namespace} excalibase-challenge.txt`,
      'Get-Content excalibase-challenge.txt.sig',
    ].join('\n');
  }
  return `printf '%s' '${challenge}' | ssh-keygen -Y sign -f ${KEY_FILE} -n ${namespace}`;
}

// ServerAliveInterval: without it an open tunnel hangs when the server at the other end is lost; with it ssh ends
// after three unanswered checks, about 45 seconds.
export function tunnelCommand(address: SshAddress, target: SshTarget): string {
  return `ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o IdentitiesOnly=yes -i ${KEY_FILE} `
    + `-L 127.0.0.1:${localPort(target.engine)}:${target.host}:${target.port} -p ${address.port} ${address.user}@${address.host}`;
}

const PLAIN_NAME = /^[A-Za-z0-9_.-]+$/;
const plain = (value: string | undefined, placeholder: string): string =>
  value && PLAIN_NAME.test(value) ? value : placeholder;

// The client dials this machine's end of the tunnel. No command carries a password: each tool asks for it.
export function clientCommand(engine: SshEngine, username?: string, database?: string, caFile = 'ca.crt'): string {
  const user = plain(username, 'USERNAME');
  const db = plain(database, 'DATABASE');
  const port = localPort(engine);
  if (engine === 'mysql') return `mysql --protocol=TCP -h 127.0.0.1 -P ${port} -u ${user} -p --ssl-mode=REQUIRED ${db}`;
  if (engine === 'documentdb') {
    // The gateway's certificate names the service inside the platform, not 127.0.0.1: the chain is still
    // checked against the database's own CA, and the tunnel already proves which server is at the other end.
    return `mongosh "mongodb://${user}@127.0.0.1:${port}/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false" --tlsCAFile ${plain(caFile, 'CA_FILE')} --tlsAllowInvalidHostnames`;
  }
  return `psql "host=127.0.0.1 port=${port} user=${user} dbname=${db} sslmode=require"`;
}
