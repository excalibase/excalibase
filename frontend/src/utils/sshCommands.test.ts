import { describe, expect, test } from 'vitest';
import { clientCommand, localPort, signCommand, tunnelCommand } from './sshCommands';

const ACCESS = { status: 'ready' as const, host: '203.0.113.10', port: 2222, user: 'tunnel' };
const TARGET = { engine: 'postgres' as const, host: 'proj-abcdefghij', port: 5432 };

describe('tunnelCommand', () => {
  test('names the real host, port, user and target', () => {
    expect(tunnelCommand(ACCESS, TARGET)).toBe(
      'ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -o IdentitiesOnly=yes -i ~/.ssh/excalibase_ed25519 -L 127.0.0.1:15432:proj-abcdefghij:5432 -p 2222 tunnel@203.0.113.10');
  });
  test('each engine has its own local port', () => {
    expect([localPort('postgres'), localPort('mysql'), localPort('documentdb')]).toEqual([15432, 13306, 10260]);
  });
});

describe('clientCommand', () => {
  test('dials the local end, never carries a password', () => {
    expect(clientCommand('postgres', 'app', 'shop')).toBe('psql "host=127.0.0.1 port=15432 user=app dbname=shop sslmode=require"');
    expect(clientCommand('mysql', 'app', 'shop')).toBe('mysql --protocol=TCP -h 127.0.0.1 -P 13306 -u app -p --ssl-mode=REQUIRED shop');
    expect(clientCommand('documentdb', 'app', 'shop', 'proj-x-ca.crt')).toBe(
      'mongosh "mongodb://app@127.0.0.1:10260/?tls=true&authMechanism=SCRAM-SHA-256&directConnection=true&retryWrites=false" --tlsCAFile proj-x-ca.crt --tlsAllowInvalidHostnames');
  });
  test('a name a shell would read is not put into a command', () => {
    expect(clientCommand('postgres', 'a"; rm -rf ~', 'shop')).toContain('user=USERNAME ');
  });
});

describe('signCommand', () => {
  const text = 'excalibase-ssh-key-add-v1:00ff:u-1:1790000000:SHA256:ab+/cd';
  test('signs exactly the challenge bytes on each system', () => {
    expect(signCommand('linux', text, 'excalibase-ssh-key-add')).toBe(
      `printf '%s' '${text}' | ssh-keygen -Y sign -f ~/.ssh/excalibase_ed25519 -n excalibase-ssh-key-add`);
    expect(signCommand('macos', text, 'ns')).toContain(`printf '%s' '${text}'`);
    expect(signCommand('windows', text, 'ns')).toContain(`Set-Content -NoNewline -Encoding ascii -Path excalibase-challenge.txt -Value '${text}'`);
    expect(signCommand('windows', text, 'ns')).toContain('ssh-keygen -Y sign -f "$HOME\\.ssh\\excalibase_ed25519" -n ns excalibase-challenge.txt');
  });
  test('gives no command for a text that could leave its quotes', () => {
    expect(signCommand('linux', "x'; rm -rf ~ #", 'ns')).toBeUndefined();
    expect(signCommand('linux', text, 'ns; id')).toBeUndefined();
  });
});
